package swarm

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// Alternating variants within each repeat reduces grouping by time of day or
// provider conditions. Rotation also avoids always running one variant first.
func interleaveTrials(grouped []TrialSpec, variants, repeats int) []TrialSpec {
	if variants <= 0 || repeats <= 0 || len(grouped) != variants*repeats {
		return grouped
	}
	out := make([]TrialSpec, 0, len(grouped))
	for repeat := 0; repeat < repeats; repeat++ {
		for position := 0; position < variants; position++ {
			variant := (position + repeat) % variants
			out = append(out, grouped[variant*repeats+repeat])
		}
	}
	return out
}

// FreezeSuiteMemory captures every namespace once, before any researcher starts.
// Trial outputs still persist separately, but cannot become another trial's input.
// Dry-run Trials() never creates this snapshot.
func FreezeSuiteMemory(suiteID string, trials []TrialSpec) ([]TrialSpec, error) {
	root, err := SwarmDir()
	if err != nil || !safeName(suiteID) {
		return nil, fmt.Errorf("invalid suite memory root")
	}
	type frozen struct{ dir, hash string }
	namespaces := map[string]frozen{}
	for i := range trials {
		ch := trials[i].Experiment
		if ch.memoryMode() != MemoryExperiment {
			continue
		}
		ns := ch.memoryNamespace()
		if !safeName(ns) {
			return nil, fmt.Errorf("invalid memory namespace")
		}
		value, ok := namespaces[ns]
		if !ok {
			dest := filepath.Join(root, "suites", suiteID, "memory-baselines", newID(), ns)
			source := filepath.Join(root, "memory", ns)
			if err := copyMemoryBaseline(source, dest); err != nil {
				return nil, err
			}
			hash, err := treeDigest(dest)
			if err != nil {
				return nil, err
			}
			value = frozen{dest, hash}
			namespaces[ns] = value
		}
		trials[i].MemoryInputDir, trials[i].MemoryInputSHA = value.dir, value.hash
	}
	return trials, nil
}

func copyMemoryBaseline(source, dest string) error {
	if _, err := os.Stat(source); os.IsNotExist(err) {
		return os.MkdirAll(dest, 0o755)
	}
	before, err := treeDigest(source)
	if err != nil {
		return err
	}
	if err := filepath.Walk(source, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return fmt.Errorf("memory snapshot rejects special files")
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dest, rel)
		if info.IsDir() {
			if err := os.MkdirAll(target, info.Mode().Perm()); err != nil {
				return err
			}
			return os.Chmod(target, info.Mode().Perm())
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm())
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(out, in)
		syncErr := out.Sync()
		closeErr := out.Close()
		if copyErr != nil {
			return copyErr
		}
		if syncErr != nil {
			return syncErr
		}
		return closeErr
	}); err != nil {
		return err
	}
	after, err := treeDigest(source)
	if err != nil {
		return err
	}
	copied, err := treeDigest(dest)
	if err != nil {
		return err
	}
	if before != after || before != copied {
		return fmt.Errorf("memory changed during snapshot")
	}
	return nil
}

func (rc *RunContext) noteFingerprint(values map[string]string) error {
	return rc.withLock(func() error {
		rec, err := rc.loadRecordUnlocked()
		if err != nil {
			return err
		}
		if rec.Fingerprint == nil {
			rec.Fingerprint = map[string]string{}
		}
		for key, value := range values {
			rec.Fingerprint[key] = value
		}
		return rc.writeRecordUnlocked(rec)
	})
}
