package swarm

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/core"
)

func TestLongResearchPostsFitBoardLimit(t *testing.T) {
	for _, kind := range []string{"failed-route", "hypothesis", "discovery", "candidate"} {
		for _, text := range []string{strings.Repeat("x", 240), strings.Repeat("x", 400), strings.Repeat("puffin 🐧 ", 40)} {
			msg, err := messageForPost("RESEARCHER-fixture", []string{kind, text})
			if err != nil || !utf8.ValidString(msg.Text) || len(msg.Text) > factTextMax {
				t.Fatalf("invalid truncated post: %+v %v", msg, err)
			}
			if err := ValidateFact(msg); err != nil {
				t.Fatalf("CLI produced a rejected post: %v", err)
			}
		}
	}
}

func TestDeadlineRetainsStopReasonWhenUsageFooterIsMissing(t *testing.T) {
	cfg := testBudgetConfig(5)
	l, err := openBudgetLedger(filepath.Join(t.TempDir(), "budget.json"), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("BEAM_SWARM_BUDGET_LEDGER", l.path)
	t.Setenv("BEAM_SWARM_BUDGET_RUN_ID", cfg.RunID)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, _, events, err := finishProviderSpec(ctx, AgentSpec{PromptFile: filepath.Join(t.TempDir(), "prompt.md"), Provider: ProviderSpec{Provider: "claude", Argv: []string{"/bin/sh", "-c", "sleep 10"}}}, func(e RunnerEvent) {
		if e.Type == "started" {
			<-ctx.Done()
			l.stop("budget_usage_unavailable")
		}
	})
	if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, errBudgetStopped) {
		t.Fatalf("lost deadline or accounting gap: %v", err)
	}
	if len(events) == 0 || events[len(events)-1].Phase != "timeout" {
		t.Fatalf("deadline shown as a provider failure: %+v", events)
	}
	out := &workOut{StopReason: "deadline", Report: "Saved evidence", Budget: &BudgetSnapshot{StopReason: "budget_usage_unavailable", LimitUSD: 5, UnmeasuredRequests: 1}}
	if err := finalizeBudgetReport(t.TempDir(), out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Report, "interrupted at the research deadline") || strings.Contains(out.Report, "Budget accounting stopped:") {
		t.Fatalf("misleading deadline accounting report: %s", out.Report)
	}
}

func TestGuestStatusDistinguishesTimeAndMoneyRemaining(t *testing.T) {
	now, _ := time.Parse(time.RFC3339, "2026-10-05T23:00:36Z")
	ctrl := RunControl{RunID: "run-fixture", State: runControlGo, Deadline: "2026-10-05T23:02:57Z"}
	budget := &BudgetSnapshot{RunID: ctrl.RunID, LimitUSD: 5, EstimatedUSD: .360850, RemainingUSD: 4.639150}
	status := guestLimitStatus(ctrl, budget, now)
	for _, want := range []string{"state go", "current_time_utc 2026-10-05T23:00:36Z", "time_remaining_seconds 141", "inference_remaining_usd 4.639150", "budget_stop_reason none"} {
		if !strings.Contains(status, want) {
			t.Errorf("status omitted %q: %s", want, status)
		}
	}
	budget.RunID = "run-previous"
	if status := guestLimitStatus(ctrl, budget, now.Add(5*time.Minute)); !strings.Contains(status, "time_remaining_seconds 0") || strings.Contains(status, "inference_remaining_usd") {
		t.Fatalf("expired time or stale budget misreported: %s", status)
	}
}

func TestSummaryIncludesRecordedLimitsDespiteReportCutoffClaim(t *testing.T) {
	c := fakeSupervisor(t, func(context.Context, string) (Result, error) { return Result{}, nil })
	rc, err := BeginRun("summary-limits")
	if err != nil {
		t.Fatal(err)
	}
	c.Run = rc
	c.Run.Members = []Member{{Beam: core.Beam{Alias: "alpha", UUID: "u-alpha"}}}
	c.Experiment.Limits.MaxRounds = 1
	if err := rc.SaveRecord(RunRecord{RunID: rc.ID, Started: "2026-10-05T22:59:57Z", Researchers: []ResearcherRecord{{Alias: "alpha", ExitStatus: "ok", Finished: "2026-10-05T23:00:36Z", Budget: &BudgetSnapshot{RunID: rc.ID, LimitUSD: 5, EstimatedUSD: .360850, RemainingUSD: 4.639150}}}}); err != nil {
		t.Fatal(err)
	}
	ctrl, _ := json.Marshal(RunControl{RunID: rc.ID, State: runControlStop, Deadline: "2026-10-05T23:02:57Z"})
	mustWrite(t, rc.controlPath(), string(ctrl))
	mustWrite(t, filepath.Join(rc.researcherDir("alpha"), "report.md"), "Budget cutoff reached; out of time.")
	in, err := c.summaryEvidence("review_required", "completed")
	if err != nil {
		t.Fatal(err)
	}
	if in.Termination != "completed" || in.RoundLimit != 1 || in.ResearchFinished != "2026-10-05T23:00:36Z" || len(in.Beams) != 1 || in.Beams[0].Budget.StopReason != "" || in.Beams[0].Budget.RemainingUSD != 4.639150 {
		t.Fatalf("recorded evidence lost: %+v", in)
	}
	facts := summaryLimitFacts(in)
	if !strings.Contains(facts, "141 seconds before its deadline") || !strings.Contains(facts, "Recorded research stop: completed") {
		t.Fatalf("misleading summary timing: %s", facts)
	}
	data, _ := json.Marshal(in)
	prompt := masterSummaryPrompt(data)
	if !strings.Contains(prompt, "Explicitly flag contradictory cutoff claims") || !strings.Contains(prompt, `"remaining_usd":4.63915`) {
		t.Fatal("master did not receive the instruction and evidence needed to challenge the cutoff claim")
	}
}

func TestUncappedResearchContinuesAfterEarlyResponseUntilRecordedStop(t *testing.T) {
	dir := t.TempDir()
	ctrl := filepath.Join(dir, "control.json")
	mustWrite(t, ctrl, `{"state":"go"}`)
	calls := 0
	out, err := runGuestRounds(ResearcherIdentity{Handle: "RESEARCHER-fixture", Alias: "fixture"}, "codex", "fixture", "u", "goal", guestRoundDeps{
		workDir: dir, controlPath: ctrl, maxRounds: 0, pause: time.Millisecond, post: func(Message) error { return nil },
		runBrain: func(context.Context, string) (string, error) {
			calls++
			if calls == 1 {
				return `{"report":"Budget cutoff reached; out of time."}`, nil
			}
			mustWrite(t, filepath.Join(dir, "report.md"), "Useful puffin finding on the next round.")
			mustWrite(t, ctrl, `{"state":"stop","reason":"deadline"}`)
			return `{"report":"Useful puffin finding on the next round."}`, nil
		},
	})
	if err != nil || out == nil || calls != 2 || out.StopReason != "deadline" || !strings.Contains(out.Report, "Useful puffin finding") {
		t.Fatalf("early response stopped uncapped research: calls=%d out=%+v err=%v", calls, out, err)
	}
}
