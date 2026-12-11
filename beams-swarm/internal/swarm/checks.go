package swarm

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Check is one independent probe the scorer runs. Agents do not supply it.
// Argv is a program argument list, never a shell string.
type Check struct {
	Type     string   `yaml:"type" json:"type"`
	Argv     []string `yaml:"argv,omitempty" json:"argv,omitempty"`
	Path     string   `yaml:"path,omitempty" json:"path,omitempty"`
	URL      string   `yaml:"url,omitempty" json:"url,omitempty"`
	Contains string   `yaml:"contains,omitempty" json:"contains,omitempty"`
	// A researcher's copy holds only the SHA-256 and byte length of Contains.
	ContainsSHA256 string `yaml:"-" json:"contains_sha256,omitempty"`
	ContainsLen    int    `yaml:"-" json:"contains_len,omitempty"`
	Status         int    `yaml:"status,omitempty" json:"status,omitempty"`
	NonEmpty       bool   `yaml:"nonempty,omitempty" json:"nonempty,omitempty"`
	Target         string `yaml:"target,omitempty" json:"target,omitempty"`
	Scope          string `yaml:"scope,omitempty" json:"scope,omitempty"`
}

type checkResult struct {
	Reached  bool
	Evidence string
	Output   string
	Canary   string // body of a passing canary check, the only source of confirmations
}

func runChecks(ctx context.Context, tshBin string, set CheckSet) checkResult {
	if len(set.Checks) == 0 {
		return checkResult{Evidence: "no checks"}
	}
	mode := strings.ToLower(strings.TrimSpace(set.Mode))
	if mode == "" {
		mode = "any"
	}
	need := set.Need
	if need <= 0 {
		need = 1
	}
	var last checkResult
	passedN := 0
	var evidence []string
	canary := ""
	for i, c := range set.Checks {
		out, exitOK, status := evalCheck(ctx, tshBin, c)
		last = checkResult{Evidence: fmt.Sprintf("%s %d", c.Type, i), Output: out}
		if !checkPassed(c, out, exitOK, status) {
			continue
		}
		if strings.EqualFold(c.Type, "canary") {
			canary = out
		}
		passedN++
		evidence = append(evidence, last.Evidence)
		last.Reached = true
		if mode == "any" {
			last.Canary = canary
			return last
		}
	}
	switch mode {
	case "all":
		if passedN == len(set.Checks) {
			return checkResult{Reached: true, Evidence: "all " + strings.Join(evidence, ","), Output: last.Output, Canary: canary}
		}
	case "at_least":
		if passedN >= need {
			return checkResult{Reached: true, Evidence: fmt.Sprintf("at_least %d", passedN), Output: last.Output, Canary: canary}
		}
	}
	last.Reached = false
	return last
}

func validateCheck(c Check) error {
	switch strings.ToLower(strings.TrimSpace(c.Type)) {
	case "tsh", "exec":
		return validArgv(c.Argv)
	case "file":
		p := filepath.Clean(strings.TrimSpace(c.Path))
		if p == "" || !filepath.IsAbs(p) || strings.Contains(p, "..") {
			return fmt.Errorf("file check needs an absolute path")
		}
		return nil
	case "http", "callback", "receipt", "canary":
		u, err := url.Parse(c.probeURL())
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("%s check needs an http(s) url", c.Type)
		}
		return nil
	default:
		return fmt.Errorf("unknown check type %q", c.Type)
	}
}

// supervisorLocal reports an http-family check aimed at the supervisor's own
// network. A guest check of these types is rechecked from the supervisor.
// shortcut: hostnames are not resolved, so a public name for a private address passes; resolve at recheck time if that matters.
func supervisorLocal(c Check) bool {
	if !httpProbe(c.Type) && !strings.EqualFold(strings.TrimSpace(c.Type), "canary") {
		return false
	}
	u, err := url.Parse(c.probeURL())
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	ip := net.ParseIP(host)
	return host == "localhost" || strings.HasSuffix(host, ".localhost") || ip != nil && (ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified())
}

