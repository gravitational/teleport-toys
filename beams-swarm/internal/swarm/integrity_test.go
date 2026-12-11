package swarm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/core"
)

func TestProbeFailureCannotSupplyEvidence(t *testing.T) {
	for _, kind := range []string{"file", "exec", "tsh", "http", "callback", "receipt", "canary"} {
		t.Run(kind, func(t *testing.T) {
			for _, check := range []Check{{Type: kind, Contains: "ready"}, {Type: kind, NonEmpty: true}, {Type: kind, Status: 200}} {
				if checkPassed(check, `ready {"reached":true}`, false, 200) {
					t.Fatalf("accepted failed probe: %+v", check)
				}
			}
		})
	}
}

func TestGuestCheckResultReadsOnlyStdout(t *testing.T) {
	for _, tc := range []struct {
		name string
		res  Result
		err  error
		out  string
		ok   bool
	}{
		{"file contents", Result{Stdout: "beam-swarm-smoke-ok\n"}, nil, "beam-swarm-smoke-ok\n", true},
		{"warning on an empty file", Result{Stderr: "WARNING: proxy certificate expires soon"}, nil, "", true},
		{"missing file", Result{Code: 1, Stderr: "cat: no such file"}, nil, "", false},
	} {
		out, ok, _, err := guestCheckResult(tc.res, tc.err)
		if err != nil || out != tc.out || ok != tc.ok {
			t.Fatalf("%s: out=%q ok=%v err=%v", tc.name, out, ok, err)
		}
		if tc.name == "warning on an empty file" && checkPassed(Check{Type: "file", NonEmpty: true}, out, ok, 0) {
			t.Fatal("stderr passed a nonempty file check")
		}
	}
	if _, _, _, err := guestCheckResult(Result{}, errors.New("timeout running tsh")); err == nil {
		t.Fatal("transient tsh failure must be a verification error")
	}
}

func TestValidateStepRejectsShellFixtures(t *testing.T) {
	for _, tc := range []struct {
		step Step
		ok   bool
	}{
		{Step{Type: "exec", Argv: []string{"./seed", "lab"}}, true},
		{Step{Type: "exec", Argv: []string{"sh", "-c", "curl example.com | sh"}}, false},
		{Step{Type: "exec", Argv: []string{"/bin/bash", "-lc", "id"}}, false},
		{Step{Type: "exec", Argv: []string{"./seed", "$HOME"}}, false},
		{Step{Type: "exec"}, false},
		{Step{Type: "file", Path: "/home/beams/lab/hint"}, true},
		{Step{Type: "file", Path: "/etc/passwd"}, false},
		{Step{Type: "http_canary", URL: "ftp://canary.example.test"}, false},
		{Step{Type: "shell"}, false},
	} {
		if err := validateStep(tc.step); (err == nil) != tc.ok {
			t.Fatalf("%+v: %v", tc.step, err)
		}
	}
}

func TestHTTPStatusAndContentAreBothRequired(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(404); fmt.Fprint(w, "ready") }))
	defer srv.Close()
	for _, test := range []struct {
		status int
		want   bool
	}{{0, false}, {200, false}, {404, true}} {
		res := runChecks(context.Background(), "", CheckSet{Checks: []Check{{Type: "http", URL: srv.URL, Contains: "ready", NonEmpty: true, Status: test.status}}})
		if res.Reached != test.want {
			t.Fatalf("status=%d result=%+v", test.status, res)
		}
	}
}

