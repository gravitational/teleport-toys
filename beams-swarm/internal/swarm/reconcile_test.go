package swarm

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/core"
)

func ownedMember(alias string) Member {
	return Member{Beam: core.Beam{Alias: alias, UUID: "u-" + alias, Owner: "owner@example.test"}}
}

// lostRun is a run whose supervisor exited, as the brain.go cleanup defer
// leaves it when termination is unconfirmed.
func lostRun(t *testing.T, members ...Member) *RunContext {
	t.Helper()
	rc, err := BeginRun("lost")
	if err != nil {
		t.Fatal(err)
	}
	if err := rc.SaveRecord(RunRecord{RunID: rc.ID, Members: members}); err != nil {
		t.Fatal(err)
	}
	release, err := rc.holdSupervisor()
	if err != nil {
		t.Fatal(err)
	}
	var beams []core.Beam
	for _, m := range members {
		beams = append(beams, m.Beam)
	}
	if err := withLeases(func(b *leaseBook) error { return b.claim(rc.ID, beams) }); err != nil {
		t.Fatal(err)
	}
	if err := rc.Finish("review_required", "cancelled"); err != nil {
		t.Fatal(err)
	}
	if err := rc.quarantine("termination_unconfirmed"); err != nil {
		t.Fatal(err)
	}
	release()
	return rc
}

func recordBeamIO(c *Supervisor) func() string {
	var mu sync.Mutex
	var seen []string
	inner := c.Client.transport
	c.Client.transport = func(ctx context.Context, args []string, d time.Duration) (Result, error) {
		if len(args) > 2 && (args[1] == "exec" || args[1] == "scp") {
			mu.Lock()
			seen = append(seen, strings.Join(args, " "))
			mu.Unlock()
		}
		return inner(ctx, args, d)
	}
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		return strings.Join(seen, "\n")
	}
}

