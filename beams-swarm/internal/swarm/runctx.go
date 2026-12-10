package swarm

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// RunContext is one experiment execution. Its files live entirely under
// .swarm/runs/<id>/ and are not shared with any other run.
type RunContext struct {
	ID      string
	Dir     string
	Members []Member
	Lab     LabBeam
}

func runsRoot() (string, error) {
	root, err := SwarmDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(root, "runs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	return dir, nil
}

func safeRunID(id string) bool {
	id = strings.TrimSpace(id)
	if !strings.HasPrefix(id, "run-") || len(id) < 5 {
		return false
	}
	return safeName(id)
}

func runDirFor(id string) (string, error) {
	if !safeRunID(id) {
		return "", fmt.Errorf("bad run id")
	}
	root, err := runsRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, id), nil
}

// OpenRun opens an existing run directory.
func OpenRun(id string) (*RunContext, error) {
	dir, err := runDirFor(id)
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("bad run id")
	}
	rc := &RunContext{ID: id, Dir: dir}
	if rec, err := rc.LoadRecord(); err == nil {
		rc.Members = rec.Members
		rc.Lab = rec.LabBeam
	}
	return rc, nil
}

// BeginRun creates a new run directory with control state go.
func BeginRun(reason string) (*RunContext, error) {
	root, err := runsRoot()
	if err != nil {
		return nil, err
	}
	id := "run-" + newID()
	rc := &RunContext{ID: id, Dir: filepath.Join(root, id)}
	if err := os.MkdirAll(rc.Dir, 0o755); err != nil {
		return nil, err
	}
	if _, err := rc.writeControl(RunControl{
		RunID:  id,
		State:  runControlGo,
		Reason: strings.TrimSpace(reason),
	}); err != nil {
		return nil, err
	}
	_ = os.Remove(rc.healthPath())
	return rc, nil
}

func (rc *RunContext) controlPath() string { return filepath.Join(rc.Dir, "control.json") }
func (rc *RunContext) journalPath() string { return filepath.Join(rc.Dir, "journal.ndjson") }
func (rc *RunContext) boardPath() string   { return filepath.Join(rc.Dir, "board.ndjson") }
func (rc *RunContext) recordPath() string  { return filepath.Join(rc.Dir, "run.json") }
func (rc *RunContext) healthPath() string  { return filepath.Join(rc.Dir, "provider-health.json") }
func (rc *RunContext) canaryDir() string   { return filepath.Join(rc.Dir, "canary") }

func (rc *RunContext) researcherDir(alias string) string {
	return filepath.Join(rc.Dir, "researchers", sanitizeHandle(alias))
}

func (rc *RunContext) mailPath(alias string) string {
	return filepath.Join(rc.Dir, "mail", sanitizeHandle(alias), "inbox.ndjson")
}

