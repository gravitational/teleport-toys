package swarm

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/core"
	"github.com/gravitational/teleport-toys/beams-swarm/internal/ui"
)

var (
	swarmBuildMu   sync.Mutex
	swarmBuildPath = map[string]string{}
)

// InitController creates a controller Beam, installs swarm on it, and
// starts the dashboard there. State stays on that Beam.
func (c *Supervisor) InitController(ctx context.Context) error {
	if c == nil || c.Client == nil {
		return fmt.Errorf("init needs a Teleport client")
	}
	if onControllerBeam() {
		rec, err := EnsureSwarmRecord()
		if err != nil {
			return err
		}
		dash := strings.TrimSpace(rec.Dashboard)
		if dash == "" && rec.Beam != "" {
			if published, perr := c.publishBeamApp(ctx, rec.Beam); perr != nil {
				noteControllerError(perr)
			} else {
				dash = published
				_ = withSwarm(func(cur *SwarmRecord) error {
					cur.Dashboard = published
					return nil
				})
			}
		}
		printSwarmReady(rec, dash)
		return nil
	}
	if err := c.preflight(ctx); err != nil {
		return err
	}
	ui.Active.Banner("Swarm", "")
	spin := ui.Active.Spin("Creating controller Beam...")
	defer spin.Stop()
	beam, err := c.createBeam(ctx, &createGate{}, true, func(status, detail string, retryAt time.Time) {
		spin.Set(initSpin(status, detail, retryAt, ""))
	}, func(name string) { spin.Set(initSpin("creating", "", time.Time{}, name)) })
	if err != nil {
		return err
	}
	spin.Set("Installing Swarm on " + beam.Alias + "...")
	rec := SwarmRecord{
		ID:         "swarm-" + newID(),
		Generation: 1,
		Role:       rolePrimary,
		Beam:       beam.Alias,
		BeamUUID:   beam.UUID,
		Proxy:      c.State.Proxy,
		Cluster:    c.State.Cluster,
		Owner:      c.State.User,
		Region:     c.State.Region,
		Phase:      c.State.Phase,
	}
	if end := beam.LifetimeEnd(); !end.IsZero() {
		rec.Expires = end.UTC().Format(time.RFC3339)
		rec.DrainAt = end.Add(-drainLead).UTC().Format(time.RFC3339)
	}
	if err := c.installController(ctx, beam, rec, true); err != nil {
		return err
	}
	spin.Set("Starting dashboard on " + beam.Alias + "...")
	if err := c.startRemoteDashboard(ctx, beam.Alias); err != nil {
		return err
	}
	spin.Set("Publishing dashboard...")
	dash, err := c.publishBeamApp(ctx, beam.Alias)
	if err != nil {
		return err
	}
	rec.Dashboard = dash
	if err := c.scpSwarmRecord(ctx, beam.Alias, rec); err != nil {
		return err
	}
	spin.Stop()
	printSwarmReady(rec, dash)
	// Later runs from this laptop use the same --phase and --region.
	return c.State.Save()
}

// initSpin is the tsh-style status line for one controller Beam.
func initSpin(status, detail string, retryAt time.Time, name string) string {
	switch {
	case !retryAt.IsZero():
		left := time.Until(retryAt).Truncate(time.Second)
		if left > 0 {
			return "Waiting on tenant create limit (" + left.String() + ")..."
		}
		return "Waiting on tenant create limit..."
	case status == "waiting":
		return "Waiting on tenant create limit..."
	case name != "":
		return "Creating " + name + "..."
	case strings.HasPrefix(detail, "retry"):
		return "Creating controller Beam (" + detail + ")..."
	default:
		return "Creating controller Beam..."
	}
}