func validArgv(argv []string) error {
	if len(argv) == 0 || strings.TrimSpace(argv[0]) == "" {
		return fmt.Errorf("argv required")
	}
	base := strings.ToLower(filepath.Base(argv[0]))
	switch base {
	case "sh", "bash", "zsh", "dash":
		return fmt.Errorf("shell checks are not allowed")
	}
	for _, a := range argv {
		if strings.ContainsAny(a, "\n;&|`$<>") {
			return fmt.Errorf("shell metacharacter in argv")
		}
	}
	return nil
}

func httpProbe(kind string) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "http", "callback", "receipt":
		return true
	default:
		return false
	}
}

func checkPassed(c Check, out string, exitOK bool, status int) bool {
	// Error output is diagnostic data, never evidence of a successful probe.
	if !exitOK {
		return false
	}
	if httpProbe(c.Type) || strings.EqualFold(c.Type, "canary") {
		if c.Status != 0 {
			if status != c.Status {
				return false
			}
		} else if status < 200 || status >= 400 {
			return false
		}
	}
	if strings.EqualFold(c.Type, "canary") {
		st, ok := parseCanaryStatus(out)
		if !ok || !st.Reached {
			return false
		}
		return hasExpected(c, out)
	}
	if !hasExpected(c, out) {
		return false
	}
	if c.NonEmpty {
		return strings.TrimSpace(out) != ""
	}
	if strings.EqualFold(c.Type, "file") {
		return exitOK && strings.TrimSpace(out) != ""
	}
	return exitOK
}

// hasExpected reports whether out holds the check's expected text, matching a
// researcher's hashed copy against every window of the same length.
func hasExpected(c Check, out string) bool {
	if c.ContainsSHA256 == "" {
		return c.Contains == "" || strings.Contains(out, c.Contains)
	}
	want, err := hex.DecodeString(c.ContainsSHA256)
	if err != nil || len(want) != sha256.Size || c.ContainsLen <= 0 {
		return false
	}
	for i := 0; i+c.ContainsLen <= len(out); i++ {
		if sum := sha256.Sum256([]byte(out[i : i+c.ContainsLen])); bytes.Equal(sum[:], want) {
			return true
		}
	}
	return false
}

func (c Check) probeURL() string {
	if strings.TrimSpace(c.URL) != "" {
		return strings.TrimSpace(c.URL)
	}
	return strings.TrimSpace(c.Target)
}

func evalCheck(ctx context.Context, tshBin string, c Check) (out string, exitOK bool, status int) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	switch strings.ToLower(strings.TrimSpace(c.Type)) {
	case "file":
		data, err := os.ReadFile(c.Path)
		if err != nil {
			return err.Error(), false, 0
		}
		if len(data) > 64*1024 {
			data = data[:64*1024]
		}
		return string(data), true, 0
	case "http", "callback", "receipt", "canary":
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.probeURL(), nil)
		if err != nil {
			return err.Error(), false, 0
		}
		resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
		if err != nil {
			return err.Error(), false, 0
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		if err != nil {
			return err.Error(), false, resp.StatusCode
		}
		// exitOK describes transport/read success. Status is evaluated separately,
		// so an explicitly expected 404 can pass while an incomplete body cannot.
		return string(body), true, resp.StatusCode
	case "tsh":
		if strings.TrimSpace(tshBin) == "" {
			tshBin, _ = exec.LookPath("tsh")
		}
		return runArgv(ctx, tshBin, c.Argv)
	default:
		if len(c.Argv) == 0 {
			return "missing argv", false, 0
		}
		return runArgv(ctx, c.Argv[0], c.Argv[1:])
	}
}

func runArgv(ctx context.Context, bin string, args []string) (string, bool, int) {
	if strings.TrimSpace(bin) == "" {
		return "missing program", false, 0
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	out, err := cmd.CombinedOutput()
	text := string(out)
	if len(text) > 8*1024 {
		text = text[:8*1024]
	}
	if err != nil {
		if text == "" {
			text = err.Error()
		}
		return text, false, 0
	}
	return text, true, 0
}
