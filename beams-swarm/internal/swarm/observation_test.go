package swarm

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func observerGuestFixture(t *testing.T) {
	t.Helper()
	oldRun, oldWork, oldBoard := guestRunDir, guestWorkDir, guestBoardDir
	root := t.TempDir()
	guestRunDir, guestWorkDir, guestBoardDir = filepath.Join(root, "run"), filepath.Join(root, "work"), filepath.Join(root, "board")
	t.Cleanup(func() { guestRunDir, guestWorkDir, guestBoardDir = oldRun, oldWork, oldBoard })
	for _, dir := range []string{guestRunDir, guestWorkDir, guestBoardDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func writeFixtureJSON(t *testing.T, path string, value any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, path, string(data)+"\n")
}

func TestObservationCursorOnlyConsumesCompleteCurrentRunLines(t *testing.T) {
	observerGuestFixture(t)
	const run = "run-local"
	first := RunnerEvent{ID: "one", RunID: run, Type: "started", Attempt: "a", Sequence: 1, Time: time.Now().UTC()}
	second := first
	second.ID, second.Sequence, second.Type = "two", 2, "heartbeat"
	one, _ := json.Marshal(first)
	two, _ := json.Marshal(second)
	path := filepath.Join(guestWorkDir, "events.ndjson")
	mustWrite(t, path, string(one)+"\n"+string(two[:len(two)/2]))
	snapshot, err := guestObserverSnapshot(run, 0)
	if err != nil || len(snapshot.Events) != 1 || snapshot.Offset != int64(len(one)+1) {
		t.Fatalf("partial cursor: %+v %v", snapshot, err)
	}
	mustWrite(t, path, string(one)+"\n"+string(two)+"\n")
	next, err := guestObserverSnapshot(run, snapshot.Offset)
	if err != nil || len(next.Events) != 1 || next.Events[0].ID != "two" {
		t.Fatalf("lost completed line: %+v %v", next, err)
	}
	reset, err := guestObserverSnapshot(run, next.Offset+100)
	if err != nil || !reset.Reset || len(reset.Events) != 2 {
		t.Fatalf("truncated stream not flagged: %+v %v", reset, err)
	}
	second.RunID = "run-foreign"
	writeFixtureJSON(t, path, second)
	if _, err := guestObserverSnapshot(run, 0); err == nil {
		t.Fatal("accepted stale-run event")
	}
	if err := guestObserve([]string{"--run-id", run, "--offset", "0"}); err == nil {
		t.Fatal("accepted wrong control identity")
	}
}

func TestObservationPullReplaysWithoutInflationAndRetainsLastSnapshot(t *testing.T) {
	rc := regressionRun(t)
	root := rc.researcherDir("alpha")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(root, "events.ndjson")
	body := strings.Repeat("complete worker evidence\n", 30) + "rt-0123456789abcdef"
	snapshot := ObserverSnapshot{RunID: rc.ID, Offset: 200, Report: "root report", Events: []RunnerEvent{
		{ID: "one", RunID: rc.ID, Attempt: "a", Sequence: 1, Type: "started", Time: time.Now().UTC(), Provider: "claude", Version: "2.0.fixture"},
	}, Workers: []WorkerObservation{{Record: subagentRecord{ID: "sub-one", RunID: rc.ID, State: "finished", Result: body}}}}
	failed := false
	c := &Supervisor{Run: rc, Experiment: &Experiment{Research: Research{Subagents: SubagentPolicy{Enabled: true}}}, Client: &Client{transport: func(_ context.Context, _ []string, _ time.Duration) (Result, error) {
		if failed {
			return Result{Code: 1}, fmt.Errorf("fixture disconnected")
		}
		data, _ := json.Marshal(snapshot)
		return Result{Stdout: string(data)}, nil
	}}}
	c.pullObserverSnapshot(context.Background(), "alpha", dest)
	// Replay the remote batch as if cursor persistence had been interrupted.
	if err := atomicObserverWrite(dest+".offset", []byte("0\n")); err != nil {
		t.Fatal(err)
	}
	c.pullObserverSnapshot(context.Background(), "alpha", dest)
	if events := readNDJSON[RunnerEvent](dest); len(events) != 1 {
		t.Fatalf("replay duplicated events: %+v", events)
	}
	before := readObserverReceipt(filepath.Join(root, "observer.json"), rc.ID)
	if parseUTC(before.Observed).IsZero() || len(before.Workers) != 1 {
		t.Fatalf("missing receipt: %+v", before)
	}
	result, err := os.ReadFile(filepath.Join(root, "subagents", "sub-one", "result.md"))
	if err != nil || !strings.Contains(string(result), "complete worker evidence") || len(result) < 500 || strings.Contains(string(result), "rt-") {
		t.Fatalf("worker evidence lost/leaked: %v", err)
	}
	failed = true
	c.pullObserverSnapshot(context.Background(), "alpha", dest)
	after := readObserverReceipt(filepath.Join(root, "observer.json"), rc.ID)
	if after.Observed != before.Observed || len(after.Workers) != 1 || after.Error == "" || readOffset(dest+".offset") != 200 {
		t.Fatalf("disconnect discarded last observation: %+v", after)
	}
	if connectionFromReceipt(after, true, time.Now()).State != "unreachable" {
		t.Fatal("disconnect was reported as active progress")
	}
	rec, err := rc.LoadRecord()
	if err != nil || rec.Fingerprint["cli.alpha.claude"] != "2.0.fixture" {
		t.Fatalf("CLI fingerprint missing: %+v %v", rec, err)
	}
}

func TestObservationPersistenceFailureDoesNotAdvanceCursor(t *testing.T) {
	rc := regressionRun(t)
	root := rc.researcherDir("alpha")
	if err := os.MkdirAll(filepath.Join(root, "report.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	snapshot := ObserverSnapshot{RunID: rc.ID, Offset: 100, Report: "cannot replace a directory"}
	data, _ := json.Marshal(snapshot)
	c := &Supervisor{Run: rc, Client: &Client{transport: func(context.Context, []string, time.Duration) (Result, error) {
		return Result{Stdout: string(data)}, nil
	}}}
	dest := filepath.Join(root, "events.ndjson")
	c.pullObserverSnapshot(context.Background(), "alpha", dest)
	receipt := readObserverReceipt(filepath.Join(root, "observer.json"), rc.ID)
	if readOffset(dest+".offset") != 0 || receipt.Observed != "" || receipt.Error == "" {
		t.Fatalf("acknowledged unpersisted evidence: %+v", receipt)
	}
}

func TestObservationStoreStopsGrowingAtItsLimit(t *testing.T) {
	rc := regressionRun(t)
	dest := filepath.Join(rc.researcherDir("alpha"), "events.ndjson")
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dest, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(dest, observerEventsLimit); err != nil {
		t.Fatal(err)
	}
	c := &Supervisor{Run: rc}
	snapshot := ObserverSnapshot{RunID: rc.ID, Offset: 300, Events: []RunnerEvent{{ID: "one", RunID: rc.ID, Type: "tool", Time: time.Now().UTC()}}}
	if err := c.persistObserverSnapshot("alpha", dest, snapshot); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(dest)
	if err != nil {
		t.Fatal(err)
	}
	receipt := readObserverReceipt(filepath.Join(filepath.Dir(dest), "observer.json"), rc.ID)
	if info.Size() != observerEventsLimit || readOffset(dest+".offset") != 300 || !receipt.Reset {
		t.Fatalf("full store: size %d offset %d receipt %+v", info.Size(), readOffset(dest+".offset"), receipt)
	}
}

func TestConnectionFreshnessUsesReceiptTimeIndependentlyOfPhase(t *testing.T) {
	now := time.Now().UTC()
	receipt := observerReceipt{Observed: now.Add(-16 * time.Second).Format(time.RFC3339Nano)}
	if connectionFromReceipt(receipt, true, now).State != "stale" || connectionFromReceipt(receipt, false, now).State != "observed" {
		t.Fatal("completed observations confused with active connectivity")
	}
	view, _ := collectTelemetry([]RunnerEvent{
		{Attempt: "a", Sequence: 1, Type: "started", Time: now.Add(-time.Minute)},
		{Attempt: "a", Sequence: 2, Type: "heartbeat", Time: now},
	}, now)
	if view.Phase != "working" || view.Heartbeat == "" || parseUTC(view.LastActivity).Equal(now) {
		t.Fatalf("heartbeat invented model progress: %+v", view)
	}
}