func printSwarmReady(rec SwarmRecord, dashboard string) {
	ui.Active.CloseLive()
	ui.Active.Welcome("Welcome to your Swarm", []string{
		"Collective research on Teleport Beams.",
		"---",
		"A controller Beam hosts the dashboard and live state.",
		"Create experiments and launch swarms from the URL below.",
		"---",
		"Open the dashboard in your browser.",
	})
	if rec.ID != "" {
		ui.Active.Field("Swarm ID", rec.ID)
	}
	if rec.Beam != "" {
		ui.Active.Field("Controller", rec.Beam)
	}
	if rec.BeamUUID != "" {
		ui.Active.Field("Beam UUID", rec.BeamUUID)
	}
	if rec.Expires != "" {
		ui.Active.Field("Expires", rec.Expires)
	}
	if dashboard != "" {
		ui.Active.Field("Dashboard", dashboard)
	}
}

func (c *Supervisor) installController(ctx context.Context, beam core.Beam, rec SwarmRecord, copyCatalog bool) error {
	arch, err := c.guestArch(ctx, beam.Alias)
	if err != nil {
		return err
	}
	bin, err := buildSwarmBinary(arch)
	if err != nil {
		return err
	}
	guest, err := buildGuestBinary(arch)
	if err != nil {
		return err
	}
	if _, err := c.Client.Run(ctx, []string{"beams", "exec", beam.Alias, "--", "mkdir", "-p", filepath.Join(remoteSwarmHome, "bin"), remoteDataDir(), filepath.Join(remoteDataDir(), experimentsDir), filepath.Join(remoteSwarmHome, experimentsDir)}, 60*time.Second); err != nil {
		return err
	}
	if err := c.scpTo(ctx, bin, beam.Alias, filepath.Join(remoteSwarmHome, "bin/swarm")); err != nil {
		return err
	}
	if err := c.scpTo(ctx, guest, beam.Alias, filepath.Join(remoteSwarmHome, "bin", "swarm-guest-linux-"+arch)); err != nil {
		return err
	}
	guestRemote := filepath.Join(remoteSwarmHome, "bin", "swarm-guest-linux-"+arch)
	if _, err := c.Client.Run(ctx, []string{"beams", "exec", beam.Alias, "--", "chmod", "0755", filepath.Join(remoteSwarmHome, "bin/swarm"), guestRemote}, 30*time.Second); err != nil {
		return err
	}
	if res, err := c.Client.Run(ctx, []string{"beams", "exec", beam.Alias, "--", "ln", "-sfn", guestRemote, remoteGuestBin}, 30*time.Second); err != nil || res.Code != 0 {
		return guestRunErr("link controller guest runtime on "+beam.Alias, res, err)
	}
	if copyCatalog {
		if err := c.scpExperiments(ctx, beam.Alias); err != nil {
			return err
		}
	}
	return c.scpSwarmRecord(ctx, beam.Alias, rec)
}

func (c *Supervisor) scpTo(ctx context.Context, local, alias, remote string) error {
	res, err := c.Client.Run(ctx, []string{"beams", "scp", local, alias + ":" + remote}, 3*time.Minute)
	if err != nil || res.Code != 0 {
		return guestRunErr("scp "+remote, res, err)
	}
	return nil
}

func (c *Supervisor) scpExperiments(ctx context.Context, alias string) error {
	if _, err := os.Stat(experimentsDir); err != nil {
		return nil
	}
	tmp, err := os.CreateTemp("", "swarm-experiments-*.tar.gz")
	if err != nil {
		return err
	}
	path := tmp.Name()
	defer os.Remove(path)
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := archiveExperimentCatalog(experimentsDir, path); err != nil {
		return err
	}
	remote := "/tmp/swarm-experiments.tar.gz"
	if err := c.scpTo(ctx, path, alias, remote); err != nil {
		return err
	}
	_, err = c.Client.Run(ctx, []string{"beams", "exec", alias, "--", "tar", "-xzf", remote, "-C", remoteDataDir()}, 2*time.Minute)
	return err
}

func (c *Supervisor) scpSwarmRecord(ctx context.Context, alias string, rec SwarmRecord) error {
	f, err := os.CreateTemp("", "swarm-record-*.json")
	if err != nil {
		return err
	}
	path := f.Name()
	defer os.Remove(path)
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(append(data, '\n')); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return c.scpTo(ctx, path, alias, filepath.Join(remoteDataDir(), "swarm.json"))
}

