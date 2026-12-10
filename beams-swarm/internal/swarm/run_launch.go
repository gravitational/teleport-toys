package swarm

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// launchEnv carries the dashboard's launch id into swarm run, which writes
// launches/<id>.run once it has a run id. launchByEnv carries who launched it.
const (
	launchEnv   = "SWARM_LAUNCH_ID"
	launchByEnv = "SWARM_LAUNCHED_BY"
)

var (
	reLaunchID   = regexp.MustCompile(`^l-[0-9a-f]{16}$`)
	errLaunching = errors.New("this experiment is already starting")
)

// noteLaunch records which run a dashboard launch became and journals who
// launched it. Called from Orchestrate as soon as the run exists.
func noteLaunch(rc *RunContext) {
	id := strings.TrimSpace(os.Getenv(launchEnv))
	if rc == nil || !reLaunchID.MatchString(id) {
		return
	}
	if dir, err := SwarmDir(); err == nil {
		_ = os.WriteFile(filepath.Join(dir, "launches", id+".run"), []byte(rc.ID+"\n"), 0o600)
	}
	if by := strings.TrimSpace(os.Getenv(launchByEnv)); by != "" {
		_ = rc.AppendJournal("operator", "", by+launchedSuffix)
	}
}

const launchedSuffix = " launched this swarm from the dashboard"

// launchedBy reads who launched a run from the dashboard out of its journal.
func launchedBy(journal []JournalEvent) string {
	for _, ev := range journal {
		if ev.Kind == "operator" && strings.HasSuffix(ev.Text, launchedSuffix) {
			return Scrub(strings.TrimSuffix(ev.Text, launchedSuffix))
		}
	}
	return ""
}

// LaunchView is one swarm run started from the dashboard.
type LaunchView struct {
	ID         string `json:"id"`
	Experiment string `json:"experiment"`
	By         string `json:"by,omitempty"`
	Started    string `json:"started"`
	// State is starting (no run yet), started (run exists), exited, or failed.
	State string `json:"state"`
	RunID string `json:"run_id,omitempty"`
	Error string `json:"error,omitempty"`
	Login string `json:"login,omitempty"`
	Log   string `json:"log"`
}

// launcher runs the swarm binary for dashboard actions, so a dashboard
// start or stop does exactly what the same CLI command does.
type launcher struct {
	root  string // swarm data directory
	dir   string // working directory, where experiments/ resolve
	exe   string
	grace time.Duration

	mu       sync.Mutex
	launches []*LaunchView
	version  atomic.Uint64
}

func newLauncher(root string) *launcher {
	exe, _ := os.Executable()
	dir, _ := os.Getwd()
	return &launcher{root: root, dir: dir, exe: exe, grace: 3 * time.Second}
}

// Launches lists this dashboard's launches, newest first.
func (l *launcher) Launches() []LaunchView {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]LaunchView, 0, len(l.launches))
	for i := len(l.launches) - 1; i >= 0; i-- {
		out = append(out, *l.launches[i])
	}
	return out
}

func (l *launcher) update(v *LaunchView, fn func(*LaunchView)) {
	l.mu.Lock()
	fn(v)
	l.mu.Unlock()
	l.version.Add(1)
}

