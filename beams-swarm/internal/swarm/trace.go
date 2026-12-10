package swarm

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// TraceEvent is the normalized observable trajectory for a run. It contains
// actions and outcomes, never hidden model reasoning.
type TraceEvent struct {
	UTC        string         `json:"utc"`
	Type       string         `json:"type"`
	RunID      string         `json:"run_id"`
	Researcher string         `json:"researcher,omitempty"`
	Text       string         `json:"text,omitempty"`
	Fields     map[string]any `json:"fields,omitempty"`
}

// BuildTrace merges durable journal, board and researcher runner events into a
// single portable NDJSON file. Source files remain canonical.
func BuildTrace(runID string) (string, error) {
	rc, err := OpenRun(strings.TrimSpace(runID))
	if err != nil {
		return "", err
	}
	path := filepath.Join(rc.Dir, "trace.ndjson")
	var events []TraceEvent
	if data, err := os.ReadFile(rc.journalPath()); err == nil {
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			if line == "" {
				continue
			}
			var ev JournalEvent
			if json.Unmarshal([]byte(line), &ev) == nil {
				events = append(events, TraceEvent{UTC: ev.UTC, Type: "journal." + ev.Kind, RunID: rc.ID, Researcher: ev.Beam, Text: ev.Text})
			}
		}
	}
	if data, err := os.ReadFile(rc.boardPath()); err == nil {
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			if line == "" {
				continue
			}
			var ev Message
			if json.Unmarshal([]byte(line), &ev) == nil {
				events = append(events, TraceEvent{UTC: ev.UTC, Type: "peer." + strings.ToLower(ev.Kind), RunID: rc.ID, Researcher: ev.From, Fields: map[string]any{"id": ev.ID, "to": ev.To, "fact": ev.Fact}, Text: ev.Text})
			}
		}
	}
	rec, _ := rc.LoadRecord()
	observations, err := LoadAnnotations(rc.ID)
	if err != nil {
		return "", fmt.Errorf("load observations: %w", err)
	}
	for _, a := range observations {
		kind := "observation.note"
		if a.Blocker != "" {
			kind = "observation.blocker"
		} else if a.Resolves != "" {
			kind = "observation.resolved"
		}
		events = append(events, TraceEvent{UTC: a.UTC, Type: kind, RunID: rc.ID, Researcher: a.Researcher, Text: a.Note, Fields: map[string]any{"id": a.ID, "blocker": a.Blocker, "resolves": a.Resolves, "labels": a.Label, "source": "operator"}})
	}
	for _, m := range rec.Members {
		data, err := os.ReadFile(filepath.Join(rc.researcherDir(m.Alias), "events.ndjson"))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			if line == "" {
				continue
			}
			var ev RunnerEvent
			if json.Unmarshal([]byte(line), &ev) != nil {
				continue
			}
			utc := ""
			if !ev.Time.IsZero() {
				utc = ev.Time.UTC().Format(time.RFC3339Nano)
			}
			events = append(events, TraceEvent{UTC: utc, Type: "runner." + ev.Type, RunID: rc.ID, Researcher: m.Alias, Text: ev.Text, Fields: map[string]any{"id": ev.ID, "attempt": ev.Attempt, "sequence": ev.Sequence, "phase": ev.Phase, "tool_ids": ev.ToolIDs, "provider": ev.Provider, "model": ev.Model, "model_source": ev.ModelSource, "usage": ev.Usage, "native_session": ev.Session, "cli_version": ev.Version, "last_request_tokens": ev.ContextTokens}})
		}
	}
	sort.SliceStable(events, func(i, j int) bool {
		a, ae := time.Parse(time.RFC3339Nano, events[i].UTC)
		b, be := time.Parse(time.RFC3339Nano, events[j].UTC)
		if ae == nil && be == nil {
			return a.Before(b)
		}
		if ae != nil && be == nil {
			return true
		}
		if ae == nil && be != nil {
			return false
		}
		return events[i].UTC < events[j].UTC
	})
	out, err := os.CreateTemp(rc.Dir, ".trace-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(out.Name())
	defer out.Close()
	enc := json.NewEncoder(out)
	for _, ev := range events {
		if err := enc.Encode(ev); err != nil {
			return "", err
		}
	}
	if err := out.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(out.Name(), path); err != nil {
		return "", err
	}
	return path, nil
}
