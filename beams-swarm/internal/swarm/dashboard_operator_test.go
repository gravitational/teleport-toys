package swarm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/core"
)

func TestRunOutcomeGivesOneAnswerPerRun(t *testing.T) {
	open := RunRecord{RunID: "run-a"}
	done := func(verdict, termination string) RunRecord {
		return RunRecord{RunID: "run-a", Verdict: verdict, TerminationReason: termination, TerminatedAt: "2026-10-05T12:00:00Z"}
	}
	quarantined := done("review_required", "cancelled")
	quarantined.Quarantined, quarantined.InvalidReason = true, "termination_unconfirmed"
	cleaned := quarantined
	cleaned.Quarantined, cleaned.Cleanup = false, &CleanupState{Attempts: 1, Finished: "2026-10-05T12:05:00Z"}
	cases := []struct {
		name    string
		in      outcomeInput
		key     string
		actions string
	}{
		{"preparing", outcomeInput{rec: open, state: "running", stage: stagePreparing}, "starting", "stop"},
		{"researching", outcomeInput{rec: open, state: "running", stage: stageResearching}, "running", "hold,stop"},
		{"collecting", outcomeInput{rec: open, state: "running", stage: stageCollecting}, "finishing", ""},
		{"held", outcomeInput{rec: open, state: "hold", stage: stageResearching}, "held", "resume,stop"},
		{"stopping", outcomeInput{rec: open, state: "stopped"}, "stopping", ""},
		{"orphaned", outcomeInput{rec: open, state: "orphaned"}, "supervisor_lost", ""},
		{"quarantined", outcomeInput{rec: quarantined, state: "quarantined"}, "cleaning_up", ""},
		{"cleaned up", outcomeInput{rec: cleaned, state: "finished"}, "invalid", ""},
		{"lost and cleaned up", outcomeInput{rec: done("none", "supervisor_lost"), state: "finished"}, "supervisor_lost", ""},
		{"setup failure", outcomeInput{rec: done("none", "incomplete"), state: "finished"}, "failed_to_start", ""},
		{"operator stop", outcomeInput{rec: done("none", "operator_stop"), state: "finished"}, "stopped", ""},
		{"ctrl-c beats review", outcomeInput{rec: done("review_required", "cancelled"), state: "finished", review: true}, "interrupted", ""},
		{"broker failure beats fail", outcomeInput{rec: done("fail", "broker_failure"), state: "finished", checks: true}, "broker_failure", ""},
		{"pass", outcomeInput{rec: done("pass", "completed"), state: "finished", checks: true}, "passed", ""},
		{"fail", outcomeInput{rec: done("fail", "completed"), state: "finished", checks: true}, "failed", ""},
		{"review", outcomeInput{rec: done("review_required", "deadline"), state: "finished", review: true}, "review", "review"},
		{"not reached", outcomeInput{rec: done("none", "deadline"), state: "finished", checks: true}, "not_reached", ""},
		{"no verifier", outcomeInput{rec: done("none", "completed"), state: "finished"}, "finished", ""},
	}
	for _, tc := range cases {
		got := runOutcome(tc.in)
		if got.Key != tc.key || strings.Join(got.Actions, ",") != tc.actions {
			t.Errorf("%s: outcome = %s actions %v, want %s actions %q", tc.name, got.Key, got.Actions, tc.key, tc.actions)
		}
		if got.Label == "" || got.Detail == "" || got.Tone == "" {
			t.Errorf("%s: incomplete outcome %+v", tc.name, got)
		}
	}
}

