package swarm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/core"
	"github.com/gravitational/teleport-toys/beams-swarm/internal/ui"
)

// A run whose supervisor exited before it confirmed that every researcher
// stopped, or before it removed the experiment's network rules, is finished
// here. swarm run does this before it claims Beams, the dashboard does it in
// the background, and swarm cleanup does it on demand.

// CleanupState is the automatic cleanup history of a run whose supervisor
// exited before cleanup finished.
type CleanupState struct {
	Attempts    int    `json:"attempts,omitempty"`
	LastAttempt string `json:"last_attempt,omitempty"`
	LastError   string `json:"last_error,omitempty"`
	NextAttempt string `json:"next_attempt,omitempty"`
	Finished    string `json:"finished,omitempty"`
}

const (
	cleanupFirstRetry = time.Minute
	cleanupMaxRetry   = 30 * time.Minute
)

// cleanupStopWait is how long reclaim waits for leftover researchers to
// confirm they stopped. Tests shorten it.
var cleanupStopWait = 45 * time.Second

var errNoCleanupLock = errors.New("another swarm process owns this run")

// cleanupBackoff doubles from one minute to thirty after each failed attempt.
func cleanupBackoff(attempts int) time.Duration {
	d := cleanupFirstRetry
	for i := 1; i < attempts && d < cleanupMaxRetry; i++ {
		d *= 2
	}
	return min(d, cleanupMaxRetry)
}

// needsCleanup is a run no live supervisor will finish: quarantined after a
// failed shutdown, still open after its supervisor exited, or finished but
// still holding Beams because the process died between Finish and release.
func needsCleanup(rec RunRecord, dir string, leased bool) bool {
	if supervisorHeld(dir) {
		return false
	}
	if rec.Cleanup != nil && strings.TrimSpace(rec.Cleanup.Finished) != "" {
		return leased
	}
	if rec.Quarantined || strings.TrimSpace(rec.TerminatedAt) == "" {
		return true
	}
	return leased
}

func cleanupDue(rec RunRecord, now time.Time) bool {
	if rec.Cleanup == nil || strings.TrimSpace(rec.Cleanup.NextAttempt) == "" {
		return true
	}
	next, err := time.Parse(time.RFC3339, rec.Cleanup.NextAttempt)
	return err != nil || !next.After(now)
}

// CleanupCandidates lists runs that need cleanup. With due set, runs still
// waiting out their retry backoff are left out.
func CleanupCandidates(due bool) ([]string, error) {
	root, err := runsRoot()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	leased := peekLeasedRunIDs()
	var out []string
	for _, e := range entries {
		if !e.IsDir() || !safeRunID(e.Name()) {
			continue
		}
		rc, err := OpenRun(e.Name())
		if err != nil {
			continue
		}
		rec, err := rc.LoadRecord()
		if err != nil || !needsCleanup(rec, rc.Dir, leased[rc.ID]) {
			continue
		}
		if due && !cleanupDue(rec, now) {
			continue
		}
		out = append(out, rc.ID)
	}
	sort.Strings(out)
	return out, nil
}

// cleanupBeforeClaim finishes earlier runs' cleanup so their Beams return to
// the pool. A failure does not block this run: Beams those runs still hold
// stay reserved, and this run uses free Beams. fenceBeams still makes any
// leftover researcher exit before this run uses a Beam it does claim.
func (c *Supervisor) cleanupBeforeClaim(ctx context.Context) {
	ids, err := CleanupCandidates(true)
	if err != nil || len(ids) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	report, err := c.ReconcileRuns(ctx, true)
	report.print(err)
}

func (r CleanupReport) print(err error) {
	if n := len(r.Cleaned); n > 0 {
		ui.Active.Info("Finished cleanup of %s: %s.", runsWord(n), strings.Join(r.Cleaned, ", "))
	}
	if err != nil {
		ui.Active.Info("Cleanup of earlier runs will be retried: %s", Scrub(oneLine(err.Error())))
		return
	}
	ids := make([]string, 0, len(r.Failed))
	for id := range r.Failed {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		ui.Active.Info("Cleanup of %s will be retried: %s", id, Scrub(oneLine(r.Failed[id].Error())))
	}
}

func runsWord(n int) string {
	if n == 1 {
		return "1 earlier run"
	}
	return fmt.Sprintf("%d earlier runs", n)
}