func (rc *RunContext) withLock(fn func() error) error {
	if rc == nil {
		return fmt.Errorf("no run")
	}
	if err := os.MkdirAll(rc.Dir, 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(rc.Dir, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX); err != nil {
		return err
	}
	defer unix.Flock(int(f.Fd()), unix.LOCK_UN)
	return fn()
}

func (rc *RunContext) LoadControl() (RunControl, error) {
	if rc == nil {
		return RunControl{}, fmt.Errorf("no run")
	}
	var out RunControl
	err := rc.withLock(func() error {
		c, err := rc.readControl()
		out = c
		return err
	})
	return out, err
}

func (rc *RunContext) readControl() (RunControl, error) {
	data, err := os.ReadFile(rc.controlPath())
	if err != nil {
		if os.IsNotExist(err) {
			return RunControl{RunID: rc.ID, State: runControlGo}, nil
		}
		return RunControl{}, err
	}
	var c RunControl
	if err := json.Unmarshal(data, &c); err != nil {
		return RunControl{}, err
	}
	if strings.TrimSpace(c.State) == "" {
		c.State = runControlGo
	}
	if strings.TrimSpace(c.RunID) == "" {
		c.RunID = rc.ID
	}
	return c, nil
}

func (rc *RunContext) SaveControl(state, reason string) (RunControl, error) {
	state = strings.ToLower(strings.TrimSpace(state))
	switch state {
	case runControlGo, runControlHold, runControlStop:
	case "":
		state = runControlGo
	default:
		return RunControl{}, fmt.Errorf("unknown run control %s", state)
	}
	if rc == nil {
		return RunControl{}, fmt.Errorf("no run")
	}
	var out RunControl
	err := rc.withLock(func() error {
		c, err := rc.readControl()
		if err != nil {
			return err
		}
		// A deadline must not replace an operator stop that arrived concurrently.
		if state == runControlStop && strings.TrimSpace(reason) == "deadline" && c.State == runControlStop && c.Reason == "operator_stop" {
			out = c
			return nil
		}
		c.State = state
		c.Reason = strings.TrimSpace(reason)
		written, err := rc.writeControl(c)
		out = written
		return err
	})
	return out, err
}

func (rc *RunContext) SetDeadline(t time.Time) (RunControl, error) {
	var out RunControl
	err := rc.withLock(func() error {
		c, err := rc.readControl()
		if err != nil {
			return err
		}
		if t.IsZero() {
			c.Deadline = ""
		} else {
			c.Deadline = t.UTC().Format(time.RFC3339)
		}
		written, err := rc.writeControl(c)
		out = written
		return err
	})
	return out, err
}

func (rc *RunContext) MarkSolved(reason string) (RunControl, error) {
	var out RunControl
	err := rc.withLock(func() error {
		c, err := rc.readControl()
		if err != nil {
			return err
		}
		c.Solved = true
		if strings.TrimSpace(reason) != "" {
			c.Reason = strings.TrimSpace(reason)
		}
		written, err := rc.writeControl(c)
		out = written
		return err
	})
	return out, err
}

func (rc *RunContext) writeControl(c RunControl) (RunControl, error) {
	c.RunID = rc.ID
	c.State = strings.ToLower(strings.TrimSpace(c.State))
	if c.State == "" {
		c.State = runControlGo
	}
	c.Updated = time.Now().UTC().Format(time.RFC3339)
	c.Reason = strings.TrimSpace(c.Reason)
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return RunControl{}, err
	}
	path := rc.controlPath()
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return RunControl{}, err
	}
	if err := os.Rename(tmp, path); err != nil {
		return RunControl{}, err
	}
	return c, nil
}