func (c *Supervisor) startRemoteDashboard(ctx context.Context, alias string) error {
	dir := remoteDataDir()
	service := "swarm-dashboard"
	args := []string{
		"beams", "exec", alias, "--", remoteGuestBin,
		"beam-service", "start",
		"--name", service,
		"--cmd", filepath.Join(remoteSwarmHome, "bin/swarm"),
		"--env", "BEAM_SWARM_DIR=" + dir,
		"--env", "SWARM_CONTROLLER_BEAM=" + alias,
		"--label", "component=controller-dashboard",
		"--",
		"dashboard", "--listen", remoteListen, "--allow-remote",
	}
	res, err := c.Client.Run(ctx, args, 30*time.Second)
	if err != nil || res.Code != 0 {
		return guestRunErr("start managed dashboard on "+alias, res, err)
	}
	port := dashboardListenPort()
	for attempt := 0; attempt < 90; attempt++ {
		probe, probeErr := c.Client.Run(ctx, []string{
			"beams", "exec", alias, "--", "curl", "-sf", "-o", "/dev/null",
			"--max-time", "1", fmt.Sprintf("http://127.0.0.1:%d/", port),
		}, 5*time.Second)
		if probeErr == nil && probe.Code == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	logs, _ := c.Client.Run(ctx, []string{"beams", "exec", alias, "--", remoteGuestBin, "beam-service", "logs", "--name", service}, 10*time.Second)
	return fmt.Errorf("managed dashboard did not accept %s: %s", remoteListen, clip(strings.TrimSpace(logs.Stdout+" "+logs.Stderr), 800))
}

func dashboardListenPort() int {
	_, port, err := net.SplitHostPort(remoteListen)
	if err != nil {
		return 8080
	}
	n, err := strconv.Atoi(port)
	if err != nil || n <= 0 {
		return 8080
	}
	return n
}

func (c *Supervisor) publishBeamApp(ctx context.Context, alias string) (string, error) {
	res, err := c.Client.Run(ctx, []string{"beams", "publish", alias, "--format=json"}, 2*time.Minute)
	out := res.Stdout + "\n" + res.Stderr
	if dash := parsePublishURL(out); dash != "" {
		return dash, nil
	}
	if err != nil || res.Code != 0 {
		return "", guestRunErr("publish dashboard on "+alias, res, err)
	}
	return "", fmt.Errorf("publish dashboard on %s: tsh did not print a cluster URL", alias)
}

var publishURLRe = regexp.MustCompile(`https://[^\s"'<>]+`)

func parsePublishURL(out string) string {
	out = stripANSI(out)
	if i := strings.Index(out, "{"); i >= 0 {
		if dash := urlFromJSON([]byte(out[i:])); dash != "" {
			return dash
		}
	}
	for _, m := range publishURLRe.FindAllString(out, -1) {
		if dash := cleanPublishURL(m); dash != "" {
			return dash
		}
	}
	return ""
}

func urlFromJSON(data []byte) string {
	var obj map[string]any
	if json.Unmarshal(data, &obj) == nil {
		return firstHTTPS(obj)
	}
	var arr []any
	if json.Unmarshal(data, &arr) == nil {
		return firstHTTPS(arr)
	}
	return ""
}

func firstHTTPS(v any) string {
	switch t := v.(type) {
	case string:
		return cleanPublishURL(t)
	case map[string]any:
		for _, k := range []string{"url", "URL", "uri", "public_url", "publicUrl", "public_addr", "publicAddr"} {
			if dash := firstHTTPS(t[k]); dash != "" {
				return dash
			}
		}
		for _, child := range t {
			if dash := firstHTTPS(child); dash != "" {
				return dash
			}
		}
	case []any:
		for _, child := range t {
			if dash := firstHTTPS(child); dash != "" {
				return dash
			}
		}
	}
	return ""
}

func cleanPublishURL(s string) string {
	s = strings.Trim(strings.TrimSpace(s), `"'`)
	s = strings.TrimRight(s, ".,;")
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "://") && strings.Contains(s, ".") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if host == "127.0.0.1" || host == "localhost" || host == "::1" {
		return ""
	}
	return u.String()
}

