package swarm

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// observerMu makes the subagent cap and the records it counts one step, so
// concurrent exchanges cannot each admit max_total.
var observerMu sync.Mutex

// persistObserverSnapshot stores a snapshot from the researcher transport or
// a tsh pull.
func (c *Supervisor) persistObserverSnapshot(alias, dest string, snapshot ObserverSnapshot) error {
	if c == nil || c.Run == nil {
		return fmt.Errorf("no run")
	}
	observerMu.Lock()
	defer observerMu.Unlock()
	snapshot.Workers = c.capSubagentWorkers(filepath.Dir(dest), snapshot.Workers)
	if snapshot.RunID != c.Run.ID || snapshot.Offset < 0 {
		return fmt.Errorf("invalid or stale observation snapshot")
	}
	offset := readOffset(dest + ".offset")
	if !snapshot.Reset && snapshot.Offset < offset {
		return fmt.Errorf("observation offset moved backwards")
	}

	// A full store keeps the cursor moving but drops the events; the receipt
	// flags the gap. The last batch may land up to one exchange past the limit.
	info, err := os.Stat(dest)
	full := len(snapshot.Events) > 0 && err == nil && info.Size() >= observerEventsLimit
	// If a previous call wrote bytes but crashed before advancing the cursor,
	// or the guest never got the acknowledgement, stable event ids make replay
	// safe. Canonical events remain append-only.
	seen := map[string]bool{}
	if len(snapshot.Events) > 0 && !full {
		for _, ev := range readNDJSON[RunnerEvent](dest) {
			if ev.ID != "" {
				seen[ev.ID] = true
			}
		}
	}
	f, err := os.OpenFile(dest, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(f)
	for _, ev := range snapshot.Events {
		if ev.RunID != "" && ev.RunID != c.Run.ID {
			_ = f.Close()
			return fmt.Errorf("stale runner event rejected")
		}
		if full || ev.ID != "" && seen[ev.ID] {
			continue
		}
		if err := enc.Encode(ev); err != nil {
			_ = f.Close()
			return err
		}
		if ev.ID != "" {
			seen[ev.ID] = true
		}
		if ev.Version != "" {
			_ = c.Run.noteFingerprint(map[string]string{"cli." + alias + "." + ev.Provider: ev.Version})
		}
		if ev.ModelSource == "reported" {
			_ = c.Run.noteFingerprint(map[string]string{"model." + alias + "." + ev.Provider: ev.Model})
		}
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if snapshot.Report != "" {
		if err := atomicObserverWrite(filepath.Join(filepath.Dir(dest), "report.md"), []byte(snapshot.Report)); err != nil {
			return err
		}
	}
	for _, worker := range snapshot.Workers {
		r := worker.Record
		if r.RunID == c.Run.ID && safeName(r.ID) && strings.HasPrefix(r.ID, "sub-") && r.Result != "" {
			if err := atomicObserverWrite(filepath.Join(filepath.Dir(dest), "subagents", r.ID, "result.md"), []byte(Scrub(r.Result)+"\n")); err != nil {
				return err
			}
		}
	}
	if err := atomicObserverWrite(dest+".offset", []byte(strconv.FormatInt(snapshot.Offset, 10)+"\n")); err != nil {
		return err
	}
	receiptPath := filepath.Join(filepath.Dir(dest), "observer.json")
	receipt := readObserverReceipt(receiptPath, c.Run.ID)
	receipt.Observed, receipt.Error = time.Now().UTC().Format(time.RFC3339Nano), ""
	receipt.Reset = receipt.Reset || snapshot.Reset || full
	receipt.Workers = snapshot.Workers
	if snapshot.Budget != nil && snapshot.Budget.RunID == c.Run.ID {
		receipt.Budget = snapshot.Budget
	}
	receipt.ReportHash, receipt.ReportTruncated = snapshot.ReportHash, snapshot.ReportTruncated
	return saveObserverReceipt(receiptPath, receipt)
}
