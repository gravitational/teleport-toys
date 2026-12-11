package swarm

import (
	"math"
	"sort"
	"time"
)

// ExecutionView describes observable process activity. It is independent of the
// experiment verdict, connection health and whether an operator has seen a result.
type ExecutionView struct {
	Phase           string   `json:"phase"`
	Source          string   `json:"source"`
	Provider        string   `json:"provider,omitempty"`
	Model           string   `json:"model,omitempty"`
	ModelSource     string   `json:"model_source,omitempty"`
	Effort          string   `json:"effort,omitempty"`
	Version         string   `json:"cli_version,omitempty"`
	Session         string   `json:"native_session,omitempty"`
	SessionMode     string   `json:"session_mode"`
	Attempt         string   `json:"attempt,omitempty"`
	Started         string   `json:"started,omitempty"`
	Finished        string   `json:"finished,omitempty"`
	LastActivity    string   `json:"last_activity,omitempty"`
	Heartbeat       string   `json:"heartbeat,omitempty"`
	CurrentTool     string   `json:"current_tool,omitempty"`
	ToolCalls       int      `json:"tool_calls"`
	ElapsedSeconds  float64  `json:"elapsed_seconds"`
	ToolSeconds     float64  `json:"tool_seconds"`
	ResponseSeconds float64  `json:"response_seconds"`
	ResponseTPS     *float64 `json:"response_tps,omitempty"`
	TimingComplete  bool     `json:"timing_complete"`
	ContextTokens   int64    `json:"last_request_tokens,omitempty"`
	Sequence        uint64   `json:"sequence,omitempty"`
	EventGap        bool     `json:"event_gap,omitempty"`
}

type attemptTelemetry struct {
	start          time.Time
	end            time.Time
	tools          map[string]string
	toolStart      time.Time
	toolSeconds    float64
	toolCalls      int
	usage          Usage
	timingComplete bool
	sequence       uint64
	phase          string
	provider       string
	model          string
	modelSource    string
}

