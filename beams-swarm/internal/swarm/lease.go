package swarm

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/core"
	"golang.org/x/sys/unix"
)

// BeamLease is one researcher's claim on a Beam. A lease stays while the
// run is open or quarantined, including after the swarm process exits,
// until automatic cleanup confirms leftover researchers stopped.
type BeamLease struct {
	RunID    string `json:"run_id"`
	UUID     string `json:"uuid,omitempty"`
	LeasedAt string `json:"leased_at"`
}

type leaseBook struct {
	Beams map[string]BeamLease `json:"beams"`
}

func withLeases(fn func(*leaseBook) error) error {
	root, err := SwarmDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(root, "leases.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX); err != nil {
		return err
	}
	defer unix.Flock(int(lock.Fd()), unix.LOCK_UN)

	path := filepath.Join(root, "leases.json")
	book := &leaseBook{Beams: map[string]BeamLease{}}
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if len(data) > 0 {
		if err := json.Unmarshal(data, book); err != nil {
			return err
		}
	}
	if book.Beams == nil {
		book.Beams = map[string]BeamLease{}
	}
	if err := fn(book); err != nil {
		return err
	}
	out, err := json.MarshalIndent(book, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(out, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func loadLeases() (leaseBook, error) {
	var book leaseBook
	err := withLeases(func(b *leaseBook) error {
		book.Beams = map[string]BeamLease{}
		for k, v := range b.Beams {
			book.Beams[k] = v
		}
		return nil
	})
	return book, err
}

func (b leaseBook) busy(alias, self string) bool {
	alias = strings.TrimSpace(alias)
	if alias == "" || b.Beams == nil {
		return false
	}
	cur, ok := b.Beams[alias]
	if !ok {
		return false
	}
	if cur.RunID == self {
		return false
	}
	return leaseReserved(cur.RunID)
}

// leaseReserved is true while a run still owns the Beam: a live supervisor
// holds it, or automatic cleanup has not yet finished. A crash after Finish
// and before release must not free Beams while leftover researchers may
// still be running. Missing runs and runs whose cleanup has finished are free.
func leaseReserved(id string) bool {
	if !safeRunID(id) {
		return false
	}
	dir, err := runDirFor(id)
	if err != nil {
		return false
	}
	if _, err := os.Stat(dir); err != nil {
		return false
	}
	if supervisorHeld(dir) {
		return true
	}
	data, err := os.ReadFile(filepath.Join(dir, "run.json"))
	if err != nil {
		return true
	}
	var rec RunRecord
	if json.Unmarshal(data, &rec) != nil {
		return true
	}
	if rec.Cleanup != nil && strings.TrimSpace(rec.Cleanup.Finished) != "" {
		return false
	}
	return true
}

func peekLeasedRunIDs() map[string]bool {
	out := map[string]bool{}
	root, err := SwarmDir()
	if err != nil {
		return out
	}
	data, err := os.ReadFile(filepath.Join(root, "leases.json"))
	if err != nil {
		return out
	}
	var book leaseBook
	if json.Unmarshal(data, &book) != nil || book.Beams == nil {
		return out
	}
	for _, cur := range book.Beams {
		if id := strings.TrimSpace(cur.RunID); id != "" {
			out[id] = true
		}
	}
	return out
}

func (b leaseBook) available(live []core.Beam, self string, lab LabBeam) []core.Beam {
	var out []core.Beam
	for _, beam := range live {
		if sameLabBeam(beam.UUID, beam.Alias, lab) {
			continue
		}
		if b.busy(beam.Alias, self) || b.busy(beam.UUID, self) {
			continue
		}
		out = append(out, beam)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Alias == out[j].Alias {
			return out[i].UUID < out[j].UUID
		}
		return out[i].Alias < out[j].Alias
	})
	return out
}

func (b *leaseBook) claim(runID string, beams []core.Beam) error {
	if b.Beams == nil {
		b.Beams = map[string]BeamLease{}
	}
	now := time.Now().UTC().Format(time.RFC3339)
	for _, beam := range beams {
		key := strings.TrimSpace(beam.Alias)
		if key == "" {
			key = strings.TrimSpace(beam.UUID)
		}
		if key == "" {
			continue
		}
		if b.busy(key, runID) {
			return fmt.Errorf("beam %s is leased by %s", key, b.Beams[key].RunID)
		}
		b.Beams[key] = BeamLease{RunID: runID, UUID: beam.UUID, LeasedAt: now}
	}
	return nil
}

func releaseLeases(runID string) error {
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return nil
	}
	return withLeases(func(b *leaseBook) error {
		for key, cur := range b.Beams {
			if cur.RunID == runID {
				delete(b.Beams, key)
			}
		}
		return nil
	})
}

func CleanStaleLeases() (int, error) {
	n := 0
	err := withLeases(func(b *leaseBook) error {
		for key, cur := range b.Beams {
			if leaseReserved(cur.RunID) {
				continue
			}
			delete(b.Beams, key)
			n++
		}
		return nil
	})
	return n, err
}

func FormatLeases() (string, error) {
	book, err := loadLeases()
	if err != nil {
		return "", err
	}
	if len(book.Beams) == 0 {
		return "No Beam leases.\n", nil
	}
	keys := make([]string, 0, len(book.Beams))
	for k := range book.Beams {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	fmt.Fprintf(&b, "%-24s %-16s %s\n", "BEAM", "RUN", "LEASED")
	for _, k := range keys {
		cur := book.Beams[k]
		fmt.Fprintf(&b, "%-24s %-16s %s\n", k, cur.RunID, cur.LeasedAt)
	}
	return b.String(), nil
}