func (c *Supervisor) snapshotStateTo(ctx context.Context, alias string) error {
	root, err := SwarmDir()
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp("", "swarm-state-*.tar.gz")
	if err != nil {
		return err
	}
	path := tmp.Name()
	defer os.Remove(path)
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := tarGzDir(root, path, "."); err != nil {
		return err
	}
	remote := "/tmp/swarm-state.tar.gz"
	if err := c.scpTo(ctx, path, alias, remote); err != nil {
		return err
	}
	_, err = c.Client.Run(ctx, []string{"beams", "exec", alias, "--", "sh", "-lc", "mkdir -p " + remoteDataDir() + " && tar -xzf " + remote + " -C " + remoteDataDir()}, 3*time.Minute)
	return err
}

func tarGzDir(src, dest, prefix string) error {
	f, err := os.Create(dest)
	if err != nil {
		return err
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	defer gz.Close()
	tw := tar.NewWriter(gz)
	defer tw.Close()
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		base := filepath.Base(path)
		if base == "controller.lock" || base == "swarm.lock" || strings.HasSuffix(base, ".lock") {
			return nil
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(rel)
		if prefix != "." {
			name = filepath.ToSlash(filepath.Join(prefix, rel))
		}
		if info.IsDir() {
			if rel == "." && prefix == "." {
				return nil
			}
			hdr, err := tar.FileInfoHeader(info, "")
			if err != nil {
				return err
			}
			hdr.Name = name + "/"
			return tw.WriteHeader(hdr)
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		hdr.Name = name
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(tw, in)
		_ = in.Close()
		return copyErr
	})
}

func buildSwarmBinary(arch string) (string, error) {
	swarmBuildMu.Lock()
	defer swarmBuildMu.Unlock()
	if path, ok := swarmBuildPath[arch]; ok {
		if _, err := os.Stat(path); err == nil {
			return path, nil
		}
	}
	mod, err := findSwarmModule()
	if !canBuildSwarm(mod, err) {
		path, perr := prebuiltSwarmBinary(arch)
		if perr != nil {
			if err != nil {
				return "", err
			}
			return "", fmt.Errorf("build swarm linux/%s: no go toolchain or source, and %w", arch, perr)
		}
		swarmBuildPath[arch] = path
		return path, nil
	}
	dir := filepath.Join(os.TempDir(), "swarm-build")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	dest := filepath.Join(dir, "swarm-linux-"+arch)
	cmd := exec.Command("go", "build", "-trimpath", "-o", dest, "./cmd/swarm")
	cmd.Dir = mod
	cmd.Env = append(withoutGoEnv(os.Environ()), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0", "GOFLAGS=")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("build swarm linux/%s (host %s/%s): %w: %s", arch, runtime.GOOS, runtime.GOARCH, err, strings.TrimSpace(string(out)))
	}
	swarmBuildPath[arch] = dest
	return dest, nil
}

func canBuildSwarm(mod string, modErr error) bool {
	if modErr != nil {
		return false
	}
	if _, err := exec.LookPath("go"); err != nil {
		return false
	}
	_, err := os.Stat(filepath.Join(mod, "cmd", "swarm"))
	return err == nil
}

func prebuiltSwarmBinary(arch string) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	dir := filepath.Dir(exe)
	for _, name := range []string{"swarm-linux-" + arch, "swarm"} {
		path := filepath.Join(dir, name)
		if _, err := os.Stat(path); err == nil {
			return path, nil
		}
	}
	return "", fmt.Errorf("no prebuilt swarm linux/%s beside %s", arch, exe)
}
