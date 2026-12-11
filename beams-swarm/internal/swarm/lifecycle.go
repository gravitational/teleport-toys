package swarm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const fenceWait = time.Minute

func processLock(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func unlockProcess(f *os.File) {
	_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
	_ = f.Close()
}

// holdSupervisor retries briefly: supervisorHeld probes take the lock for
// an instant, so a dashboard or cleanup pass can collide with a new run.
func (rc *RunContext) holdSupervisor() (func(), error) {
	path := filepath.Join(rc.Dir, "supervisor.lock")
	var err error
	for range 20 {
		var f *os.File
		if f, err = processLock(path); err == nil {
			return func() { unlockProcess(f) }, nil
		}
		time.Sleep(25 * time.Millisecond)
	}
	return nil, err
}

// supervisorHeld is true only while a live process still owns supervisor.lock.
func supervisorHeld(dir string) bool {
	path := filepath.Join(dir, "supervisor.lock")
	if _, err := os.Stat(path); err != nil {
		return false
	}
	f, err := processLock(path)
	if err != nil {
		return true
	}
	unlockProcess(f)
	return false
}

// A crashed process loses its OS lock. Missing lock files are treated as
// unknown ownership for observer/quarantine, not as a live reservation.
func supervisorLost(dir string) bool {
	path := filepath.Join(dir, "supervisor.lock")
	if _, err := os.Stat(path); err != nil {
		return false
	}
	return !supervisorHeld(dir)
}

// beamDeleted is tsh reporting that the Beam no longer exists, for example
// after it expired. Nothing can still be running on it.
func beamDeleted(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, `"beam"`) && strings.Contains(msg, "does not exist")
}

func guestStopped() error {
	f, err := processLock(filepath.Join(guestRunDir, "work.lock"))
	if errors.Is(err, unix.EWOULDBLOCK) {
		return fmt.Errorf("researcher is still running")
	}
	if err != nil {
		return err
	}
	unlockProcess(f)
	return localWorkersStopped()
}

func localWorkersStopped() error {
	entries, err := os.ReadDir(filepath.Join(subagentRoot(), "slots"))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".lock") {
			continue
		}
		f, err := processLock(filepath.Join(subagentRoot(), "slots", entry.Name()))
		if err != nil {
			return fmt.Errorf("local worker is still running: %w", err)
		}
		unlockProcess(f)
	}
	return nil
}

func stopBudgetWorkers(runID string) error {
	data, _ := json.Marshal(RunControl{RunID: runID, State: runControlStop, Reason: "parent_finished"})
	if err := atomicObserverWrite(filepath.Join(guestRunDir, "local-workers-stop.json"), data); err != nil {
		return err
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if err := localWorkersStopped(); err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("budget local-worker termination unconfirmed")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (c *Supervisor) stopResearchers(ctx context.Context) error {
	if c == nil || c.Run == nil || c.Client == nil {
		return fmt.Errorf("termination confirmation needs a run and transport")
	}
	if ctrl, err := c.Run.LoadControl(); err != nil || !strings.EqualFold(ctrl.State, runControlStop) {
		if _, err := c.Run.SaveControl(runControlStop, "supervisor_exit"); err != nil {
			return err
		}
	}
	if err := c.pushRequiredRunControl(ctx); err != nil {
		return err
	}
	return c.eachAgent(ctx, func(ctx context.Context, m Member) error {
		for {
			res, err := c.execGuest(ctx, m, 5*time.Second, "stopped")
			if err == nil && res.Code == 0 {
				return nil
			}
			// A dropped session is not a stopped researcher: only a deleted Beam is.
			probe := guestRunErr("stopped "+m.Alias, res, err)
			if beamDeleted(probe) {
				return nil
			}
			select {
			case <-ctx.Done():
				forceCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				_, _ = c.execGuest(forceCtx, m, 10*time.Second, "beam-service", "prune-managed", "--label", "component=researcher")
				cancel()
				if confirm, confirmErr := c.execGuest(context.Background(), m, 5*time.Second, "stopped"); confirmErr == nil && confirm.Code == 0 {
					return nil
				}
				return fmt.Errorf("termination of %s unconfirmed: %w (last probe: %s)", m.Alias, ctx.Err(), oneLine(probe.Error()))
			case <-time.After(200 * time.Millisecond):
			}
		}
	})
}

// fenceBeams makes a researcher an earlier run left on a claimed Beam exit
// before this run resets the Beam. A researcher stops within a second of
// control.json naming another run.
func (c *Supervisor) fenceBeams(ctx context.Context) error {
	if c == nil || c.Run == nil || c.Client == nil {
		return nil
	}
	// Leases cover one store. A live run another store started must not be
	// fenced off its Beam, so refuse the Beam instead.
	// shortcut: install has already rewritten that Beam's roster; check before
	// install to protect it too.
	if err := c.eachAgent(ctx, func(ctx context.Context, m Member) error {
		res, err := c.Client.Run(ctx, []string{"beams", "exec", m.Alias, "--", "cat", "/home/beams/swarm/run/control.json"}, 10*time.Second)
		var ctrl RunControl
		if err != nil || res.Code != 0 || json.Unmarshal([]byte(res.Stdout), &ctrl) != nil || ctrl.RunID == c.Run.ID {
			return nil
		}
		dir, err := runDirFor(ctrl.RunID)
		if err != nil {
			return nil
		}
		if _, err := os.Stat(dir); err == nil {
			return nil // this store's leases already decided
		}
		if end, err := time.Parse(time.RFC3339, ctrl.Deadline); err != nil || ctrl.State != runControlGo || !end.After(time.Now()) {
			return nil
		}
		return fmt.Errorf("%s runs %s from another swarm store until %s; leave it out of this pool", m.Alias, ctrl.RunID, ctrl.Deadline)
	}); err != nil {
		return err
	}
	if err := c.pushRunControl(ctx); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, fenceWait)
	defer cancel()
	return c.eachAgent(ctx, func(ctx context.Context, m Member) error {
		for {
			res, err := c.execGuest(ctx, m, 10*time.Second, "stopped")
			if err == nil && res.Code == 0 {
				return nil
			}
			probe := guestRunErr("stopped "+m.Alias, res, err)
			if beamDeleted(probe) {
				_ = c.appendJournal("fence-probe", m.Alias, probe.Error())
				return nil
			}
			select {
			case <-ctx.Done():
				if errors.Is(ctx.Err(), context.Canceled) {
					return ctx.Err()
				}
				forceCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				_, _ = c.execGuest(forceCtx, m, 10*time.Second, "beam-service", "prune-managed", "--label", "component=researcher")
				cancel()
				if confirm, confirmErr := c.execGuest(context.Background(), m, 5*time.Second, "stopped"); confirmErr == nil && confirm.Code == 0 {
					_ = c.appendJournal("fence-force", m.Alias, "pruned stale beam-init researcher service")
					return nil
				}
				return fmt.Errorf("%s still runs a researcher from an earlier run: %w", m.Alias, probe)
			case <-time.After(time.Second):
			}
		}
	})
}

func (rc *RunContext) quarantine(reason string) error {
	return rc.withLock(func() error {
		rec, err := rc.loadRecordUnlocked()
		if err != nil {
			return err
		}
		rec.Quarantined = true
		rec.Valid = false
		rec.InvalidReason = reason
		return rc.writeRecordUnlocked(rec)
	})
}