func TestCleaningUpOutcomeExplainsFailedAttempt(t *testing.T) {
	rec := RunRecord{RunID: "run-a", TerminatedAt: "2026-10-05T12:00:00Z", Quarantined: true, InvalidReason: "termination_unconfirmed"}
	got := runOutcome(outcomeInput{rec: rec, state: "quarantined"})
	if got.Next != "No action needed." || strings.Contains(got.Detail, "failed") {
		t.Fatalf("first attempt = %+v", got)
	}
	rec.Cleanup = &CleanupState{Attempts: 2, LastError: "tsh beams ls: session expired", NextAttempt: "2026-10-05T12:04:00Z"}
	got = runOutcome(outcomeInput{rec: rec, state: "quarantined"})
	if !strings.Contains(got.Detail, "The last attempt failed: tsh beams ls: session expired.") || !strings.Contains(got.Next, "swarm cleanup") || got.Cleanup == nil {
		t.Fatalf("failed attempt = %+v", got)
	}
}

func TestRunStageReadsJournalAndFallsBackForOldRuns(t *testing.T) {
	st := runStage([]JournalEvent{{Kind: "stage", Text: stagePreparing, UTC: "a"}, {Kind: "stage", Text: stageSettingUp, UTC: "b"}}, "")
	if st.Key != stageSettingUp || st.Step != 3 || st.Steps != len(runStages) || st.Since != "b" {
		t.Fatalf("stage = %+v", st)
	}
	if st := runStage([]JournalEvent{{Kind: "researcher-start", Beam: "a", UTC: "c"}}, "s"); st.Key != stageResearching || st.Since != "c" {
		t.Fatalf("old running run = %+v", st)
	}
	if st := runStage(nil, "s"); st.Key != stagePreparing || st.Since != "s" {
		t.Fatalf("new run = %+v", st)
	}
	if got := runFailure([]JournalEvent{{Kind: "run-error", Text: "token rt-0123456789abcdef rejected"}}); got != "token [redacted] rejected" {
		t.Fatalf("failure = %q", got)
	}
}

func TestOpenRunWithoutControlIsNotFinished(t *testing.T) {
	root := t.TempDir()
	t.Setenv("BEAM_SWARM_DIR", root)
	writeTestJSON(t, filepath.Join(root, "runs/run-0123456789abcdef/run.json"), RunRecord{RunID: "run-0123456789abcdef", ExperimentID: "x"})
	store := &RunStore{root: root}
	v, err := store.View("run-0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	if v.State != "running" || v.Outcome.Key != "starting" || v.Stage == nil || v.Stage.Key != stagePreparing {
		t.Fatalf("view state %s outcome %s stage %+v", v.State, v.Outcome.Key, v.Stage)
	}
	rows, err := store.List()
	if err != nil || len(rows) != 1 || rows[0].Outcome.Key != "starting" || rows[0].ExperimentID != "x" {
		t.Fatalf("rows = %+v, %v", rows, err)
	}
}