// collectTelemetry deduplicates replayed attempts and usage snapshots. Provider
// result usage is cumulative for an invocation, never an additive event delta.
// Response time includes startup/network time and excludes the UNION of observed
// tool intervals. It is not provider decoding speed or a quality measurement.
func collectTelemetry(events []RunnerEvent, now time.Time) (ExecutionView, Usage) {
	v := ExecutionView{Phase: "unknown", Source: "provider_events", SessionMode: "unreported"}
	attempts := map[string]*attemptTelemetry{}
	var order []string
	seen := map[string]bool{}
	var current *attemptTelemetry
	var earliest time.Time
	for _, ev := range events {
		if ev.ID != "" && seen[ev.ID] {
			continue
		}
		if ev.ID != "" {
			seen[ev.ID] = true
		}
		if ev.Attempt == "" || ev.Type == "failover" {
			continue
		}
		a := attempts[ev.Attempt]
		if a == nil {
			a = &attemptTelemetry{tools: map[string]string{}, timingComplete: ev.Type == "started", phase: "unknown"}
			attempts[ev.Attempt] = a
			order = append(order, ev.Attempt)
		}
		if ev.Sequence > 0 {
			if ev.Sequence <= a.sequence {
				continue
			}
			if ev.Sequence != a.sequence+1 {
				v.EventGap = true
				a.timingComplete = false
			}
			a.sequence = ev.Sequence
		}
		if ev.Provider != "" {
			a.provider = Scrub(ev.Provider)
		}
		if ev.Model != "" && (a.modelSource != "reported" || ev.ModelSource == "reported") {
			a.model = Scrub(ev.Model)
			a.modelSource = "configured"
			if ev.ModelSource == "reported" {
				a.modelSource = "reported"
			}
		}
		if ev.Type == "started" {
			current = a
			v.Attempt = ev.Attempt
			a.start, a.phase = ev.Time, "working"
			if earliest.IsZero() || ev.Time.Before(earliest) {
				earliest = ev.Time
			}
			v.Effort, v.Version = Scrub(ev.Effort), Scrub(ev.Version)
			v.SessionMode = ev.SessionMode
			if v.SessionMode == "" {
				v.SessionMode = "unreported"
			}
			v.Session = ""
			v.ContextTokens = 0
		}
		if current == nil {
			current = a
			v.Attempt = ev.Attempt
		}
		if ev.Type == "heartbeat" {
			v.Heartbeat = stamp(ev.Time)
		} else if !ev.Time.IsZero() {
			v.LastActivity = stamp(ev.Time)
		}
		if ev.Session != "" && a == current {
			v.Session = Scrub(ev.Session)
		}
		if ev.ContextTokens > 0 && a == current {
			v.ContextTokens = ev.ContextTokens
		}
		if ev.Usage != nil {
			a.usage = *ev.Usage
		}
		switch ev.Phase {
		case "tool_started":
			if len(a.tools) == 0 {
				a.toolStart = ev.Time
			}
			for _, id := range ev.ToolIDs {
				if id == "" {
					a.timingComplete = false
					id = "unidentified"
				}
				if _, exists := a.tools[id]; !exists {
					a.toolCalls++
				}
				a.tools[id] = Scrub(ev.Text)
			}
			a.phase = "tool"
		case "tool_finished":
			for _, id := range ev.ToolIDs {
				if _, exists := a.tools[id]; !exists || id == "" {
					a.timingComplete = false
				}
				delete(a.tools, id)
			}
			if len(a.tools) == 0 {
				if !a.toolStart.IsZero() && !ev.Time.Before(a.toolStart) {
					a.toolSeconds += ev.Time.Sub(a.toolStart).Seconds()
				}
				a.toolStart = time.Time{}
				a.phase = "working"
			}
		}
		switch ev.Type {
		case "finished", "ended":
			a.end = ev.Time
			a.phase = "finished"
			if ev.Phase != "" {
				a.phase = ev.Phase
			}
			if len(a.tools) > 0 {
				a.timingComplete = false
			}
		}
	}
	var usage Usage
	var responseSeconds float64
	var rateTokens int64
	rateComplete := true
	completed := 0
	for _, id := range order {
		a := attempts[id]
		// An active invocation already consumed compute even before usage arrives.
		if a.usage.Attempts == 0 {
			a.usage.Attempts = 1
			a.usage.AccountingVersion = 2
			if a.usage.Reported {
				a.usage.ReportedAttempts = 1
			}
			if a.usage.CostReported {
				a.usage.CostedAttempts = 1
			}
		}
		usage = usage.add(a.usage)
		v.ToolCalls += a.toolCalls
		end := a.end
		if end.IsZero() {
			end = now
		}
		duration := math.Max(0, end.Sub(a.start).Seconds())
		if a.start.IsZero() {
			duration = 0
		}
		tools := a.toolSeconds
		if !a.toolStart.IsZero() && len(a.tools) > 0 {
			tools += math.Max(0, end.Sub(a.toolStart).Seconds())
		}
		tools = math.Min(tools, duration)
		v.ToolSeconds += tools
		if !a.end.IsZero() {
			completed++
			responseSeconds += math.Max(0, duration-tools)
			rateTokens += a.usage.OutputTokens
			rateComplete = rateComplete && a.timingComplete && a.usage.Reported && !a.usage.PartialTokens
		}
		if a == current {
			v.Phase = a.phase
			v.Provider, v.Model = a.provider, a.model
			v.ModelSource = a.modelSource
			v.Sequence = a.sequence
			v.Finished = stamp(a.end)
			keys := make([]string, 0, len(a.tools))
			for key := range a.tools {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			if len(keys) > 0 {
				v.CurrentTool = a.tools[keys[0]]
			}
		}
	}
	v.Started = stamp(earliest)
	if !earliest.IsZero() {
		end := now
		if current != nil && !current.end.IsZero() {
			end = current.end
		}
		v.ElapsedSeconds = math.Max(0, end.Sub(earliest).Seconds())
	}
	v.ResponseSeconds = responseSeconds
	v.TimingComplete = completed > 0 && rateComplete && !v.EventGap
	if v.TimingComplete && responseSeconds > 0 && rateTokens > 0 {
		rate := float64(rateTokens) / responseSeconds
		v.ResponseTPS = &rate
	}
	return v, usage
}
