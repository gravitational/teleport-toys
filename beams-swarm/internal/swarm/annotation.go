package swarm

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Annotation is human-authored metadata attached during or after a run. It never changes
// verifier truth or the recorded verdict.
type Annotation struct {
	ID         string   `json:"id,omitempty"`
	UTC        string   `json:"utc"`
	RunID      string   `json:"run_id"`
	Label      []string `json:"labels,omitempty"`
	Note       string   `json:"note,omitempty"`
	Blocker    string   `json:"blocker,omitempty"`
	Researcher string   `json:"researcher,omitempty"`
	Resolves   string   `json:"resolves,omitempty"`
}

// AddObservation records an operator observation without changing control,
// verdict, validity, confirmations or scores. Resolutions are append-only.
func AddObservation(runID string, a Annotation) (string, error) {
	rc, err := OpenRun(strings.TrimSpace(runID))
	if err != nil {
		return "", err
	}
	var clean []string
	for _, label := range a.Label {
		label = strings.TrimSpace(label)
		if label != "" {
			clean = append(clean, label)
		}
	}
	a.Label = clean
	a.Note = strings.TrimSpace(a.Note)
	a.Blocker = strings.ToLower(strings.TrimSpace(a.Blocker))
	a.Researcher = strings.TrimSpace(a.Researcher)
	a.Resolves = strings.TrimSpace(a.Resolves)
	if len(clean) == 0 && a.Note == "" && a.Blocker == "" && a.Resolves == "" {
		return "", fmt.Errorf("annotation needs a label, note, blocker or resolution")
	}
	switch a.Blocker {
	case "", "missing_input", "unavailable_service", "objective_unachievable", "other":
	default:
		return "", fmt.Errorf("unknown blocker %q", a.Blocker)
	}
	if a.Blocker != "" && a.Resolves != "" {
		return "", fmt.Errorf("a blocker and a resolution must be separate observations")
	}
	if a.Blocker != "" && a.Note == "" {
		return "", fmt.Errorf("blocker needs a note describing the evidence")
	}
	if a.Researcher != "" {
		if a.Blocker == "" {
			return "", fmt.Errorf("researcher requires a blocker")
		}
		rec, err := rc.LoadRecord()
		if err != nil {
			return "", err
		}
		found := false
		for _, m := range rec.Members {
			found = found || m.Alias == a.Researcher
		}
		if !found {
			return "", fmt.Errorf("researcher %q is not in this run", a.Researcher)
		}
	}
	a.ID = "obs-" + newID()
	a.UTC = time.Now().UTC().Format(time.RFC3339Nano)
	a.RunID = rc.ID
	path := filepath.Join(rc.Dir, "annotations.ndjson")
	err = rc.withLock(func() error {
		if a.Resolves != "" {
			previous, err := readAnnotations(rc.Dir, rc.ID)
			if err != nil {
				return err
			}
			found := false
			for _, p := range previous {
				if p.Resolves == a.Resolves {
					return fmt.Errorf("blocker %s is already resolved", a.Resolves)
				}
				found = found || (p.ID == a.Resolves && p.RunID == rc.ID && p.Blocker != "")
			}
			if !found {
				return fmt.Errorf("no blocker %q in this run", a.Resolves)
			}
		}
		data, err := json.Marshal(a)
		if err != nil {
			return err
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = f.Write(append(data, '\n'))
		return err
	})
	return path, err
}

func activeBlockers(observations []Annotation) []Annotation {
	resolved := map[string]bool{}
	for _, a := range observations {
		if a.Resolves != "" {
			resolved[a.Resolves] = true
		}
	}
	var out []Annotation
	for _, a := range observations {
		if a.Blocker != "" && !resolved[a.ID] {
			a.Label = append([]string(nil), a.Label...)
			a.Note = Scrub(a.Note)
			a.Researcher = Scrub(a.Researcher)
			for i := range a.Label {
				a.Label[i] = Scrub(a.Label[i])
			}
			out = append(out, a)
		}
	}
	return out
}

func LoadAnnotations(runID string) ([]Annotation, error) {
	rc, err := OpenRun(strings.TrimSpace(runID))
	if err != nil {
		return nil, err
	}
	return readAnnotations(rc.Dir, rc.ID)
}

func readAnnotations(dir, runID string) ([]Annotation, error) {
	data, err := os.ReadFile(filepath.Join(dir, "annotations.ndjson"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Annotation
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var a Annotation
		if err := json.Unmarshal([]byte(line), &a); err != nil {
			return nil, err
		}
		if a.RunID != runID {
			return nil, fmt.Errorf("observation run does not match %s", runID)
		}
		out = append(out, a)
	}
	return out, nil
}
