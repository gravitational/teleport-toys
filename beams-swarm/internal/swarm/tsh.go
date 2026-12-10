package swarm

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/core"
)

// noCommandTimeout leaves command lifetime to the caller context. Zero keeps
// the default timeout for routine Teleport operations.
const noCommandTimeout time.Duration = -1

type Client struct {
	Proxy     string
	User      string
	Home      string
	transport func(context.Context, []string, time.Duration) (Result, error)
}

type Result struct {
	Stdout string
	Stderr string
	Code   int
}

func (c *Client) Run(ctx context.Context, args []string, timeout time.Duration) (Result, error) {
	if c.transport != nil {
		return c.transport(ctx, args, timeout)
	}
	if timeout == 0 {
		timeout = 60 * time.Second
	}
	argv := append([]string{"tsh"}, args...)
	argv = core.PinTshArgv(argv, c.Proxy, "")
	if c.User != "" && !hasUser(argv) {
		argv = append([]string{argv[0], argv[1], "--user=" + c.User}, argv[2:]...)
	}
	var runCtx context.Context
	var cancel context.CancelFunc
	if timeout < 0 {
		runCtx, cancel = context.WithCancel(ctx)
	} else {
		runCtx, cancel = context.WithTimeout(ctx, timeout)
	}
	defer cancel()
	cmd := exec.CommandContext(runCtx, argv[0], argv[1:]...)
	if env, err := c.tshEnv(); err == nil {
		cmd.Env = env
	}
	// Close stdin so remote `beams exec` is not a pipe that never EOFs.
	// Guest children (Codex) inherit that hang as "Reading additional input from stdin".
	cmd.Stdin = bytes.NewReader(nil)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	res := Result{Stdout: stdout.String(), Stderr: stderr.String()}
	if cmd.ProcessState != nil {
		res.Code = cmd.ProcessState.ExitCode()
	} else if err != nil {
		res.Code = -1
	}
	if runCtx.Err() == context.DeadlineExceeded {
		return res, fmt.Errorf("timeout running %s", strings.Join(argv, " "))
	}
	return res, err
}

// RunConsole runs tsh with the caller's stdout and stderr, so a long phase
// build can show its logs. A test transport still captures the result.
func (c *Client) RunConsole(ctx context.Context, args []string, timeout time.Duration) (Result, error) {
	if c.transport != nil {
		return c.transport(ctx, args, timeout)
	}
	if timeout == 0 {
		timeout = 60 * time.Second
	}
	argv := append([]string{"tsh"}, args...)
	argv = core.PinTshArgv(argv, c.Proxy, "")
	if c.User != "" && !hasUser(argv) {
		argv = append([]string{argv[0], argv[1], "--user=" + c.User}, argv[2:]...)
	}
	var runCtx context.Context
	var cancel context.CancelFunc
	if timeout < 0 {
		runCtx, cancel = context.WithCancel(ctx)
	} else {
		runCtx, cancel = context.WithTimeout(ctx, timeout)
	}
	defer cancel()
	cmd := exec.CommandContext(runCtx, argv[0], argv[1:]...)
	if env, err := c.tshEnv(); err == nil {
		cmd.Env = env
	}
	cmd.Stdin = bytes.NewReader(nil)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	err := cmd.Run()
	res := Result{}
	if cmd.ProcessState != nil {
		res.Code = cmd.ProcessState.ExitCode()
	} else if err != nil {
		res.Code = -1
	}
	if runCtx.Err() == context.DeadlineExceeded {
		return res, fmt.Errorf("timeout running %s", strings.Join(argv, " "))
	}
	return res, err
}

func tshCmdErr(op string, res Result, err error) error {
	detail := strings.TrimSpace(stripANSI(res.Stderr))
	if detail == "" {
		detail = clip(stripANSI(res.Stdout), 240)
	}
	if sessionExpired(res.Stdout, res.Stderr) {
		return fmt.Errorf("%s: tsh session expired", op)
	}
	if err != nil && detail != "" {
		return fmt.Errorf("%s: %w: %s", op, err, clip(detail, 240))
	}
	if err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}
	if detail != "" {
		return fmt.Errorf("%s: %s", op, clip(detail, 240))
	}
	return fmt.Errorf("%s: exit %d", op, res.Code)
}

func stripANSI(s string) string {
	var b strings.Builder
	skip := false
	for i := 0; i < len(s); i++ {
		if s[i] == 0x1b {
			skip = true
			continue
		}
		if skip {
			if (s[i] >= 'A' && s[i] <= 'Z') || (s[i] >= 'a' && s[i] <= 'z') {
				skip = false
			}
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func (c *Client) tshHome() string {
	if c != nil && strings.TrimSpace(c.Home) != "" {
		return strings.TrimSpace(c.Home)
	}
	return strings.TrimSpace(os.Getenv("TELEPORT_HOME"))
}

func (c *Client) tshEnv() ([]string, error) {
	home := ""
	if c != nil {
		home = c.tshHome()
	}
	if home == "" {
		return os.Environ(), nil
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return nil, err
	}
	return withTeleportHome(os.Environ(), home), nil
}

func withTeleportHome(env []string, home string) []string {
	out := make([]string, 0, len(env)+1)
	for _, e := range env {
		if strings.HasPrefix(e, "TELEPORT_HOME=") {
			continue
		}
		out = append(out, e)
	}
	return append(out, "TELEPORT_HOME="+home)
}

func hasUser(argv []string) bool {
	for _, a := range argv {
		if a == "--user" || strings.HasPrefix(a, "--user=") {
			return true
		}
	}
	return false
}