func mustRecord(t *testing.T, rc *RunContext) RunRecord {
	t.Helper()
	rec, err := rc.LoadRecord()
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func TestAutomaticCleanupFinishesRunWithoutTouchingOtherRuns(t *testing.T) {
	c := fakeSupervisor(t, func(context.Context, string) (Result, error) { t.Fatal("cleanup launched work"); return Result{}, nil })
	io := recordBeamIO(c)
	// alpha still exists, beta now belongs to a live run, deleted was purged.
	rc := lostRun(t, ownedMember("alpha"), ownedMember("beta"), ownedMember("deleted"))
	other, err := BeginRun("other")
	if err != nil {
		t.Fatal(err)
	}
	releaseOther, err := other.holdSupervisor()
	if err != nil {
		t.Fatal(err)
	}
	defer releaseOther()
	if err := withLeases(func(b *leaseBook) error {
		b.Beams["beta"] = BeamLease{RunID: other.ID, UUID: "u-beta"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if ids, _ := CleanupCandidates(true); len(ids) != 1 || ids[0] != rc.ID {
		t.Fatalf("candidates = %v", ids)
	}
	report, err := c.ReconcileRuns(context.Background(), true)
	if err != nil || len(report.Cleaned) != 1 || len(report.Failed) != 0 {
		t.Fatalf("report = %+v err=%v", report, err)
	}
	rec := mustRecord(t, rc)
	if rec.Quarantined || rec.Cleanup == nil || rec.Cleanup.Finished == "" || rec.Cleanup.LastError != "" {
		t.Fatalf("record = %+v cleanup=%+v", rec, rec.Cleanup)
	}
	if rec.Valid || rec.InvalidReason != "termination_unconfirmed" || rec.TerminationReason != "cancelled" {
		t.Fatalf("cleanup rewrote the result: %+v", rec)
	}
	book, _ := loadLeases()
	if len(book.Beams) != 1 || book.Beams["beta"].RunID != other.ID {
		t.Fatalf("leases = %+v", book.Beams)
	}
	got := io()
	if !strings.Contains(got, "exec alpha") || strings.Contains(got, " beta") || strings.Contains(got, "beta:") || strings.Contains(got, "deleted") {
		t.Fatalf("beam I/O:\n%s", got)
	}
	journal, _ := os.ReadFile(rc.journalPath())
	if !strings.Contains(string(journal), "Cleanup finished: researchers confirmed stopped on 1 Beam; 1 Beam already deleted; 1 Beam already in use by another run.") {
		t.Fatalf("journal = %s", journal)
	}
	if ids, _ := CleanupCandidates(false); len(ids) != 0 {
		t.Fatalf("cleaned run is still a candidate: %v", ids)
	}
	if got := runOutcome(outcomeInput{rec: rec, state: "finished"}); got.Key != "invalid" || !strings.Contains(got.Detail, "finished cleaning up") {
		t.Fatalf("outcome after cleanup = %+v", got)
	}
}

func TestAutomaticCleanupBacksOffAfterFailure(t *testing.T) {
	c := fakeSupervisor(t, func(context.Context, string) (Result, error) { return Result{}, nil })
	rc := lostRun(t, ownedMember("alpha"))
	inner := c.Client.transport
	c.Client.transport = func(ctx context.Context, args []string, d time.Duration) (Result, error) {
		if len(args) > 1 && args[1] == "ls" {
			return Result{}, errors.New("tsh beams ls: connection refused")
		}
		return inner(ctx, args, d)
	}
	if _, err := c.ReconcileRuns(context.Background(), true); err == nil {
		t.Fatal("listing failure was ignored")
	}
	rec := mustRecord(t, rc)
	if !rec.Quarantined || rec.Cleanup == nil || rec.Cleanup.Attempts != 1 || !strings.Contains(rec.Cleanup.LastError, "connection refused") {
		t.Fatalf("cleanup = %+v", rec.Cleanup)
	}
	next, err := time.Parse(time.RFC3339, rec.Cleanup.NextAttempt)
	if err != nil || next.Before(time.Now().Add(30*time.Second)) {
		t.Fatalf("next attempt = %q", rec.Cleanup.NextAttempt)
	}
	if ids, _ := CleanupCandidates(true); len(ids) != 0 {
		t.Fatalf("run retried before its backoff: %v", ids)
	}
	if ids, _ := CleanupCandidates(false); len(ids) != 1 {
		t.Fatalf("swarm cleanup cannot retry now: %v", ids)
	}
	got := runOutcome(outcomeInput{rec: rec, state: "quarantined"})
	if got.Key != "cleaning_up" || len(got.Actions) != 0 || !strings.Contains(got.Detail, "connection refused") {
		t.Fatalf("outcome = %+v", got)
	}
}

func TestAutomaticCleanupSkipsRunsAnotherProcessOwns(t *testing.T) {
	c := fakeSupervisor(t, func(context.Context, string) (Result, error) { return Result{}, nil })
	rc := lostRun(t, ownedMember("alpha"))
	if !needsCleanup(mustRecord(t, rc), rc.Dir, true) {
		t.Fatal("lost quarantined run does not need cleanup")
	}
	release, err := rc.holdSupervisor()
	if err != nil {
		t.Fatal(err)
	}
	if needsCleanup(mustRecord(t, rc), rc.Dir, true) {
		t.Fatal("run with a live supervisor needs cleanup")
	}
	if err := c.reclaimRun(context.Background(), rc, nil); !errors.Is(err, errNoCleanupLock) {
		t.Fatalf("reclaim of an owned run = %v", err)
	}
	release()
	if rec := mustRecord(t, rc); !rec.Quarantined || rec.Cleanup != nil {
		t.Fatalf("record = %+v", rec)
	}
}

func TestCleanupCandidatesIgnoresFinishedRuns(t *testing.T) {
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	rc, err := BeginRun("done")
	if err != nil {
		t.Fatal(err)
	}
	if err := rc.Finish("pass", "completed"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rc.Dir, "supervisor.lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if ids, err := CleanupCandidates(false); err != nil || len(ids) != 0 {
		t.Fatalf("candidates = %v err=%v", ids, err)
	}
}

func TestCleanupBackoffDoublesToThirtyMinutes(t *testing.T) {
	for attempts, want := range map[int]time.Duration{1: time.Minute, 2: 2 * time.Minute, 3: 4 * time.Minute, 6: 30 * time.Minute, 40: 30 * time.Minute} {
		if got := cleanupBackoff(attempts); got != want {
			t.Errorf("backoff(%d) = %s, want %s", attempts, got, want)
		}
	}
}

func TestDeletedBeamCountsAsStopped(t *testing.T) {
	c := fakeSupervisor(t, func(context.Context, string) (Result, error) { return Result{}, nil })
	rc, err := BeginRun("deleted")
	if err != nil {
		t.Fatal(err)
	}
	rc.Members = []Member{ownedMember("alpha")}
	c.Run = rc
	inner := c.Client.transport
	c.Client.transport = func(ctx context.Context, args []string, d time.Duration) (Result, error) {
		if len(args) > 1 && args[1] == "exec" && args[len(args)-1] == "stopped" {
			return Result{Code: 1, Stderr: `ERROR: "beam" "alpha" does not exist`}, nil
		}
		return inner(ctx, args, d)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.stopResearchers(ctx); err != nil {
		t.Fatalf("deleted Beam left termination unconfirmed: %v", err)
	}
}

func TestReconcileReleasesLeasesLeftByFinishedRun(t *testing.T) {
	c := fakeSupervisor(t, func(context.Context, string) (Result, error) { return Result{}, nil })
	rc, err := BeginRun("done")
	if err != nil {
		t.Fatal(err)
	}
	if err := withLeases(func(b *leaseBook) error {
		return b.claim(rc.ID, []core.Beam{ownedMember("alpha").Beam})
	}); err != nil {
		t.Fatal(err)
	}
	if err := rc.Finish("pass", "completed"); err != nil {
		t.Fatal(err)
	}
	if ids, _ := CleanupCandidates(true); len(ids) != 1 || ids[0] != rc.ID {
		t.Fatalf("finished run with leftover leases is not a candidate: %v", ids)
	}
	report, err := c.ReconcileRuns(context.Background(), true)
	if err != nil || len(report.Cleaned) != 1 || len(report.Failed) != 0 {
		t.Fatalf("report = %+v err=%v", report, err)
	}
	book, _ := loadLeases()
	if len(book.Beams) != 0 {
		t.Fatalf("leases = %+v", book.Beams)
	}
	rec := mustRecord(t, rc)
	if rec.Verdict != "pass" || rec.TerminationReason != "completed" || rec.Cleanup == nil || rec.Cleanup.Finished == "" {
		t.Fatalf("record = %+v cleanup=%+v", rec, rec.Cleanup)
	}
}

func TestAutomaticCleanupKeepsLeasesUntilResearchersStop(t *testing.T) {
	old := cleanupStopWait
	cleanupStopWait = 80 * time.Millisecond
	t.Cleanup(func() { cleanupStopWait = old })
	c := fakeSupervisor(t, func(context.Context, string) (Result, error) { return Result{}, nil })
	rc := lostRun(t, ownedMember("alpha"))
	inner := c.Client.transport
	c.Client.transport = func(ctx context.Context, args []string, d time.Duration) (Result, error) {
		if len(args) > 1 && args[1] == "exec" && args[len(args)-1] == "stopped" {
			return Result{Code: 1, Stderr: "researcher is still running"}, nil
		}
		return inner(ctx, args, d)
	}
	report, err := c.ReconcileRuns(context.Background(), true)
	if err != nil || len(report.Failed) != 1 {
		t.Fatalf("report = %+v err=%v", report, err)
	}
	rec := mustRecord(t, rc)
	if !rec.Quarantined || rec.Cleanup == nil || rec.Cleanup.LastError == "" {
		t.Fatalf("record = %+v cleanup=%+v", rec, rec.Cleanup)
	}
	book, _ := loadLeases()
	if len(book.Beams) != 1 || book.Beams["alpha"].RunID != rc.ID {
		t.Fatalf("leases released while researchers were still running: %+v", book.Beams)
	}
}

func TestFenceWaitsForLeftoverResearcher(t *testing.T) {
	c := fakeSupervisor(t, func(context.Context, string) (Result, error) { return Result{}, nil })
	rc, err := BeginRun("fence")
	if err != nil {
		t.Fatal(err)
	}
	rc.Members = []Member{ownedMember("alpha")}
	c.Run = rc
	probes := 0
	inner := c.Client.transport
	c.Client.transport = func(ctx context.Context, args []string, d time.Duration) (Result, error) {
		if len(args) > 1 && args[1] == "exec" && args[len(args)-1] == "stopped" {
			probes++
			if probes < 3 {
				return Result{Code: 1, Stderr: "researcher is still running"}, nil
			}
			return Result{}, nil
		}
		return inner(ctx, args, d)
	}
	if err := c.fenceBeams(context.Background()); err != nil {
		t.Fatal(err)
	}
	if probes != 3 {
		t.Fatalf("probes = %d", probes)
	}
}

func TestAutomaticCleanupRemovesTheRunsFixtureFiles(t *testing.T) {
	c := fakeSupervisor(t, func(context.Context, string) (Result, error) { t.Fatal("cleanup launched work"); return Result{}, nil })
	io := recordBeamIO(c)
	rc := lostRun(t, ownedMember("alpha"), ownedMember("beta"))
	ch, err := LoadExperiment(filepath.Join("..", "..", "experiments", "smoke-single.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	ch.Teardown = append(ch.Teardown, Step{Type: "file", Path: "/home/beams/lab/teardown-only"})
	blob, _, err := ch.canonical()
	if err != nil {
		t.Fatal(err)
	}
	if err := rc.PatchRecord(func(r *RunRecord) error { r.Experiment = blob; return nil }); err != nil {
		t.Fatal(err)
	}
	report, err := c.ReconcileRuns(context.Background(), true)
	if err != nil || len(report.Cleaned) != 1 {
		t.Fatalf("report = %+v err=%v", report, err)
	}
	got := io()
	for _, want := range []string{"exec alpha -- rm -f /home/beams/lab/smoke-token", "exec beta -- rm -f /home/beams/lab/smoke-token", "exec alpha -- rm -f /home/beams/lab/teardown-only"} {
		if !strings.Contains(got, want) {
			t.Errorf("cleanup left a fixture behind, missing %q in:\n%s", want, got)
		}
	}
}

func TestInstallRefusesABeamAnotherStoreIsRunning(t *testing.T) {
	c := fakeSupervisor(t, func(context.Context, string) (Result, error) { return Result{}, nil })
	rc, err := BeginRun("fence")
	if err != nil {
		t.Fatal(err)
	}
	rc.Members = []Member{ownedMember("alpha")}
	c.Run = rc
	known, err := BeginRun("known")
	if err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	for _, tc := range []struct {
		control string
		refused bool
	}{
		{`{"run_id":"run-foreign","state":"go","deadline":"` + future + `"}`, true},
		{`{"run_id":"run-foreign","state":"stop","deadline":"` + future + `"}`, false},
		{`{"run_id":"run-foreign","state":"go","deadline":"2000-01-01T00:00:00Z"}`, false},
		{`{"run_id":"` + known.ID + `","state":"go","deadline":"` + future + `"}`, false},
	} {
		wrote := false
		inner := c.Client.transport
		c.Client.transport = func(ctx context.Context, args []string, d time.Duration) (Result, error) {
			if len(args) > 5 && args[1] == "exec" && args[4] == "cat" && strings.HasSuffix(args[5], "/run/control.json") {
				return Result{Stdout: tc.control}, nil
			}
			if len(args) > 3 && args[1] == "scp" && strings.HasSuffix(args[3], "/roster.json") {
				wrote = true
			}
			return inner(ctx, args, d)
		}
		_, err := c.pushGuestMember(context.Background(), ownedMember("alpha"), "roster.json")
		c.Client.transport = inner
		if tc.refused != (err != nil) || tc.refused == wrote {
			t.Errorf("control %s: err=%v wrote roster=%v", tc.control, err, wrote)
		}
	}
}