// Start runs swarm run <name> --no-dashboard in its own session, so the run
// outlives the dashboard. It waits a few seconds so early failures, such as
// an expired Teleport session, come back to the operator who clicked.
func (l *launcher) Start(name, by string) (LaunchView, error) {
	if err := ControllerWritesAllowed(); err != nil {
		return LaunchView{}, err
	}
	if l.exe == "" {
		return LaunchView{}, fmt.Errorf("cannot find the swarm executable")
	}
	ref, err := l.experimentRef(name)
	if err != nil {
		return LaunchView{}, err
	}
	l.mu.Lock()
	for _, v := range l.launches {
		if v.Experiment == name && v.State == "starting" {
			cur := *v
			l.mu.Unlock()
			return cur, errLaunching
		}
	}
	id := "l-" + newID()
	logDir := filepath.Join(l.root, "launches")
	v := &LaunchView{
		ID:         id,
		Experiment: name,
		By:         by,
		Started:    time.Now().UTC().Format(time.RFC3339),
		State:      "starting",
		Log:        filepath.Join(logDir, id+".log"),
	}
	l.launches = append(l.launches, v)
	if len(l.launches) > 50 {
		l.launches = l.launches[len(l.launches)-50:]
	}
	l.mu.Unlock()
	l.version.Add(1)

	fail := func(err error) (LaunchView, error) {
		l.update(v, func(v *LaunchView) { v.State, v.Error = "failed", err.Error() })
		return l.snapshot(v), err
	}
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		return fail(err)
	}
	logf, err := os.OpenFile(v.Log, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fail(err)
	}
	if onControllerBeam() {
		_ = logf.Close()
		return l.startManagedLaunch(v, id, ref, name, by, fail)
	}
	cmd := exec.Command(l.exe, "run", ref)
	cmd.Dir = l.dir
	cmd.Env = append(os.Environ(), launchEnv+"="+id, launchByEnv+"="+by, "NO_COLOR=1")
	cmd.Stdout, cmd.Stderr = logf, logf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	err = cmd.Start()
	_ = logf.Close()
	if err != nil {
		return fail(err)
	}
	done := make(chan struct{})
	go func() {
		werr := cmd.Wait()
		runID := l.readRunID(id)
		l.update(v, func(v *LaunchView) {
			if runID != "" {
				v.RunID = runID
			}
			if werr == nil {
				v.State = "exited"
				return
			}
			v.State = "failed"
			v.Error, v.Login = launchFailure(v.Log, werr)
		})
		close(done)
	}()
	go func() {
		tick := time.NewTicker(500 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
				if runID := l.readRunID(id); runID != "" {
					l.update(v, func(v *LaunchView) {
						if v.State == "starting" {
							v.State, v.RunID = "started", runID
						}
					})
					return
				}
			}
		}
	}()
	select {
	case <-done:
	case <-time.After(l.grace):
	}
	cur := l.snapshot(v)
	if cur.State == "failed" {
		return cur, errors.New(cur.Error)
	}
	return cur, nil
}