// CleanupRuns is swarm cleanup --runs: finish cleanup of earlier runs without
// touching other Beams. With due set, runs waiting out their retry backoff
// are skipped; the dashboard runs it that way in the background.
func (c *Supervisor) CleanupRuns(ctx context.Context, due bool) error {
	ids, err := CleanupCandidates(due)
	if err != nil || len(ids) == 0 {
		return err
	}
	if err := c.preflight(ctx); err != nil {
		for _, id := range ids {
			if rc, oerr := OpenRun(id); oerr == nil {
				noteCleanupFailure(rc, err)
			}
		}
		return err
	}
	report, err := c.ReconcileRuns(ctx, due)
	report.print(err)
	if err != nil {
		return err
	}
	if n := len(report.Failed); n > 0 {
		return fmt.Errorf("cleanup of %s failed; swarm retries automatically", runsWord(n))
	}
	return nil
}

// CleanupReport is what one ReconcileRuns pass did.
type CleanupReport struct {
	Cleaned []string
	Failed  map[string]error
}

// ReconcileRuns cleans up every run that needs it. With due set, runs still
// waiting out their retry backoff are skipped. The caller checks the
// Teleport session first.
func (c *Supervisor) ReconcileRuns(ctx context.Context, due bool) (CleanupReport, error) {
	report := CleanupReport{Failed: map[string]error{}}
	ids, err := CleanupCandidates(due)
	if err != nil || len(ids) == 0 {
		return report, err
	}
	live, err := c.listOwned(ctx)
	if err != nil {
		for _, id := range ids {
			if rc, oerr := OpenRun(id); oerr == nil {
				noteCleanupFailure(rc, err)
			}
		}
		return report, err
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return report, ctx.Err()
		}
		rc, err := OpenRun(id)
		if err != nil {
			report.Failed[id] = err
			continue
		}
		switch err := c.reclaimRun(ctx, rc, live); {
		case errors.Is(err, errNoCleanupLock):
		case err != nil:
			report.Failed[id] = err
		default:
			report.Cleaned = append(report.Cleaned, id)
		}
	}
	return report, nil
}

// reclaimRun stops a run's leftover researchers and removes its network
// rules, then records the run as ended and releases its Beams. It owns the
// run's supervisor lock while it works, so no other process can supervise or
// clean up the same run, and its leases keep other runs off its Beams.
//
// Beams no longer listed in live were deleted, so nothing runs on them.
// Beams another live run has claimed since are skipped: that run already
// made any leftover researcher exit before it used the Beam.
func (c *Supervisor) reclaimRun(ctx context.Context, rc *RunContext, live []core.Beam) error {
	if c == nil || c.Client == nil {
		return fmt.Errorf("cleanup needs a Teleport client")
	}
	lock, err := processLock(filepath.Join(rc.Dir, "supervisor.lock"))
	if err != nil {
		return errNoCleanupLock
	}
	defer unlockProcess(lock)
	rec, err := rc.LoadRecord()
	if err != nil {
		return err
	}
	members, gone, taken, err := claimForCleanup(rc.ID, rec.Members, live)
	if err != nil {
		noteCleanupFailure(rc, err)
		return err
	}
	_ = rc.AppendJournal("stage", "", stageCleaningUp)
	if err := c.cleanupMembers(ctx, rc, rec, members); err != nil {
		noteCleanupFailure(rc, err)
		return err
	}
	if err := rc.Finish("none", "supervisor_lost"); err != nil {
		return err
	}
	return c.recordCleanupFinished(rc, len(members), gone, taken)
}

func (c *Supervisor) recordCleanupFinished(rc *RunContext, stopped, gone, taken int) error {
	now := time.Now().UTC().Format(time.RFC3339)
	if err := rc.withLock(func() error {
		rec, err := rc.loadRecordUnlocked()
		if err != nil {
			return err
		}
		rec.Quarantined = false
		st := CleanupState{}
		if rec.Cleanup != nil {
			st = *rec.Cleanup
		}
		st.Attempts++
		st.LastAttempt, st.Finished = now, now
		st.LastError, st.NextAttempt = "", ""
		rec.Cleanup = &st
		return rc.writeRecordUnlocked(rec)
	}); err != nil {
		return err
	}
	_ = rc.AppendJournal("cleanup", "", cleanupSummary(stopped, gone, taken))
	return releaseLeases(rc.ID)
}

