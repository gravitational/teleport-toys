package swarm

import (
	"context"
	"errors"
	"math"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestProviderUsageDisjointCacheAccounting(t *testing.T) {
	codex, ok := usageFromCodex(map[string]any{"input_tokens": float64(100), "cached_input_tokens": float64(70), "output_tokens": float64(20)})
	if !ok || codex.InputTokens != 30 || codex.PromptTokens() != 100 || codex.TotalTokens != 120 {
		t.Fatalf("Codex cache counted twice: %+v", codex)
	}
	claude, ok := usageFrom(map[string]any{"input_tokens": float64(30), "cache_read_input_tokens": float64(70), "output_tokens": float64(20)})
	if !ok || claude != codex {
		t.Fatalf("equivalent provider consumption differs: Claude=%+v Codex=%+v", claude, codex)
	}
	partial, ok := usageFrom(map[string]any{"input_tokens": float64(4)})
	if !ok || partial.TotalTokens != 4 || !partial.PartialTokens || partial.TokenStatus() != "partial" {
		t.Fatalf("partial report was discarded or treated as complete: %+v", partial)
	}
	partialCache, ok := usageFromCodex(map[string]any{"cached_input_tokens": float64(70)})
	if !ok || partialCache.TotalTokens != 70 || !partialCache.PartialTokens {
		t.Fatalf("partial cache report discarded available consumption: %+v", partialCache)
	}
	for _, adapter := range []func(any) (Usage, bool){usageFrom, usageFromCodex} {
		for _, invalid := range []any{nil, map[string]any{}, map[string]any{"input_tokens": "unknown"}} {
			if usage, ok := adapter(invalid); ok || usage.Reported {
				t.Fatalf("missing metadata became zero usage: %+v", usage)
			}
		}
	}
}

func TestTelemetryReplaysCumulativeUsageAndOverlappingTools(t *testing.T) {
	start := time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC)
	event := func(seq uint64, second int, typ, phase string, ids ...string) RunnerEvent {
		return RunnerEvent{ID: "event-" + strconv.FormatUint(seq, 10), RunID: "run-local", Attempt: "a", Sequence: seq, Time: start.Add(time.Duration(second) * time.Second), Type: typ, Phase: phase, ToolIDs: ids}
	}
	early := Usage{AccountingVersion: 2, Reported: true, InputTokens: 100, OutputTokens: 10, TotalTokens: 110}
	final := Usage{AccountingVersion: 2, Reported: true, InputTokens: 100, OutputTokens: 60, TotalTokens: 160, Attempts: 1, ReportedAttempts: 1}
	events := []RunnerEvent{
		event(1, 0, "started", ""), event(2, 2, "tool", "tool_started", "x"), event(3, 3, "tool", "tool_started", "y"),
		event(4, 4, "tool_result", "tool_finished", "x"), event(5, 6, "tool_result", "tool_finished", "y"),
		event(6, 8, "result", ""), event(7, 10, "finished", ""), event(8, 10, "accounting", ""),
	}
	events[5].Usage, events[7].Usage = &early, &final
	events = append(events, events[5], events[7]) // replay after a cursor-write crash
	view, usage := collectTelemetry(events, start.Add(20*time.Second))
	if usage.TotalTokens != 160 || usage.Attempts != 1 || usage.TokenStatus() != "reported" || usage.CostStatus() != "unavailable" {
		t.Fatalf("cumulative usage/replay inflated totals: %+v", usage)
	}
	if view.ToolSeconds != 4 || view.ToolCalls != 2 || view.ResponseSeconds != 6 || view.ElapsedSeconds != 10 || view.ResponseTPS == nil || math.Abs(*view.ResponseTPS-10) > 1e-9 {
		t.Fatalf("overlapping tools must count their union: %+v", view)
	}
	if view.ContextTokens != 0 {
		t.Fatal("session totals became context occupancy")
	}
	missing := append(append([]RunnerEvent{}, events[:3]...), events[4:8]...)
	gap, _ := collectTelemetry(missing, start.Add(20*time.Second))
	if !gap.EventGap || gap.TimingComplete || gap.ResponseTPS != nil {
		t.Fatalf("gap produced a precise rate: %+v", gap)
	}
}

