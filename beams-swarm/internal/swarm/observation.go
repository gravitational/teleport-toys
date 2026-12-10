package swarm

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const observerBatchLimit = 4 << 20
const observerSnapshotLimit = 16 << 20

type WorkerObservation struct {
	Record    subagentRecord `json:"record"`
	Execution ExecutionView  `json:"execution"`
	Usage     Usage          `json:"usage"`
}

type ObserverSnapshot struct {
	Budget          *BudgetSnapshot     `json:"budget,omitempty"`
	Report          string              `json:"report,omitempty"`
	ReportHash      string              `json:"report_sha256,omitempty"`
	ReportTruncated bool                `json:"report_truncated,omitempty"`
	RunID           string              `json:"run_id"`
	Offset          int64               `json:"offset"`
	Reset           bool                `json:"reset,omitempty"`
	Events          []RunnerEvent       `json:"events,omitempty"`
	Workers         []WorkerObservation `json:"workers,omitempty"`
}

type ConnectionView struct {
	State    string `json:"state"`
	Observed string `json:"observed,omitempty"`
	Error    string `json:"error,omitempty"`
}

type observerReceipt struct {
	Budget          *BudgetSnapshot     `json:"budget,omitempty"`
	ReportHash      string              `json:"report_sha256,omitempty"`
	ReportTruncated bool                `json:"report_truncated,omitempty"`
	RunID           string              `json:"run_id"`
	Observed        string              `json:"observed,omitempty"`
	Error           string              `json:"error,omitempty"`
	Reset           bool                `json:"reset,omitempty"`
	Workers         []WorkerObservation `json:"workers,omitempty"`
}

// observe only reads the current run. It never grades, prompts or controls a
// researcher. Complete lines and run identity prevent partial/stale observations.
func guestObserve(args []string) error {
	var runID string
	var offset int64
	for i := 0; i < len(args); i++ {
		if i+1 >= len(args) {
			return fmt.Errorf("observe requires --run-id and --offset")
		}
		switch args[i] {
		case "--run-id":
			i++
			runID = args[i]
		case "--offset":
			i++
			n, err := strconv.ParseInt(args[i], 10, 64)
			if err != nil || n < 0 {
				return fmt.Errorf("bad observation offset")
			}
			offset = n
		default:
			return fmt.Errorf("unknown observe argument")
		}
	}
	if !safeRunID(runID) || loadControlFile(filepath.Join(guestRunDir, "control.json")).RunID != runID {
		return fmt.Errorf("observation run identity mismatch")
	}
	snapshot, err := guestObserverSnapshot(runID, offset)
	if err != nil {
		return err
	}
	data, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	if len(data) > observerSnapshotLimit {
		return fmt.Errorf("observation snapshot exceeds size limit")
	}
	_, err = os.Stdout.Write(append(data, '\n'))
	return err
}

func guestObserverSnapshot(runID string, offset int64) (ObserverSnapshot, error) {
	s := ObserverSnapshot{RunID: runID, Offset: offset}
	if budget, err := readBudgetSnapshot(filepath.Join(guestRunDir, "budget.json"), runID); err == nil {
		s.Budget = budget
	}
	path := filepath.Join(guestWorkDir, "events.ndjson")
	f, err := os.Open(path)
	if err == nil {
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return s, err
		}
		if offset > info.Size() {
			offset, s.Offset, s.Reset = 0, 0, true
		}
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return s, err
		}
		data, err := io.ReadAll(io.LimitReader(f, observerBatchLimit))
		if err != nil {
			return s, err
		}
		if end := bytes.LastIndexByte(data, '\n'); end >= 0 {
			data = data[:end+1]
			for _, line := range bytes.Split(data, []byte{'\n'}) {
				if len(bytes.TrimSpace(line)) == 0 {
					continue
				}
				var ev RunnerEvent
				if json.Unmarshal(line, &ev) != nil {
					return s, fmt.Errorf("invalid runner observation")
				}
				if ev.RunID != "" && ev.RunID != runID {
					return s, fmt.Errorf("stale runner observation")
				}
				s.Events = append(s.Events, ev)
			}
			s.Offset = offset + int64(len(data))
		} else if len(data) == observerBatchLimit {
			return s, fmt.Errorf("runner observation exceeds batch limit")
		}
	} else if !os.IsNotExist(err) {
		return s, err
	}
	for _, record := range listSubagentRecords(runID) {
		if !safeName(record.ID) || !strings.HasPrefix(record.ID, "sub-") {
			continue
		}
		events := readNDJSON[RunnerEvent](filepath.Join(subagentRoot(), record.ID, "events.ndjson"))
		execution, usage := collectTelemetry(events, time.Now().UTC())
		if record.Finished != "" {
			usage = record.Usage
		}
		s.Workers = append(s.Workers, WorkerObservation{Record: record, Execution: execution, Usage: usage})
	}
	if f, err := os.Open(filepath.Join(guestWorkDir, "report.md")); err == nil {
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, observerBatchLimit+1))
		if err == nil {
			s.ReportTruncated = len(data) > observerBatchLimit
			if s.ReportTruncated {
				data = data[:observerBatchLimit]
			}
			s.Report = string(data)
			if !s.ReportTruncated {
				s.ReportHash = fmt.Sprintf("%x", sha256.Sum256(data))
			}
		}
	}
	return s, nil
}