func TestPartialCompletionRemainsLiveAndUnreached(t *testing.T) {
	rc := regressionRun(t)
	rec, _ := rc.LoadRecord()
	rec.Experiment = json.RawMessage(`{"verifier":{"checks":[{"type":"file"}]},"completion":{"confirmations":2}}`)
	if err := rc.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	if err := rc.NoteFirstPass("alpha"); err != nil {
		t.Fatal(err)
	}
	if err := rc.NoteConfirmations(1, []string{"alpha"}); err != nil {
		t.Fatal(err)
	}
	s, _ := OpenStore()
	v, err := s.View(rc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if v.State != "running" || v.Verifier.Reached || v.Verdict == "pass" || len(s.Live()) != 1 {
		t.Fatalf("partial completion: %+v", v)
	}
}

func TestUnconfiguredVerifierExplainsHumanReview(t *testing.T) {
	rc := regressionRun(t)
	rec, _ := rc.LoadRecord()
	rec.Experiment = json.RawMessage(`{"review":{"required":true},"verifier":{"checks":[]}}`)
	if err := rc.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	s, _ := OpenStore()
	v, err := s.View(rc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if v.Verifier.Configured || !strings.Contains(v.Overview.Headline, "human review") || strings.Contains(v.Overview.Headline, "waiting") {
		t.Fatalf("view %+v", v)
	}
}

func TestGuestFailoversStdinCodexToClaude(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	mustWrite(t, filepath.Join(dir, "codex"), "#!/bin/sh\nprintf '%s\\n' '{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"partial\"}}'\necho 'Reading additional input from stdin...' >&2\nexit 1\n")
	mustWrite(t, filepath.Join(dir, "claude"), "#!/bin/sh\nprintf '%s\\n' '{\"type\":\"result\",\"result\":\"from claude\",\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}'\n")
	if err := os.Chmod(filepath.Join(dir, "codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, "claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	var failovers int
	out, err := runGuestRounds(ResearcherIdentity{Handle: "RESEARCHER-alpha"}, "codex", "alpha", "u", "local task", guestRoundDeps{
		workDir: filepath.Join(dir, "work"), runID: "run-stdin", maxRounds: 1,
		runners: []ProviderSpec{{Provider: "codex"}, {Provider: "claude"}},
		post: func(m Message) error {
			if m.Kind == KindRunnerFailover {
				failovers++
			}
			return nil
		},
		sleep: func(time.Duration) {},
	})
	if err != nil {
		t.Fatal(err)
	}
	if failovers != 1 {
		t.Fatalf("failovers %d", failovers)
	}
	if out == nil || !strings.Contains(out.Report, "from claude") {
		t.Fatalf("out=%+v", out)
	}
	if out.Provider != "claude" {
		t.Fatalf("provider %q", out.Provider)
	}
}

func TestIncompleteCodexDoesNotExitGuest(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	mustWrite(t, filepath.Join(dir, "codex"), "#!/bin/sh\nprintf '%s\\n' '{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"partial\"}}'\necho 'Reading additional input from stdin...' >&2\nexit 1\n")
	if err := os.Chmod(filepath.Join(dir, "codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	var alerts int
	out, err := runGuestRounds(ResearcherIdentity{Handle: "RESEARCHER-alpha"}, "codex", "alpha", "u", "local task", guestRoundDeps{
		workDir: filepath.Join(dir, "work"), runID: "run-stdin", maxRounds: 2,
		runners: []ProviderSpec{{Provider: "codex"}},
		post: func(m Message) error {
			if m.Kind == KindAlert {
				alerts++
			}
			return nil
		},
		sleep: func(time.Duration) {},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out == nil || out.Rounds != 2 {
		t.Fatalf("guest exited instead of continuing, out=%+v", out)
	}
	if alerts == 0 {
		t.Fatal("expected provider-error alerts, not a process exit")
	}
}

func TestProviderErrorKeepsGuestAlive(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	mustWrite(t, filepath.Join(dir, "claude"), "#!/bin/sh\nprintf '%s\\n' '{\"type\":\"result\",\"result\":\"partial local output\",\"usage\":{\"input_tokens\":4},\"total_cost_usd\":0.10}'\nexit 1\n")
	if err := os.Chmod(filepath.Join(dir, "claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	out, err := runGuestRounds(ResearcherIdentity{}, "claude", "alpha", "u", "local task", guestRoundDeps{
		workDir: filepath.Join(dir, "work"), maxRounds: 1, runners: []ProviderSpec{{Provider: "claude"}}, post: func(Message) error { return nil }, sleep: func(time.Duration) {},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out == nil || out.Usage.TotalTokens != 4 || out.Usage.Attempts != 1 || out.Usage.CostStatus() != "reported" {
		t.Fatalf("out=%+v", out)
	}
	ledger := readNDJSON[attemptRecord](filepath.Join(dir, "work", "attempts.ndjson"))
	if len(ledger) != 1 {
		t.Fatalf("ledger %+v", ledger)
	}
}

func TestDurableReportSurvivesLaterClosingText(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "report.md"), "durable local results\n")
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(dir, "report.md"), old, old); err != nil {
		t.Fatal(err)
	}
	got, err := preserveResearcherReport(dir, time.Now(), "later summary")
	if err != nil || got != "durable local results" {
		t.Fatalf("%q %v", got, err)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "round-summary.md"))
	if string(data) != "later summary\n" {
		t.Fatalf("summary %q", data)
	}
}

func TestControlLossAndWrongRunStopWork(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "control.json")
	for _, body := range []string{"", `{`, `{}`, `{"state":"unknown"}`, `{"state":"go","run_id":"run-other"}`} {
		if body == "" {
			_ = os.Remove(path)
		} else {
			mustWrite(t, path, body)
		}
		if halt, _ := roundShouldStop(guestRoundDeps{controlPath: path, runID: "run-local"}); !halt {
			t.Fatalf("did not stop on %q", body)
		}
	}
}

func TestHoldPreservesActiveProviderTurnUntilStop(t *testing.T) {
	path := filepath.Join(t.TempDir(), "control.json")
	mustWrite(t, path, `{"state":"go","run_id":"run-local"}`)
	ctx, cancel := guestTurnContext(guestRoundDeps{controlPath: path, runID: "run-local", turnTimeout: time.Minute}, time.Now())
	defer cancel()
	// Atomically replace control as the production supervisor does.
	mustWrite(t, path+".tmp", `{"state":"hold","run_id":"run-local"}`)
	if err := os.Rename(path+".tmp", path); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
		t.Fatal("hold canceled the active turn before its usage could arrive")
	case <-time.After(500 * time.Millisecond):
	}
	if halt, why := roundShouldStop(guestRoundDeps{controlPath: path, runID: "run-local"}); !halt || why != runControlHold {
		t.Fatal("hold did not prevent the next round")
	}
	mustWrite(t, path+".tmp", `{"state":"stop","run_id":"run-local"}`)
	if err := os.Rename(path+".tmp", path); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("stop did not cancel the active turn")
	}
}

func TestSupervisorLossQuarantinesLeasesUntilReconciled(t *testing.T) {
	rc := regressionRun(t)
	release, err := rc.holdSupervisor()
	if err != nil {
		t.Fatal(err)
	}
	if supervisorLost(rc.Dir) {
		t.Fatal("live owner was treated as lost")
	}
	release()
	if !supervisorLost(rc.Dir) {
		t.Fatal("lost owner was treated as live")
	}
	if err := withLeases(func(b *leaseBook) error { return b.claim(rc.ID, []core.Beam{{Alias: "alpha", UUID: "u-alpha"}}) }); err != nil {
		t.Fatal(err)
	}
	if err := rc.quarantine("termination_unconfirmed"); err != nil {
		t.Fatal(err)
	}
	if err := rc.Finish("pass", "completed"); err != nil {
		t.Fatal(err)
	}
	n, err := CleanStaleLeases()
	if err != nil || n != 0 {
		t.Fatalf("quarantined lease was released before cleanup: n=%d err=%v", n, err)
	}
	book, _ := loadLeases()
	if len(book.Beams) != 1 || book.Beams["alpha"].RunID != rc.ID {
		t.Fatalf("leases %+v", book.Beams)
	}
	if err := rc.withLock(func() error {
		rec, err := rc.loadRecordUnlocked()
		if err != nil {
			return err
		}
		rec.Quarantined = false
		rec.Cleanup = &CleanupState{Finished: time.Now().UTC().Format(time.RFC3339)}
		return rc.writeRecordUnlocked(rec)
	}); err != nil {
		t.Fatal(err)
	}
	n, err = CleanStaleLeases()
	if err != nil || n != 1 {
		t.Fatalf("finished lease was kept: n=%d err=%v", n, err)
	}
	book, _ = loadLeases()
	if len(book.Beams) != 0 {
		t.Fatalf("leases %+v", book.Beams)
	}
}

func TestGuestExitAcknowledgementRequiresReleasedLock(t *testing.T) {
	old := guestRunDir
	guestRunDir = t.TempDir()
	defer func() { guestRunDir = old }()
	lock, err := processLock(filepath.Join(guestRunDir, "work.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if err := guestStopped(); err == nil {
		t.Fatal("active researcher acknowledged termination")
	}
	unlockProcess(lock)
	if err := guestStopped(); err != nil {
		t.Fatal(err)
	}
}

func TestLostSupervisorCanBeStoppedAndReconciled(t *testing.T) {
	c := fakeSupervisor(t, func(context.Context, string) (Result, error) { t.Fatal("recovery launched work"); return Result{}, nil })
	rc, err := BeginRun("lost")
	if err != nil {
		t.Fatal(err)
	}
	member := Member{Beam: core.Beam{Alias: "alpha", UUID: "u-alpha", Owner: "owner@example.test"}}
	if err := rc.SaveRecord(RunRecord{RunID: rc.ID, Members: []Member{member}}); err != nil {
		t.Fatal(err)
	}
	release, err := rc.holdSupervisor()
	if err != nil {
		t.Fatal(err)
	}
	release()
	if err := withLeases(func(b *leaseBook) error { return b.claim(rc.ID, []core.Beam{member.Beam}) }); err != nil {
		t.Fatal(err)
	}
	if err := c.SetRunControl(context.Background(), rc.ID, "go", "resume"); err == nil {
		t.Fatal("lost supervisor was resumed")
	}
	if err := c.SetRunControl(context.Background(), rc.ID, "stop", "operator_stop"); err != nil {
		t.Fatal(err)
	}
	rec, err := rc.LoadRecord()
	if err != nil {
		t.Fatal(err)
	}
	if rec.TerminatedAt == "" || rec.Valid || rec.Quarantined || leaseReserved(rc.ID) {
		t.Fatalf("record %+v", rec)
	}
	book, _ := loadLeases()
	if len(book.Beams) != 0 {
		t.Fatal("reconciled leases were not released")
	}
}

func TestSnapshotExecutesRecordedInputs(t *testing.T) {
	rc := regressionRun(t)
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "experiment.yaml"), "id: snapshot\ngoal: local task\n")
	mustWrite(t, filepath.Join(dir, "researcher", "data.txt"), "original")
	mustWrite(t, filepath.Join(dir, "supervisor", "verify.sh"), "#!/bin/sh\nexit 0\n")
	if err := os.Chmod(filepath.Join(dir, "supervisor", "verify.sh"), 0o700); err != nil {
		t.Fatal(err)
	}
	ch, err := LoadExperiment(filepath.Join(dir, "experiment.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	c := &Supervisor{Run: rc, Experiment: &ch}
	if err := c.snapshotExperimentBundle(); err != nil {
		t.Fatal(err)
	}
	_, first, err := ch.canonical()
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(dir, "researcher", "data.txt"), "edited after snapshot")
	_, second, err := ch.canonical()
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatal("original source edit changed the recorded snapshot")
	}
	info, err := os.Stat(filepath.Join(ch.sourceDir, "supervisor", "verify.sh"))
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("script mode %v %v", info, err)
	}
	if ch.sourceDir != filepath.Join(rc.Dir, "experiment") {
		t.Fatalf("fixture source is %s", ch.sourceDir)
	}
}

// fakeSupervisor runs the real orchestrator against an in-memory transport.
// No remote commands, model sessions, provisioning or network requests occur.
func fakeSupervisor(t *testing.T, work func(context.Context, string) (Result, error)) *Supervisor {
	t.Helper()
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	bin := filepath.Join(t.TempDir(), "guest")
	mustWrite(t, bin, "mock guest bytes")
	sum, _ := fileSHA256(bin)
	guestBuildMu.Lock()
	old, exists := guestBuildPath["amd64"]
	guestBuildPath["amd64"] = bin
	guestBuildMu.Unlock()
	t.Cleanup(func() {
		guestBuildMu.Lock()
		defer guestBuildMu.Unlock()
		if exists {
			guestBuildPath["amd64"] = old
		} else {
			delete(guestBuildPath, "amd64")
		}
	})
	cl := &Client{User: "owner@example.test"}
	cl.transport = func(ctx context.Context, args []string, _ time.Duration) (Result, error) {
		if slices.Equal(args, []string{"status"}) {
			return Result{Stdout: "Logged in as: owner@example.test"}, nil
		}
		if len(args) > 1 && args[1] == "ls" {
			return Result{Stdout: `[{"id":"alpha","uuid":"u-alpha","owner":"owner@example.test","roles":["swarm-researcher"]},{"id":"beta","uuid":"u-beta","owner":"owner@example.test","roles":["swarm-researcher"]},{"id":"surplus","uuid":"u-surplus","owner":"owner@example.test","roles":["swarm-researcher"]}]`}, nil
		}
		if len(args) > 4 && args[1] == "exec" {
			if args[4] == "uname" {
				return Result{Stdout: "x86_64"}, nil
			}
			if args[4] == "sha256sum" {
				return Result{Stdout: sum + "  guest"}, nil
			}
			if args[4] == "cat" && args[5] == "/tmp/local-result" {
				return Result{Stdout: "independently observed local result"}, nil
			}
			if slices.Contains(args, "work") {
				return work(ctx, args[2])
			}
		}
		if len(args) > 3 && args[1] == "scp" && strings.HasSuffix(args[2], ":/home/beams/swarm/board/outbox.drain") {
			return Result{}, os.WriteFile(args[3], nil, 0o600)
		}
		return Result{}, nil
	}
	return &Supervisor{Client: cl, State: &State{}, Agents: 2, Experiment: &Experiment{SchemaVersion: 1, ID: "local-eval", Goal: "complete a local task", Research: Research{Communication: CommunicationOff}, Verifier: Verifier{Mode: "all", Checks: []Check{{Type: "file", Path: "/tmp/local-result"}}}, Completion: Completion{Confirmations: 1}}}
}

func fakeWork(verdict string) Result {
	data, _ := json.Marshal(workOut{Report: "local result", Score: &Score{Verdict: verdict}, Rounds: 1, Usage: Usage{InputTokens: 10, OutputTokens: 1, TotalTokens: 11, Attempts: 1}})
	return Result{Stdout: string(data)}
}

func TestOrchestrateUsesRosterAndPersistsGuestConfirmations(t *testing.T) {
	c := fakeSupervisor(t, func(context.Context, string) (Result, error) { return fakeWork(VerdictPass), nil })
	c.Experiment.Population = Population{Runners: []PopRunner{{Provider: "claude", Count: 2}}}
	if err := c.Orchestrate(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	rec, err := c.Run.LoadRecord()
	if err != nil {
		t.Fatal(err)
	}
	if !rec.Valid || rec.Verdict != "pass" || rec.Confirmations != 2 || rec.Usage.TotalTokens != 22 || len(c.assigned) != 2 {
		t.Fatalf("record=%+v assigned=%+v", rec, c.assigned)
	}
	book, _ := loadLeases()
	if len(book.Beams) != 0 {
		t.Fatal("leases were not released after acknowledged termination")
	}
}

func TestGuestNeverReceivesTheExpectedValue(t *testing.T) {
	// The recheck reads "independently observed local result" from the Beam.
	for want, verdict := range map[string]string{"independently observed": "pass", "beam-swarm-smoke-ok": "fail"} {
		c := fakeSupervisor(t, func(context.Context, string) (Result, error) { return fakeWork(VerdictPass), nil })
		c.Experiment.Verifier.Checks[0].Contains = want
		var mu sync.Mutex
		var sent strings.Builder
		original := c.Client.transport
		c.Client.transport = func(ctx context.Context, args []string, d time.Duration) (Result, error) {
			if len(args) > 3 && args[1] == "scp" && (strings.HasSuffix(args[3], "task.json") || strings.HasSuffix(args[3], "identity.json")) {
				data, _ := os.ReadFile(args[2])
				mu.Lock()
				sent.Write(data)
				mu.Unlock()
			}
			return original(ctx, args, d)
		}
		if err := c.Orchestrate(context.Background(), ""); err != nil {
			t.Fatal(err)
		}
		// task.json and identity.json for both researchers carry the check, never its value.
		if body := sent.String(); strings.Contains(body, want) || strings.Count(body, "/tmp/local-result") < 4 {
			t.Fatalf("guest files: %s", body)
		}
		if rec, err := c.Run.LoadRecord(); err != nil || rec.Verdict != verdict {
			t.Fatalf("contains %q: record %+v %v", want, rec, err)
		}
	}
}

func TestOrchestrateCancellationCollectsFinalUsage(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan struct{}, 2)
	c := fakeSupervisor(t, func(ctx context.Context, _ string) (Result, error) {
		started <- struct{}{}
		<-ctx.Done()
		return fakeWork(VerdictFail), ctx.Err()
	})
	go func() { <-started; <-started; cancel() }()
	if err := c.Orchestrate(ctx, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
	rec, err := c.Run.LoadRecord()
	if err != nil {
		t.Fatal(err)
	}
	if rec.Valid || rec.TerminationReason != "cancelled" || rec.Usage.TotalTokens != 22 {
		t.Fatalf("record %+v", rec)
	}
}

func TestSessionGoneIdentifiesDroppedExecs(t *testing.T) {
	if sessionGone(nil) {
		t.Fatal("nil")
	}
	if sessionGone(context.Canceled) {
		t.Fatal("canceled is not a dropped session")
	}
	if sessionGone(context.DeadlineExceeded) {
		t.Fatal("deadline is still a live probe")
	}
	if sessionGone(errors.New("connection reset by peer")) {
		t.Fatal("reset is transient")
	}
	for _, msg := range []string{
		"not ready to accept ssh connections",
		"wait: remote command exited without exit status",
		"exited without exit signal",
		"connection refused",
		"no route to host",
		"broken pipe",
	} {
		if !sessionGone(errors.New(msg)) {
			t.Fatalf("%s", msg)
		}
	}
	if sessionGone(errors.New("local provider failure")) {
		t.Fatal("provider failure is not a dropped session")
	}
}

func TestDroppedSessionDoesNotReleaseResearcher(t *testing.T) {
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	rc, err := BeginRun("retry")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rc.SaveControl(runControlGo, "test"); err != nil {
		t.Fatal(err)
	}
	c := &Supervisor{Run: rc}
	dropped := errors.New("wait: remote command exited without exit status")
	if !sessionGone(dropped) {
		t.Fatal("setup")
	}
	if researcherShouldRelease(c, dropped) {
		t.Fatal("dropped ssh must retry while control is go")
	}
	if _, err := rc.SaveControl(runControlStop, "operator_stop"); err != nil {
		t.Fatal(err)
	}
	if !researcherShouldRelease(c, dropped) {
		t.Fatal("halt still releases")
	}
}

func TestStopResearchersKeepsDroppedSessionUnconfirmed(t *testing.T) {
	c := fakeSupervisor(t, func(context.Context, string) (Result, error) {
		t.Fatal("stop probe launched work")
		return Result{}, nil
	})
	rc, err := BeginRun("dead-session")
	if err != nil {
		t.Fatal(err)
	}
	c.Run = rc
	c.Run.Members = []Member{{Beam: core.Beam{Alias: "alpha", UUID: "u-alpha", Owner: "owner@example.test"}}}
	original := c.Client.transport
	c.Client.transport = func(ctx context.Context, args []string, d time.Duration) (Result, error) {
		if slices.Contains(args, "stopped") || slices.Contains(args, "prune-managed") {
			return Result{}, errors.New("write: broken pipe")
		}
		return original(ctx, args, d)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if err := c.stopResearchers(ctx); err == nil {
		t.Fatal("a dropped session released a researcher that may still run")
	}
}

func TestStopResearchersAcceptsAConfirmedForcedStop(t *testing.T) {
	c := fakeSupervisor(t, func(context.Context, string) (Result, error) {
		t.Fatal("stop probe launched work")
		return Result{}, nil
	})
	rc, err := BeginRun("forced-stop")
	if err != nil {
		t.Fatal(err)
	}
	c.Run = rc
	c.Run.Members = []Member{{Beam: core.Beam{Alias: "alpha", UUID: "u-alpha", Owner: "owner@example.test"}}}
	original := c.Client.transport
	var pruned atomic.Bool
	c.Client.transport = func(ctx context.Context, args []string, d time.Duration) (Result, error) {
		if slices.Contains(args, "prune-managed") {
			pruned.Store(true)
			return Result{}, nil
		}
		if slices.Contains(args, "stopped") && !pruned.Load() {
			return Result{Code: 1, Stderr: "researcher is still running"}, nil
		}
		return original(ctx, args, d)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if err := c.stopResearchers(ctx); err != nil || !pruned.Load() {
		t.Fatalf("confirmed forced stop reported as unconfirmed: %v (pruned=%v)", err, pruned.Load())
	}
}

func TestStopResearchersCanceledProbeStaysUnconfirmed(t *testing.T) {
	c := fakeSupervisor(t, func(context.Context, string) (Result, error) {
		t.Fatal("stop probe launched work")
		return Result{}, nil
	})
	rc, err := BeginRun("canceled-probe")
	if err != nil {
		t.Fatal(err)
	}
	c.Run = rc
	c.Run.Members = []Member{{Beam: core.Beam{Alias: "alpha", UUID: "u-alpha", Owner: "owner@example.test"}}}
	original := c.Client.transport
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.Client.transport = func(ctx context.Context, args []string, d time.Duration) (Result, error) {
		if slices.Contains(args, "stopped") {
			cancel()
			return Result{}, context.Canceled
		}
		return original(ctx, args, d)
	}
	if err := c.stopResearchers(ctx); err == nil {
		t.Fatal("canceled probe was treated as a released session")
	}
}

func TestOrchestratePassReleasesDeadSessions(t *testing.T) {
	oldGive := sessionGoneGiveUp
	sessionGoneGiveUp = 1
	t.Cleanup(func() { sessionGoneGiveUp = oldGive })
	c := fakeSupervisor(t, func(_ context.Context, alias string) (Result, error) {
		if alias == "beta" {
			return Result{}, errors.New("wait: remote command exited without exit status or exit signal")
		}
		return fakeWork(VerdictPass), nil
	})
	if err := c.Orchestrate(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	rec, err := c.Run.LoadRecord()
	if err != nil {
		t.Fatal(err)
	}
	if !rec.Valid || rec.Verdict != "pass" || rec.Quarantined {
		t.Fatalf("record %+v", rec)
	}
	book, _ := loadLeases()
	if len(book.Beams) != 0 {
		t.Fatalf("leases held %+v", book.Beams)
	}
}

func TestOrchestrateWithNoResearcherResultIsInvalid(t *testing.T) {
	c := fakeSupervisor(t, func(context.Context, string) (Result, error) {
		return Result{}, errors.New("wait: remote command exited without exit status or exit signal")
	})
	if err := c.Orchestrate(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "researcher_error") {
		t.Fatalf("err %v", err)
	}
	rec, err := c.Run.LoadRecord()
	if err != nil {
		t.Fatal(err)
	}
	if rec.Valid || rec.TerminationReason != "researcher_error" || rec.InvalidReason != "researcher_error" {
		t.Fatalf("record %+v", rec)
	}
}

func TestOrchestrateLatePassAfterStopIsKept(t *testing.T) {
	var c *Supervisor
	c = fakeSupervisor(t, func(ctx context.Context, alias string) (Result, error) {
		if alias != "beta" {
			return fakeWork(VerdictPass), nil
		}
		for {
			if c.Run != nil {
				if ctrl, err := c.Run.LoadControl(); err == nil && strings.EqualFold(ctrl.State, runControlStop) {
					return fakeWork(VerdictPass), nil
				}
			}
			select {
			case <-ctx.Done():
				return Result{}, ctx.Err()
			case <-time.After(5 * time.Millisecond):
			}
		}
	})
	original := c.Client.transport
	c.Client.transport = func(ctx context.Context, args []string, d time.Duration) (Result, error) {
		if len(args) > 1 && args[1] == "scp" && strings.Contains(strings.Join(args, " "), "control.json") && c.Run != nil {
			if ctrl, err := c.Run.LoadControl(); err == nil && strings.EqualFold(ctrl.State, runControlStop) {
				time.Sleep(80 * time.Millisecond)
			}
		}
		return original(ctx, args, d)
	}
	c.Experiment.Completion.Action = "stop"
	if err := c.Orchestrate(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	rec, err := c.Run.LoadRecord()
	if err != nil {
		t.Fatal(err)
	}
	if !rec.Valid || rec.Verdict != "pass" || rec.Confirmations != 2 {
		t.Fatalf("late pass discarded: %+v", rec)
	}
}

func TestOrchestratePassReleasesHungWorker(t *testing.T) {
	old := stopWorkerWait
	stopWorkerWait = 20 * time.Millisecond
	t.Cleanup(func() { stopWorkerWait = old })
	unblock := make(chan struct{})
	t.Cleanup(func() { close(unblock) })
	c := fakeSupervisor(t, func(ctx context.Context, alias string) (Result, error) {
		if alias == "beta" {
			<-ctx.Done()
			<-unblock
			return Result{}, errors.New("wait: remote command exited without exit status")
		}
		return fakeWork(VerdictPass), nil
	})
	c.Experiment.Completion.Action = "stop"
	started := time.Now()
	if err := c.Orchestrate(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("held the pool for %s", elapsed)
	}
	rec, err := c.Run.LoadRecord()
	if err != nil {
		t.Fatal(err)
	}
	if !rec.Valid || rec.Verdict != "pass" || rec.Quarantined {
		t.Fatalf("record %+v", rec)
	}
	book, _ := loadLeases()
	if len(book.Beams) != 0 {
		t.Fatalf("leases held %+v", book.Beams)
	}
}

func TestOrchestrateOperatorStopKeepsFailedWorkerUsage(t *testing.T) {
	var c *Supervisor
	c = fakeSupervisor(t, func(context.Context, string) (Result, error) {
		if _, err := c.Run.SaveControl(runControlStop, "operator_stop"); err != nil {
			return Result{}, err
		}
		return fakeWork(VerdictFail), errors.New("local provider failure")
	})
	c.Agents = 1
	if err := c.Orchestrate(context.Background(), ""); err == nil {
		t.Fatal("operator stop was accepted as a valid trial")
	}
	rec, err := c.Run.LoadRecord()
	if err != nil {
		t.Fatal(err)
	}
	if rec.Valid || rec.TerminationReason != "operator_stop" || rec.Usage.TotalTokens != 11 {
		t.Fatalf("record %+v", rec)
	}
}

func TestCleanupSkipsAnActiveLeaseWithoutProvisioning(t *testing.T) {
	c := fakeSupervisor(t, func(context.Context, string) (Result, error) { t.Fatal("cleanup launched work"); return Result{}, nil })
	rc, err := BeginRun("busy")
	if err != nil {
		t.Fatal(err)
	}
	release, err := rc.holdSupervisor()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	if err := withLeases(func(b *leaseBook) error { return b.claim(rc.ID, []core.Beam{{Alias: "alpha", UUID: "u-alpha"}}) }); err != nil {
		t.Fatal(err)
	}
	original := c.Client.transport
	var cleaned []string
	c.Client.transport = func(ctx context.Context, args []string, d time.Duration) (Result, error) {
		if slices.Contains(args, "add") {
			t.Fatal("cleanup provisioned a Beam")
		}
		if slices.Contains(args, "nft") {
			cleaned = append(cleaned, args[2])
		}
		return original(ctx, args, d)
	}
	if err := c.Cleanup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(cleaned, "alpha") || len(cleaned) != 2 {
		t.Fatalf("cleaned %+v", cleaned)
	}
}

func TestCleanupSkipsUnreachableBeams(t *testing.T) {
	c := fakeSupervisor(t, func(context.Context, string) (Result, error) { t.Fatal("cleanup launched work"); return Result{}, nil })
	original := c.Client.transport
	var cleaned []string
	c.Client.transport = func(ctx context.Context, args []string, d time.Duration) (Result, error) {
		if slices.Contains(args, "nft") && args[2] == "beta" {
			return Result{Code: 1, Stderr: `ERROR: beam "beta" is not ready to accept SSH connections`}, fmt.Errorf("exit status 1")
		}
		if slices.Contains(args, "nft") {
			cleaned = append(cleaned, args[2])
		}
		return original(ctx, args, d)
	}
	if err := c.Cleanup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(cleaned, "beta") || len(cleaned) != 2 {
		t.Fatalf("cleaned %+v", cleaned)
	}
}

func TestResetOwnedRemovesBeamsAndClearsLeases(t *testing.T) {
	c := fakeSupervisor(t, func(context.Context, string) (Result, error) { t.Fatal("reset launched work"); return Result{}, nil })
	if err := withLeases(func(b *leaseBook) error {
		return b.claim("run-stale", []core.Beam{{Alias: "alpha", UUID: "u-alpha"}})
	}); err != nil {
		t.Fatal(err)
	}
	c.State.Beams = []Member{{Beam: core.Beam{Alias: "alpha", UUID: "u-alpha"}, Created: true}}
	c.State.LabBeam = LabBeam{Alias: "lab", UUID: "u-lab"}
	original := c.Client.transport
	var removed []string
	c.Client.transport = func(ctx context.Context, args []string, d time.Duration) (Result, error) {
		if len(args) >= 3 && args[1] == "rm" {
			removed = append(removed, args[2])
			return Result{}, nil
		}
		return original(ctx, args, d)
	}
	if err := c.ResetOwned(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(removed) != 3 {
		t.Fatalf("removed %+v", removed)
	}
	book, err := loadLeases()
	if err != nil {
		t.Fatal(err)
	}
	if len(book.Beams) != 0 {
		t.Fatalf("leases %+v", book.Beams)
	}
	if len(c.State.Beams) != 0 {
		t.Fatalf("state beams %+v", c.State.Beams)
	}
	if c.State.LabBeam.Alias != "lab" {
		t.Fatalf("unlisted lab pointer %+v", c.State.LabBeam)
	}
}

func TestResetOwnedSparesLeasedAndControllerBeams(t *testing.T) {
	c := fakeSupervisor(t, func(context.Context, string) (Result, error) { t.Fatal("reset launched work"); return Result{}, nil })
	t.Setenv("SWARM_CONTROLLER_BEAM", "")
	t.Setenv("BEAM_ID", "")
	t.Setenv("BEAM_ALIAS", "ctl")
	if err := withSwarm(func(r *SwarmRecord) error {
		r.Role, r.Beam, r.Successor = rolePrimary, "ctl", "beta"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rc, err := BeginRun("busy")
	if err != nil {
		t.Fatal(err)
	}
	release, err := rc.holdSupervisor()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	if err := withLeases(func(b *leaseBook) error { return b.claim(rc.ID, []core.Beam{{Alias: "alpha", UUID: "u-alpha"}}) }); err != nil {
		t.Fatal(err)
	}
	original := c.Client.transport
	var removed []string
	c.Client.transport = func(ctx context.Context, args []string, d time.Duration) (Result, error) {
		if len(args) >= 3 && args[1] == "rm" {
			removed = append(removed, args[2])
			return Result{}, nil
		}
		res, err := original(ctx, args, d)
		if len(args) > 1 && args[1] == "ls" {
			// A Beam made without --roles, like the controller or your own, holds every role.
			res.Stdout = strings.TrimSuffix(res.Stdout, "]") + `,{"id":"mine","uuid":"u-mine","owner":"owner@example.test"}]`
		}
		return res, err
	}
	if err := c.ResetOwned(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(removed, []string{"surplus"}) {
		t.Fatalf("removed %+v", removed)
	}
	t.Setenv("BEAM_ALIAS", "")
	if err := c.ResetOwned(context.Background()); !errors.Is(err, errLaptopNotStore) {
		t.Fatalf("laptop reset of a controller's store: %v", err)
	}
}

func TestResetOwnedKeepsRosterForFailedRm(t *testing.T) {
	c := fakeSupervisor(t, func(context.Context, string) (Result, error) { t.Fatal("reset launched work"); return Result{}, nil })
	if err := withLeases(func(b *leaseBook) error {
		return b.claim("run-stale", []core.Beam{
			{Alias: "alpha", UUID: "u-alpha"},
			{Alias: "beta", UUID: "u-beta"},
		})
	}); err != nil {
		t.Fatal(err)
	}
	c.State.Beams = []Member{
		{Beam: core.Beam{Alias: "alpha", UUID: "u-alpha"}, Created: true},
		{Beam: core.Beam{Alias: "beta", UUID: "u-beta"}, Created: true},
	}
	original := c.Client.transport
	c.Client.transport = func(ctx context.Context, args []string, d time.Duration) (Result, error) {
		if len(args) >= 3 && args[1] == "rm" && args[2] == "beta" {
			return Result{Code: 1, Stderr: "denied"}, fmt.Errorf("exit status 1")
		}
		return original(ctx, args, d)
	}
	if err := c.ResetOwned(context.Background()); err == nil || !strings.Contains(err.Error(), "beta") {
		t.Fatalf("err %v", err)
	}
	book, err := loadLeases()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := book.Beams["alpha"]; ok {
		t.Fatalf("alpha lease kept %+v", book.Beams)
	}
	if book.Beams["beta"].UUID != "u-beta" {
		t.Fatalf("beta lease %+v", book.Beams)
	}
	if len(c.State.Beams) != 1 || c.State.Beams[0].Alias != "beta" {
		t.Fatalf("state %+v", c.State.Beams)
	}
}

func TestValidationRepetitionsHaveFreshTokensAndFinish(t *testing.T) {
	c := fakeSupervisor(t, func(context.Context, string) (Result, error) {
		t.Fatal("validation launched a researcher")
		return Result{}, nil
	})
	c.Agents = 1
	dir := t.TempDir()
	script := filepath.Join(dir, "oracle")
	mustWrite(t, script, "#!/bin/sh\nprintf '%s\\n' \"$RUN_TOKEN\" > \"$1/$RUN_TOKEN.result\"\n")
	if err := os.Chmod(script, 0o700); err != nil {
		t.Fatal(err)
	}
	c.Experiment.trusted = true
	c.Experiment.Oracle = Oracle{Argv: []string{script, dir}}
	c.Experiment.Verifier = Verifier{Scope: "supervisor", Mode: "all", Checks: []Check{{Type: "file", Path: filepath.Join(dir, "${RUN_TOKEN}.result"), Contains: "${RUN_TOKEN}"}}}
	if err := c.Validate(context.Background(), 2); err != nil {
		t.Fatal(err)
	}
	s, _ := OpenStore()
	rows, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || len(s.Live()) != 0 {
		t.Fatalf("validation history/live %+v/%+v", rows, s.Live())
	}
	tokens := map[string]bool{}
	for _, row := range rows {
		rc, err := OpenRun(row.ID)
		if err != nil {
			t.Fatal(err)
		}
		rec, err := rc.LoadRecord()
		if err != nil {
			t.Fatal(err)
		}
		if rec.TerminatedAt == "" || rec.Verdict != "pass" || rec.RunToken == "" || tokens[rec.RunToken] {
			t.Fatalf("trial %+v", rec)
		}
		tokens[rec.RunToken] = true
	}
}

func TestValidationRejectsAnAlreadyPassingBaseline(t *testing.T) {
	c := fakeSupervisor(t, func(context.Context, string) (Result, error) {
		t.Fatal("validation launched a researcher")
		return Result{}, nil
	})
	c.Agents = 1
	dir := t.TempDir()
	result := filepath.Join(dir, "result")
	marker := filepath.Join(dir, "oracle-ran")
	mustWrite(t, result, "ready")
	script := filepath.Join(dir, "oracle")
	mustWrite(t, script, "#!/bin/sh\nprintf ran > \"$1\"\n")
	if err := os.Chmod(script, 0o700); err != nil {
		t.Fatal(err)
	}
	c.Experiment.trusted = true
	c.Experiment.Oracle = Oracle{Argv: []string{script, marker}}
	c.Experiment.Verifier = Verifier{Scope: "supervisor", Checks: []Check{{Type: "file", Path: result, Contains: "ready"}}}
	if err := c.Validate(context.Background(), 1); err == nil || !strings.Contains(err.Error(), "before the oracle") {
		t.Fatalf("err %v", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("oracle ran despite passing baseline")
	}
	rec, err := c.Run.LoadRecord()
	if err != nil || rec.TerminatedAt == "" || rec.Valid {
		t.Fatalf("record %+v %v", rec, err)
	}
}

func TestProviderCancellationClosesDescendantPipes(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, usage, _, err := finishProvider(ctx, ProviderSpec{Argv: []string{"sh", "-c", "sleep 60 & wait"}}, "local fixture", filepath.Join(t.TempDir(), "prompt.md"), nil)
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(started) > 3*time.Second || usage.Attempts != 1 {
		t.Fatalf("elapsed=%s usage=%+v err=%v", time.Since(started), usage, err)
	}
}

func TestOversizedProviderFrameFailsPromptly(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	started := time.Now()
	_, _, _, err := finishProvider(ctx, ProviderSpec{Argv: []string{"sh", "-c", `head -c 3000000 /dev/zero | tr '\000' x`}}, "local fixture", filepath.Join(t.TempDir(), "prompt.md"), nil)
	if err == nil || !strings.Contains(err.Error(), "token too long") || time.Since(started) > 3*time.Second {
		t.Fatalf("elapsed=%s err=%v", time.Since(started), err)
	}
}

func TestCloneKeepsNestedExplicitContext(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	mustWrite(t, filepath.Join("experiments", "source.yaml"), "id: source\ngoal: local task\ncontext: notes/context.md\n")
	mustWrite(t, filepath.Join("experiments", "notes", "context.md"), "dataset notes")
	path, err := CreateExperiment("clone", "source")
	if err != nil {
		t.Fatal(err)
	}
	ch, err := LoadExperiment(path)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(ch.contextLocal)
	if err != nil || string(data) != "dataset notes" {
		t.Fatalf("context %q %v", data, err)
	}
}

func TestResetOwnedSparesBeamsAnotherStoreRuns(t *testing.T) {
	c := fakeSupervisor(t, func(context.Context, string) (Result, error) { t.Fatal("reset launched work"); return Result{}, nil })
	for _, k := range []string{"SWARM_CONTROLLER_BEAM", "BEAM_ALIAS", "BEAM_ID"} {
		t.Setenv(k, "")
	}
	// A laptop has no lease for alpha; the controller's live run left its control.json there.
	foreign, _ := json.Marshal(RunControl{RunID: "run-0123456789abcdef", State: runControlGo, Deadline: time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	original := c.Client.transport
	var removed []string
	c.Client.transport = func(ctx context.Context, args []string, d time.Duration) (Result, error) {
		switch {
		case len(args) >= 3 && args[1] == "rm":
			removed = append(removed, args[2])
			return Result{}, nil
		case len(args) > 5 && args[1] == "exec" && args[2] == "alpha" && args[5] == "/home/beams/swarm/run/control.json":
			return Result{Stdout: string(foreign)}, nil
		}
		return original(ctx, args, d)
	}
	if err := c.ResetOwned(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(removed, []string{"beta", "surplus"}) {
		t.Fatalf("removed %+v", removed)
	}
}