func (c *Supervisor) cleanupMembers(ctx context.Context, rc *RunContext, rec RunRecord, members []Member) error {
	if len(members) == 0 {
		return nil
	}
	if _, err := rc.SaveControl(runControlStop, "cleanup"); err != nil {
		return err
	}
	sub := &Supervisor{Client: c.Client, State: c.State, Run: &RunContext{ID: rc.ID, Dir: rc.Dir, Members: members, Lab: rc.Lab}}
	stopCtx, cancel := context.WithTimeout(ctx, cleanupStopWait)
	defer cancel()
	if err := sub.stopResearchers(stopCtx); err != nil {
		return err
	}
	// The run's teardown may have failed or never run: remove its file fixtures
	// again. Which Beam "any" chose is not recorded, so every held Beam is tried.
	// shortcut: exec teardown steps are skipped; the record lacks the trust and
	// source directory they need. Record both to rerun them here.
	var ch Experiment
	if len(rec.Experiment) > 0 {
		if err := json.Unmarshal(rec.Experiment, &ch); err != nil {
			return fmt.Errorf("read the run's experiment: %w", err)
		}
	}
	for _, s := range append(ch.Setup, ch.Teardown...) {
		if !strings.EqualFold(strings.TrimSpace(s.Type), "file") || safeLabPath(s.Path) != nil {
			continue
		}
		if err := sub.eachAgent(ctx, func(ctx context.Context, m Member) error {
			return sub.beamExec(ctx, m.Alias, "rm", "-f", s.Path)
		}); err != nil {
			return fmt.Errorf("remove fixture %s: %w", s.Path, err)
		}
	}
	if rec.Scope.enforcement() != "egress" {
		return nil
	}
	aliases := make([]string, 0, len(members))
	for _, m := range members {
		aliases = append(aliases, m.Alias)
	}
	if err := sub.deleteEgress(ctx, aliases); err != nil {
		return fmt.Errorf("remove network rules: %w", err)
	}
	return nil
}

// claimForCleanup leases the run's Beams that still exist and that no other
// live run holds, so no run claims them while cleanup is pushing this run's
// stop to them.
func claimForCleanup(runID string, roster []Member, live []core.Beam) (members []Member, gone, taken int, err error) {
	byUUID := make(map[string]core.Beam, len(live))
	byAlias := make(map[string]core.Beam, len(live))
	for _, b := range live {
		if b.UUID != "" {
			byUUID[b.UUID] = b
		}
		byAlias[b.Alias] = b
	}
	err = withLeases(func(book *leaseBook) error {
		var claim []core.Beam
		for _, m := range roster {
			b, ok := byUUID[m.UUID]
			if !ok && m.UUID == "" {
				b, ok = byAlias[m.Alias]
			}
			if !ok {
				gone++
				continue
			}
			if book.busy(b.Alias, runID) || book.busy(b.UUID, runID) {
				taken++
				continue
			}
			members = append(members, m)
			claim = append(claim, b)
		}
		return book.claim(runID, claim)
	})
	return members, gone, taken, err
}

func cleanupSummary(stopped, gone, taken int) string {
	parts := []string{"researchers confirmed stopped on " + beamsWord(stopped)}
	if gone > 0 {
		parts = append(parts, beamsWord(gone)+" already deleted")
	}
	if taken > 0 {
		parts = append(parts, beamsWord(taken)+" already in use by another run")
	}
	return "Cleanup finished: " + strings.Join(parts, "; ") + "."
}

func beamsWord(n int) string {
	if n == 1 {
		return "1 Beam"
	}
	return fmt.Sprintf("%d Beams", n)
}

func noteCleanupFailure(rc *RunContext, cause error) {
	now := time.Now().UTC()
	msg := Scrub(oneLine(cause.Error()))
	if len(msg) > 400 {
		msg = msg[:400] + "..."
	}
	_ = rc.withLock(func() error {
		rec, err := rc.loadRecordUnlocked()
		if err != nil {
			return err
		}
		st := CleanupState{}
		if rec.Cleanup != nil {
			st = *rec.Cleanup
		}
		st.Attempts++
		st.LastAttempt = now.Format(time.RFC3339)
		st.LastError = msg
		st.NextAttempt = now.Add(cleanupBackoff(st.Attempts)).Format(time.RFC3339)
		st.Finished = ""
		rec.Cleanup = &st
		return rc.writeRecordUnlocked(rec)
	})
	_ = rc.AppendJournal("cleanup-error", "", msg)
}