func (rc *RunContext) AppendJournal(kind, beam, text string) error {
	if rc == nil {
		return fmt.Errorf("no run")
	}
	return rc.withLock(func() error {
		ev := JournalEvent{
			UTC:   time.Now().UTC().Format(time.RFC3339),
			Kind:  strings.TrimSpace(kind),
			Beam:  strings.TrimSpace(beam),
			Text:  strings.TrimSpace(text),
			RunID: rc.ID,
		}
		data, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		f, err := os.OpenFile(rc.journalPath(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		if _, err = f.Write(append(data, '\n')); err != nil {
			return err
		}
		return f.Sync()
	})
}

func (rc *RunContext) LoadRecord() (RunRecord, error) {
	if rc == nil {
		return RunRecord{}, fmt.Errorf("no run")
	}
	data, err := os.ReadFile(rc.recordPath())
	if err != nil {
		return RunRecord{}, err
	}
	var rec RunRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return RunRecord{}, err
	}
	if strings.TrimSpace(rec.RunID) == "" {
		rec.RunID = rc.ID
	}
	return rec, nil
}

func (rc *RunContext) SaveRecord(rec RunRecord) error {
	if rc == nil {
		return fmt.Errorf("no run")
	}
	if strings.TrimSpace(rec.RunID) == "" {
		rec.RunID = rc.ID
	}
	if len(rec.Members) == 0 && len(rc.Members) > 0 {
		rec.Members = rc.Members
	}
	if rec.LabBeam.UUID == "" && rec.LabBeam.Alias == "" && (rc.Lab.UUID != "" || rc.Lab.Alias != "") {
		rec.LabBeam = rc.Lab
	}
	return rc.withLock(func() error {
		return rc.writeRecordUnlocked(rec)
	})
}

// PatchRecord updates the stored run without dropping fields the caller
// did not set. The observer needs a run.json as soon as Orchestrate starts,
// before Beams exist.
func (rc *RunContext) PatchRecord(fn func(*RunRecord) error) error {
	if rc == nil {
		return fmt.Errorf("no run")
	}
	if fn == nil {
		return fmt.Errorf("no record patch")
	}
	return rc.withLock(func() error {
		rec, err := rc.loadRecordUnlocked()
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		if strings.TrimSpace(rec.RunID) == "" {
			rec.RunID = rc.ID
		}
		if strings.TrimSpace(rec.Started) == "" {
			rec.Started = time.Now().UTC().Format(time.RFC3339)
		}
		if err := fn(&rec); err != nil {
			return err
		}
		return rc.writeRecordUnlocked(rec)
	})
}

func (rc *RunContext) NoteFirstPass(agent string) error {
	return rc.withLock(func() error {
		rec, err := rc.loadRecordUnlocked()
		if err != nil {
			return err
		}
		if strings.TrimSpace(rec.FirstPassAt) != "" {
			return nil
		}
		rec.FirstPassAt = time.Now().UTC().Format(time.RFC3339)
		rec.FirstPassAgent = strings.TrimSpace(agent)
		return rc.writeRecordUnlocked(rec)
	})
}

func (rc *RunContext) NoteResearchers(recs []ResearcherRecord, confirmations int, confirmers []string, messages int) error {
	return rc.withLock(func() error {
		rec, err := rc.loadRecordUnlocked()
		if err != nil {
			return err
		}
		rec.Researchers = recs
		rec.Confirmations = confirmations
		rec.Confirmers = confirmers
		rec.MessageCount = messages
		var total Usage
		fails := 0
		for _, r := range recs {
			total = total.add(r.Usage)
			fails += len(r.Failovers)
		}
		rec.Usage = total
		rec.FailoverCount = fails
		return rc.writeRecordUnlocked(rec)
	})
}

func (rc *RunContext) NoteConfirmations(count int, confirmers []string) error {
	return rc.withLock(func() error {
		rec, err := rc.loadRecordUnlocked()
		if err != nil {
			return err
		}
		rec.Confirmations = count
		rec.Confirmers = append([]string(nil), confirmers...)
		return rc.writeRecordUnlocked(rec)
	})
}

func (rc *RunContext) Finish(verdict, reason string) error {
	return rc.withLock(func() error {
		rec, err := rc.loadRecordUnlocked()
		if err != nil {
			if !os.IsNotExist(err) {
				return err
			}
			rec = RunRecord{RunID: rc.ID, Started: time.Now().UTC().Format(time.RFC3339)}
		}
		if strings.TrimSpace(rec.TerminatedAt) != "" {
			return nil
		}
		verdict = strings.TrimSpace(verdict)
		if verdict == "" {
			verdict = "none"
		}
		rec.Verdict = verdict
		rec.TerminationReason = strings.TrimSpace(reason)
		rec.TerminatedAt = time.Now().UTC().Format(time.RFC3339)
		rec.Valid = !rec.Quarantined && (rec.TerminationReason == "completed" || rec.TerminationReason == "deadline" || rec.TerminationReason == "budget_exhausted" || rec.TerminationReason == "budget_almost_reached")
		if rec.Valid {
			rec.InvalidReason = ""
		} else if strings.TrimSpace(rec.InvalidReason) == "" {
			rec.InvalidReason = rec.TerminationReason
		}
		return rc.writeRecordUnlocked(rec)
	})
}

func (rc *RunContext) loadRecordUnlocked() (RunRecord, error) {
	data, err := os.ReadFile(rc.recordPath())
	if err != nil {
		return RunRecord{}, err
	}
	var rec RunRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return RunRecord{}, err
	}
	if strings.TrimSpace(rec.RunID) == "" {
		rec.RunID = rc.ID
	}
	return rec, nil
}

func (rc *RunContext) writeRecordUnlocked(rec RunRecord) error {
	if strings.TrimSpace(rec.RunID) == "" {
		rec.RunID = rc.ID
	}
	if len(rec.Members) == 0 && len(rc.Members) > 0 {
		rec.Members = rc.Members
	}
	if rec.LabBeam.UUID == "" && rec.LabBeam.Alias == "" {
		rec.LabBeam = rc.Lab
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	tmp := rc.recordPath() + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, rc.recordPath()); err != nil {
		return err
	}
	// The execution roster is set during provisioning and remains immutable
	// while workers run. Persisting observer metadata must not mutate it.
	return nil
}