func saveObserverReceipt(path string, receipt observerReceipt) error {
	data, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	return atomicObserverWrite(path, append(data, '\n'))
}

func atomicObserverWrite(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".observer-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err := f.Chmod(0o600); err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func readObserverReceipt(path, runID string) observerReceipt {
	var r observerReceipt
	data, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(data, &r) != nil || r.RunID != runID {
		return observerReceipt{RunID: runID}
	}
	return r
}

func (c *Supervisor) pullObserverSnapshot(ctx context.Context, alias, dest string) {
	receiptPath := filepath.Join(filepath.Dir(dest), "observer.json")
	receipt := readObserverReceipt(receiptPath, c.Run.ID)
	offset := readOffset(dest + ".offset")
	res, err := c.Client.Run(ctx, []string{"beams", "exec", alias, "--", remoteGuestBin, "observe",
		"--run-id", c.Run.ID, "--offset", strconv.FormatInt(offset, 10)}, 20*time.Second)
	fail := func(message string) {
		receipt.Error = Scrub(clip(message, 240))
		_ = saveObserverReceipt(receiptPath, receipt)
	}
	if err != nil || res.Code != 0 {
		fail(tshCmdErr("observe "+alias, res, err).Error())
		return
	}
	var snapshot ObserverSnapshot
	if len(res.Stdout) > observerSnapshotLimit+1 || json.Unmarshal([]byte(res.Stdout), &snapshot) != nil || snapshot.RunID != c.Run.ID || snapshot.Offset < 0 {
		fail("invalid or stale observation snapshot")
		return
	}
	if !snapshot.Reset && snapshot.Offset < offset {
		fail("observation offset moved backwards")
		return
	}
	// If a previous pull wrote bytes but crashed before advancing the cursor,
	// stable event ids make replay safe. Canonical events remain append-only.
	seen := map[string]bool{}
	for _, ev := range readNDJSON[RunnerEvent](dest) {
		if ev.ID != "" {
			seen[ev.ID] = true
		}
	}
	f, err := os.OpenFile(dest, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		fail(err.Error())
		return
	}
	enc := json.NewEncoder(f)
	for _, ev := range snapshot.Events {
		if ev.RunID != "" && ev.RunID != c.Run.ID {
			_ = f.Close()
			fail("stale runner event rejected")
			return
		}
		if ev.ID != "" && seen[ev.ID] {
			continue
		}
		if err := enc.Encode(ev); err != nil {
			_ = f.Close()
			fail(err.Error())
			return
		}
		seen[ev.ID] = ev.ID != ""
		if ev.Version != "" {
			_ = c.Run.noteFingerprint(map[string]string{"cli." + alias + "." + ev.Provider: ev.Version})
		}
		if ev.ModelSource == "reported" {
			_ = c.Run.noteFingerprint(map[string]string{"model." + alias + "." + ev.Provider: ev.Model})
		}
	}
	syncErr := f.Sync()
	closeErr := f.Close()
	if syncErr != nil || closeErr != nil {
		fail("could not persist runner observations")
		return
	}
	if snapshot.Report != "" {
		if err := atomicObserverWrite(filepath.Join(filepath.Dir(dest), "report.md"), []byte(snapshot.Report)); err != nil {
			fail(err.Error())
			return
		}
	}
	for _, worker := range snapshot.Workers {
		r := worker.Record
		if r.RunID == c.Run.ID && safeName(r.ID) && strings.HasPrefix(r.ID, "sub-") && r.Result != "" {
			if err := atomicObserverWrite(filepath.Join(filepath.Dir(dest), "subagents", r.ID, "result.md"), []byte(Scrub(r.Result)+"\n")); err != nil {
				fail(err.Error())
				return
			}
		}
	}
	if err := atomicObserverWrite(dest+".offset", []byte(strconv.FormatInt(snapshot.Offset, 10)+"\n")); err != nil {
		fail(err.Error())
		return
	}
	receipt.Observed, receipt.Error = time.Now().UTC().Format(time.RFC3339Nano), ""
	receipt.Reset = receipt.Reset || snapshot.Reset
	receipt.Workers = snapshot.Workers
	if snapshot.Budget != nil && snapshot.Budget.RunID == c.Run.ID {
		receipt.Budget = snapshot.Budget
	}
	receipt.ReportHash, receipt.ReportTruncated = snapshot.ReportHash, snapshot.ReportTruncated
	_ = saveObserverReceipt(receiptPath, receipt)
}

func connectionFromReceipt(r observerReceipt, active bool, now time.Time) ConnectionView {
	v := ConnectionView{State: "unknown", Observed: r.Observed, Error: Scrub(r.Error)}
	if observed := parseUTC(r.Observed); !observed.IsZero() {
		v.State = "observed"
		if active && now.Sub(observed) > 15*time.Second {
			v.State = "stale"
		}
	}
	if active && r.Error != "" {
		v.State = "unreachable"
	}
	return v
}

func observerResultSequence(events []RunnerEvent) string {
	for i := len(events) - 1; i >= 0; i-- {
		ev := events[i]
		if ev.Type == "finished" || ev.Type == "ended" || ev.Type == "subagent_finished" || ev.Type == "subagent_failed" {
			if ev.ID != "" {
				return ev.ID
			}
			return strings.TrimSpace(ev.Attempt) + ":" + stamp(ev.Time)
		}
	}
	return ""
}