func TestTelemetryFailureCoverageAndReportedModel(t *testing.T) {
	start := time.Now().UTC().Add(-20 * time.Second)
	usage := Usage{AccountingVersion: 2, Reported: true, InputTokens: 100, OutputTokens: 20, TotalTokens: 120}
	events := []RunnerEvent{
		{Attempt: "failed", Sequence: 1, Type: "started", Time: start},
		{Attempt: "failed", Sequence: 2, Type: "ended", Phase: "failed", Time: start.Add(time.Second)},
		{Attempt: "retry", Sequence: 1, Type: "started", Provider: "claude", Model: "alias", SessionMode: "fresh", Time: start.Add(2 * time.Second)},
		{Attempt: "retry", Sequence: 2, Type: "session", Session: "native-id", Model: "actual-version", ModelSource: "reported", Time: start.Add(3 * time.Second)},
		{Attempt: "retry", Sequence: 3, Type: "result", Usage: &usage, Time: start.Add(4 * time.Second)},
		{Attempt: "retry", Sequence: 4, Type: "finished", Model: "alias", Time: start.Add(5 * time.Second)},
	}
	view, total := collectTelemetry(events, time.Now().UTC())
	if total.Attempts != 2 || total.ReportedAttempts != 1 || total.TokenStatus() != "partial" || total.CostStatus() != "unavailable" {
		t.Fatalf("failed attempts disappeared: %+v", total)
	}
	if view.ResponseTPS != nil || view.Model != "actual-version" || view.ModelSource != "reported" || view.Session != "native-id" || view.SessionMode != "fresh" {
		t.Fatalf("invented timing/session/model metadata: %+v", view)
	}
}

func TestCancelledInvocationKeepsAttemptAndReportedUsage(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	command := `printf '%s\n' '{"type":"result","usage":{"input_tokens":30,"output_tokens":10},"total_cost_usd":0.25}'; sleep 10`
	_, usage, events, err := finishProviderSpec(ctx, AgentSpec{
		RunID: "run-local", Prompt: "fixture", PromptFile: filepath.Join(t.TempDir(), "prompt.md"),
		Provider: ProviderSpec{Provider: "claude", Argv: []string{"sh", "-c", command}},
	}, nil)
	if !errors.Is(err, context.DeadlineExceeded) || usage.Attempts != 1 || usage.TotalTokens != 40 || usage.CostedAttempts != 1 {
		t.Fatalf("cancelled consumption lost: usage=%+v err=%v", usage, err)
	}
	if events[len(events)-1].Phase != "timeout" {
		t.Fatalf("missing timeout lifecycle: %+v", events)
	}
	for i, event := range events {
		if event.RunID != "run-local" || event.Attempt == "" || event.ID == "" || event.Sequence != uint64(i+1) {
			t.Fatalf("unstable event identity: %+v", event)
		}
	}
}

func TestClaudeContextAndToolEventsExcludeReasoning(t *testing.T) {
	event, ok := parseClaudeStream(`{"type":"assistant","message":{"model":"actual","usage":{"input_tokens":30,"output_tokens":2,"cache_read_input_tokens":70},"content":[{"type":"thinking","thinking":"private secret"},{"type":"tool_use","id":"one","name":"Read"},{"type":"tool_use","id":"two","name":"Bash"}]}}`, ProviderSpec{Provider: "claude"})
	if !ok || event.ContextTokens != 102 || event.Phase != "tool_started" || len(event.ToolIDs) != 2 || strings.Contains(event.Text, "secret") {
		t.Fatalf("incorrect context/tool metadata: %+v", event)
	}
	result, ok := parseClaudeStream(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"one","content":""},{"type":"tool_result","tool_use_id":"two","content":"done"}]}}`, ProviderSpec{Provider: "claude"})
	if !ok || result.Phase != "tool_finished" || len(result.ToolIDs) != 2 {
		t.Fatalf("tool completions missing: %+v", result)
	}
}