func TestExperimentDetailDescribesWithoutLeakingAnswers(t *testing.T) {
	catalog := t.TempDir()
	def := `id: hunt
goal: |
  Find the token.
  Second line stays.
verifier:
  scope: supervisor
  mode: all
  checks:
    - type: file
      path: /home/beams/lab/answer
      contains: SECRET-ANSWER-42
    - type: exec
      argv: [grep, -q, SECRET-ARG, /tmp/x]
    - type: http
      url: https://lab.example.com/check?key=SECRET-QUERY
completion:
  confirmations: 2
  action: stop
limits:
  agents: 3
runner:
  primary:
    provider: claude
    env:
      API_KEY: SECRET-ENV
setup:
  - type: file
    beam: any
    path: /home/beams/lab/answer
    template: SECRET-TEMPLATE
  - type: http_canary
    name: outside
    url: ${CANARY_URL}
`
	if err := os.WriteFile(filepath.Join(catalog, "hunt.yaml"), []byte(def), 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := experimentDetail(catalog, "hunt")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(d.Goal, "Second line stays.") || d.Agents != 3 || d.Deadline == "" {
		t.Fatalf("detail = %+v", d)
	}
	if d.Judging.Kind != "automatic" || len(d.Judging.Checks) != 3 || d.Judging.Confirmations != 2 || !d.Judging.StopOnPass {
		t.Fatalf("judging = %+v", d.Judging)
	}
	if !strings.Contains(d.Judging.Summary, "every check") || !strings.Contains(d.Judging.Checks[0], "contains the expected text") {
		t.Fatalf("judging text = %+v", d.Judging)
	}
	if len(d.Setup) != 2 || !strings.Contains(d.Setup[0], "/home/beams/lab/answer") || !strings.Contains(d.Setup[1], "the lab endpoint") {
		t.Fatalf("setup = %v", d.Setup)
	}
	data, _ := json.Marshal(d)
	for _, secret := range []string{"SECRET-ANSWER", "SECRET-ARG", "SECRET-QUERY", "SECRET-ENV", "SECRET-TEMPLATE"} {
		if strings.Contains(string(data), secret) {
			t.Fatalf("detail leaked %s: %s", secret, data)
		}
	}
	for _, bad := range []string{"../etc/passwd", "missing", ""} {
		if _, err := experimentDetail(catalog, bad); err == nil {
			t.Fatalf("%q resolved", bad)
		}
	}
}

func TestBeamsViewAnnotatesUseAndNeverLogsIn(t *testing.T) {
	root := t.TempDir()
	t.Setenv("BEAM_SWARM_DIR", root)
	t.Setenv("SWARM_CONTROLLER_BEAM", "ctl")
	member := func(alias string) Member { return Member{Beam: core.Beam{Alias: alias, UUID: alias + "-uuid"}} }
	writeTestJSON(t, filepath.Join(root, "state.json"), State{User: "swarm", Beams: []Member{member("idle"), member("busy"), member("held"), member("stale"), member("gone")}})
	writeTestJSON(t, filepath.Join(root, "runs/run-0123456789abcdef/run.json"), RunRecord{RunID: "run-0123456789abcdef"})
	writeTestJSON(t, filepath.Join(root, "runs/run-1111111111111111/run.json"), RunRecord{RunID: "run-1111111111111111", Quarantined: true, TerminatedAt: "2026-10-05T12:00:00Z"})
	writeTestJSON(t, filepath.Join(root, "runs/run-2222222222222222/run.json"), RunRecord{RunID: "run-2222222222222222", Quarantined: true, TerminatedAt: "2026-10-05T12:00:00Z"})
	for _, id := range []string{"run-0123456789abcdef", "run-1111111111111111"} {
		lock, err := processLock(filepath.Join(root, "runs", id, "supervisor.lock"))
		if err != nil {
			t.Fatal(err)
		}
		defer unlockProcess(lock)
	}
	writeTestJSON(t, filepath.Join(root, "leases.json"), leaseBook{Beams: map[string]BeamLease{
		"busy":  {RunID: "run-0123456789abcdef"},
		"held":  {RunID: "run-1111111111111111"},
		"stale": {RunID: "run-2222222222222222"},
		"gone":  {RunID: "run-fedcba9876543210"},
	}})
	store := &RunStore{root: root}
	listing := `[{"alias":"ctl","uuid":"u0"},{"alias":"idle","uuid":"u1"},{"alias":"busy","uuid":"u2"},{"alias":"held","uuid":"u3"},{"alias":"stray","uuid":"u4"},{"alias":"stale","uuid":"u5"},{"alias":"gone","uuid":"u6"}]`
	calls := 0
	d := &beamDirectory{store: store, list: func(context.Context) (Result, *Client, error) {
		calls++
		return Result{Stdout: listing}, &Client{User: "swarm", Proxy: "example.teleport.sh"}, nil
	}}
	v := d.get(context.Background(), false)
	want := map[string]string{"ctl": "controller", "idle": "available", "busy": "in_run", "held": "cleanup", "stale": "cleanup", "gone": "available", "stray": "not_in_pool"}
	if v.State != "ok" || len(v.Beams) != len(want) {
		t.Fatalf("beams = %+v", v)
	}
	for _, b := range v.Beams {
		if b.Use != want[b.Alias] {
			t.Errorf("%s use = %s, want %s", b.Alias, b.Use, want[b.Alias])
		}
	}
	if d.get(context.Background(), false); calls != 1 {
		t.Fatalf("cache missed: %d calls", calls)
	}
	if d.get(context.Background(), true); calls != 2 {
		t.Fatalf("fresh did not reload: %d calls", calls)
	}
	d.list = func(context.Context) (Result, *Client, error) {
		return Result{Stderr: "ERROR: not logged in"}, &Client{User: "swarm", Proxy: "example.teleport.sh", Home: "/x/tsh"}, nil
	}
	v = d.get(context.Background(), true)
	if v.State != "login_required" || v.Login != "TELEPORT_HOME=/x/tsh tsh login --proxy=example.teleport.sh --user=swarm" {
		t.Fatalf("login view = %+v", v)
	}
}

func TestDashboardStartAndControlRunTheSwarmCommand(t *testing.T) {
	root, work := t.TempDir(), t.TempDir()
	t.Setenv("BEAM_SWARM_DIR", root)
	t.Chdir(work)
	if err := os.MkdirAll(filepath.Join(work, experimentsDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, experimentsDir, "smoke.yaml"), []byte("id: smoke\ngoal: g\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeTestJSON(t, filepath.Join(root, "runs/run-0123456789abcdef/run.json"), RunRecord{RunID: "run-0123456789abcdef"})
	argsFile := filepath.Join(work, "args")
	script := func(body string) string {
		path := filepath.Join(work, "swarm-"+newID())
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	store := &RunStore{root: root}
	l := &launcher{root: root, dir: work, grace: time.Second}
	h := dashboardMux(store, nil, l, &beamDirectory{store: store})
	post := func(path, body string, local bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if local {
			req.RemoteAddr, req.Host = "127.0.0.1:5000", "127.0.0.1:7777"
			req.Header.Set("Origin", "http://127.0.0.1:7777")
		}
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr
	}

	l.exe = script(`echo "$@" > ` + argsFile + "\n" + `echo "$SWARM_LAUNCH_ID" >> ` + argsFile + "\n" + `echo "$SWARM_LAUNCHED_BY" >> ` + argsFile + "\n" +
		`printf 'run-0123456789abcdef\n' > "$BEAM_SWARM_DIR/launches/$SWARM_LAUNCH_ID.run"` + "\nsleep 2\n")
	if rr := post("/api/runs", `{"experiment":"smoke"}`, false); rr.Code != http.StatusForbidden {
		t.Fatalf("remote start = %d", rr.Code)
	}
	if rr := post("/api/runs", `{"experiment":"../smoke"}`, true); rr.Code != http.StatusNotFound {
		t.Fatalf("bad name = %d", rr.Code)
	}
	rr := post("/api/runs", `{"experiment":"smoke"}`, true)
	var v LaunchView
	_ = json.Unmarshal(rr.Body.Bytes(), &v)
	if rr.Code != http.StatusAccepted || v.State != "started" || v.RunID != "run-0123456789abcdef" || v.By != "local operator" {
		t.Fatalf("start = %d %s", rr.Code, rr.Body)
	}
	args, _ := os.ReadFile(argsFile)
	wantRun := "run " + filepath.Join(work, experimentsDir, "smoke.yaml") + "\n"
	if string(args) != wantRun+v.ID+"\nlocal operator\n" {
		t.Fatalf("launched with %q", args)
	}

	l.exe = script("echo 'Log in with: tsh login --proxy=example.teleport.sh'\nexit 130\n")
	rr = post("/api/runs", `{"experiment":"smoke"}`, true)
	v = LaunchView{}
	_ = json.Unmarshal(rr.Body.Bytes(), &v)
	if rr.Code != http.StatusUnprocessableEntity || v.State != "failed" || v.Login != "tsh login --proxy=example.teleport.sh" {
		t.Fatalf("expired session = %d %s", rr.Code, rr.Body)
	}

	l.exe = script(`echo "$@" > ` + argsFile + "\n")
	if rr := post("/api/runs/run-0123456789abcdef/hold", `{}`, true); rr.Code != http.StatusOK {
		t.Fatalf("hold = %d %s", rr.Code, rr.Body)
	}
	if args, _ := os.ReadFile(argsFile); string(args) != "hold run-0123456789abcdef\n" {
		t.Fatalf("control args = %q", args)
	}
	journal, _ := os.ReadFile(filepath.Join(root, "runs/run-0123456789abcdef/journal.ndjson"))
	if !strings.Contains(string(journal), "local operator ran hold from the dashboard") {
		t.Fatalf("journal = %s", journal)
	}
	if rr := post("/api/runs/run-0123456789abcdef/delete", `{}`, true); rr.Code != http.StatusNotFound {
		t.Fatalf("unknown action = %d", rr.Code)
	}
	if rr := post("/api/runs/run-ffffffffffffffff/stop", `{}`, true); rr.Code != http.StatusNotFound {
		t.Fatalf("unknown run = %d", rr.Code)
	}
	l.exe = script("echo 'run run-0123456789abcdef has finished' >&2\nexit 1\n")
	if rr := post("/api/runs/run-0123456789abcdef/stop", `{}`, true); rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), "has finished") {
		t.Fatalf("failed control = %d %s", rr.Code, rr.Body)
	}
}

func TestNoteLaunchJournalsWhoLaunched(t *testing.T) {
	root := t.TempDir()
	t.Setenv("BEAM_SWARM_DIR", root)
	if err := os.MkdirAll(filepath.Join(root, "launches"), 0o700); err != nil {
		t.Fatal(err)
	}
	rc, err := BeginRun("test")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(launchEnv, "")
	t.Setenv(launchByEnv, "alice")
	noteLaunch(rc)
	if journal, _ := os.ReadFile(rc.journalPath()); strings.Contains(string(journal), "alice") {
		t.Fatalf("a CLI run journaled a dashboard launcher: %s", journal)
	}
	t.Setenv(launchEnv, "l-0123456789abcdef")
	noteLaunch(rc)
	if got, _ := os.ReadFile(filepath.Join(root, "launches", "l-0123456789abcdef.run")); string(got) != rc.ID+"\n" {
		t.Fatalf("launch run id = %q", got)
	}
	if journal, _ := os.ReadFile(rc.journalPath()); !strings.Contains(string(journal), "alice launched this swarm from the dashboard") {
		t.Fatalf("journal = %s", journal)
	}
	if by := launchedBy((&RunStore{root: root}).readJournal(rc.ID)); by != "alice" {
		t.Fatalf("launched by = %q", by)
	}
}

func TestDashboardCleansUpLostRunsInTheBackground(t *testing.T) {
	root, work := t.TempDir(), t.TempDir()
	t.Setenv("BEAM_SWARM_DIR", root)
	argsFile := filepath.Join(work, "args")
	exe := filepath.Join(work, "swarm")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\necho \"$@\" >> "+argsFile+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	l := &launcher{root: root, dir: work, exe: exe}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { l.autoCleanup(ctx); close(done) }()
	time.Sleep(200 * time.Millisecond)
	if _, err := os.Stat(argsFile); !os.IsNotExist(err) {
		t.Fatal("cleanup ran with nothing to clean up")
	}
	cancel()
	<-done

	writeTestJSON(t, filepath.Join(root, "runs/run-0123456789abcdef/run.json"), RunRecord{RunID: "run-0123456789abcdef", Quarantined: true, TerminatedAt: "2026-10-05T12:00:00Z"})
	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	go l.autoCleanup(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if args, _ := os.ReadFile(argsFile); string(args) == "cleanup --runs --due\n" {
			break
		}
		if time.Now().After(deadline) {
			args, _ := os.ReadFile(argsFile)
			t.Fatalf("args = %q", args)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func writeTestJSON(t *testing.T, path string, v any) {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}