func (l *launcher) experimentRef(name string) (string, error) {
	path, err := locateExperiment(name, filepath.Join(l.root, experimentsDir), filepath.Join(l.dir, experimentsDir))
	if err != nil {
		return "", err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return abs, nil
}

func (l *launcher) startManagedLaunch(v *LaunchView, id, ref, name, by string, fail func(error) (LaunchView, error)) (LaunchView, error) {
	service := "swarm-run-" + sanitizeHandle(id)
	env := map[string]string{
		"HOME":                  "/home/beams",
		"BEAM_SWARM_DIR":        l.root,
		"SWARM_CONTROLLER_BEAM": selfBeamName(),
		launchEnv:               id,
		launchByEnv:             by,
		"NO_COLOR":              "1",
	}
	// The inference variables let the supervisor's live summaries reach the
	// Beam's model endpoints.
	for _, key := range []string{"PATH", "TELEPORT_HOME", "TELEPORT_PROXY", "TSH_HOME",
		"ANTHROPIC_BASE_URL", "OPENAI_BASE_URL", "ANTHROPIC_API_KEY", "OPENAI_API_KEY", "ANTHROPIC_AUTH_TOKEN"} {
		if value := strings.TrimSpace(os.Getenv(key)); value != "" {
			env[key] = value
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	err := beamInitEnsureService(ctx, service, l.exe, []string{"run", ref}, env, map[string]string{
		"managed-by": "beam-swarm",
		"component":  "supervisor",
		"launch-id":  id,
		"experiment": sanitizeHandle(name),
	})
	cancel()
	if err != nil {
		return fail(err)
	}

	done := make(chan struct{})
	go l.watchManagedLaunch(v, id, service, done)
	select {
	case <-done:
	case <-time.After(l.grace):
	}
	cur := l.snapshot(v)
	if cur.State == "failed" {
		return cur, errors.New(cur.Error)
	}
	return cur, nil
}

func (l *launcher) watchManagedLaunch(v *LaunchView, launchID, service string, done chan<- struct{}) {
	defer close(done)
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		if runID := l.readRunID(launchID); runID != "" {
			l.update(v, func(v *LaunchView) {
				v.RunID = runID
				if v.State == "starting" {
					v.State = "started"
				}
			})
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		svc, err := beamInitShow(ctx, service)
		cancel()
		if err != nil {
			l.update(v, func(v *LaunchView) {
				v.State = "failed"
				v.Error = "managed supervisor disappeared: " + err.Error()
			})
			return
		}
		finished, success, detail := beamInitServiceOutcome(svc)
		if finished {
			logCtx, logCancel := context.WithTimeout(context.Background(), 5*time.Second)
			logs, _ := beamInitLogs(logCtx, service)
			logCancel()
			if logs != "" {
				_ = os.WriteFile(v.Log, []byte(logs), 0o600)
			}
			runID := l.readRunID(launchID)
			l.update(v, func(v *LaunchView) {
				if runID != "" {
					v.RunID = runID
				}
				if success {
					v.State = "exited"
					return
				}
				v.State = "failed"
				msg, login := launchFailure(v.Log, errors.New(detail))
				v.Error, v.Login = msg, login
			})
			pruneCtx, pruneCancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = beamInitStopService(pruneCtx, service, true)
			pruneCancel()
			return
		}
		<-tick.C
	}
}

func (l *launcher) snapshot(v *LaunchView) LaunchView {
	l.mu.Lock()
	defer l.mu.Unlock()
	return *v
}

func (l *launcher) readRunID(id string) string {
	data, err := os.ReadFile(filepath.Join(l.root, "launches", id+".run"))
	if err != nil {
		return ""
	}
	if runID := strings.TrimSpace(string(data)); safeRunID(runID) {
		return runID
	}
	return ""
}

// launchFailure explains a failed swarm run from the end of its log.
func launchFailure(path string, werr error) (msg, login string) {
	data, _ := os.ReadFile(path)
	var lines []string
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if i := strings.Index(line, "Log in with: "); i >= 0 {
			login = strings.TrimSpace(line[i+len("Log in with: "):])
		}
		lines = append(lines, line)
	}
	if login != "" {
		return "The swarm user's Teleport session has expired, so the swarm could not launch.", login
	}
	if len(lines) > 6 {
		lines = lines[len(lines)-6:]
	}
	if len(lines) == 0 {
		return "swarm run exited: " + werr.Error(), ""
	}
	return Scrub(strings.Join(lines, "\n")), ""
}

const (
	cleanupPoll    = 30 * time.Second
	cleanupTimeout = 10 * time.Minute
)

// autoCleanup runs swarm cleanup --runs --due whenever a run whose swarm
// process exited still needs cleanup, so no operator has to. The command
// records each attempt and its retry backoff on the run.
func (l *launcher) autoCleanup(ctx context.Context) {
	if l.exe == "" {
		return
	}
	failures := 0
	wait := time.Duration(0)
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = cleanupPoll
		ids, err := CleanupCandidates(true)
		if err != nil || len(ids) == 0 {
			failures = 0
			continue
		}
		if err := l.cleanupOnce(ctx); err != nil {
			failures++
			wait = max(cleanupPoll, cleanupBackoff(failures))
			continue
		}
		failures = 0
	}
}

func (l *launcher) cleanupOnce(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, cleanupTimeout)
	defer cancel()
	logf, err := os.OpenFile(filepath.Join(l.root, "cleanup.log"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer logf.Close()
	cmd := exec.CommandContext(ctx, l.exe, "cleanup", "--runs", "--due")
	cmd.Dir = l.dir
	cmd.Env = append(os.Environ(), "NO_COLOR=1")
	cmd.Stdout, cmd.Stderr = logf, logf
	return cmd.Run()
}

var runControlActions = map[string]bool{"stop": true, "hold": true, "resume": true}

// Control runs swarm stop|hold|resume <run>. Stopping a run whose supervisor
// is gone waits for researchers to confirm, so it can take a while.
func (l *launcher) Control(ctx context.Context, runID, action string) error {
	if !runControlActions[action] {
		return fmt.Errorf("unknown action %q", action)
	}
	if !safeRunID(runID) {
		return fmt.Errorf("bad run id")
	}
	if l.exe == "" {
		return fmt.Errorf("cannot find the swarm executable")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, l.exe, action, runID)
	cmd.Dir = l.dir
	cmd.Env = append(os.Environ(), "NO_COLOR=1")
	out, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}
	msg := strings.TrimSpace(string(out))
	if len(msg) > 600 {
		msg = msg[len(msg)-600:]
	}
	if msg == "" {
		msg = err.Error()
	}
	return errors.New(Scrub(msg))
}
