package swarm

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/core"
)

func TestDeadlineStopsResearchThenSummarizesOutsideResearchTime(t *testing.T) {
	for _, scenario := range []string{"research deadline", "parent deadline", "master unavailable"} {
		t.Run(scenario, func(t *testing.T) {
			var c *Supervisor
			var finished, summaries atomic.Int64
			stopReceived := map[string]chan struct{}{"alpha": make(chan struct{}), "beta": make(chan struct{})}
			var pushed sync.Map
			c = fakeSupervisor(t, func(ctx context.Context, alias string) (Result, error) {
				select {
				case <-stopReceived[alias]:
				case <-ctx.Done():
					t.Error("transport cancelled before the guest received its deadline stop")
					return Result{}, ctx.Err()
				}
				// A finalization handoff must leave time to flush the result.
				time.Sleep(20 * time.Millisecond)
				if ctx.Err() != nil {
					t.Error("transport cancelled before final result was flushed")
				}
				c.brokerSkip.mark(alias) // final evidence must bypass stale telemetry backoff
				finished.Add(1)
				out, _ := json.Marshal(workOut{Report: "Transport report from " + alias, StopReason: "deadline", Rounds: 1, Provider: "codex", Model: "test-model", Budget: &BudgetSnapshot{RunID: c.Run.ID, LimitUSD: 1, EstimatedUSD: 0.1, RemainingUSD: 0.9}})
				return Result{Stdout: string(out)}, nil
			})
			cfg := testBudgetConfig(3)
			cfg.Policy.AgentBudgetUSD = 1
			c.Experiment.Research.Budget = &cfg.Policy
			c.Experiment.Research.Summary = SummaryPolicy{Enabled: true, Master: "first"}
			c.Experiment.Runner = RunnerSpec{Primary: ProviderSpec{Provider: "codex", Model: "test-model"}}
			c.Experiment.Verifier = Verifier{}
			c.Experiment.Limits.Deadline = "100ms"
			base := c.Client.transport
			c.Client.transport = func(ctx context.Context, args []string, d time.Duration) (Result, error) {
				if len(args) > 4 && args[1] == "exec" && args[4] == "mv" && strings.Contains(strings.Join(args, " "), "control.json.next-") {
					ctrl, _ := c.Run.LoadControl()
					if ctrl.State == runControlStop && ctrl.Reason == "deadline" {
						if _, loaded := pushed.LoadOrStore(args[2], true); !loaded {
							close(stopReceived[args[2]])
						}
					}
				}
				if slices.Contains(args, "observe") && finished.Load() == 2 {
					out, _ := json.Marshal(ObserverSnapshot{RunID: c.Run.ID, Report: "Final saved findings from " + args[2]})
					return Result{Stdout: string(out)}, nil
				}
				if slices.Contains(args, "summarize") {
					summaries.Add(1)
					if finished.Load() != 2 || ctx.Err() != nil {
						t.Errorf("summary started before finalization or with expired context: %d %v", finished.Load(), ctx.Err())
					}
					ctrl, _ := c.Run.LoadControl()
					if ctrl.Reason != "deadline" || ctrl.State != runControlStop {
						t.Errorf("wrong control during summary: %+v", ctrl)
					}
					if _, ok := ctx.Deadline(); ok || d != defaultTurnTimeout+time.Minute {
						t.Errorf("summary inherited the research deadline or lost its turn timeout: %s", d)
					}
					if scenario == "master unavailable" {
						return Result{Code: 1, Stderr: "master model unavailable"}, nil
					}
					out, _ := json.Marshal(workOut{Report: "Master compared the final findings.", Budget: &BudgetSnapshot{RunID: c.Run.ID, LimitUSD: 1, EstimatedUSD: 0.05, RemainingUSD: 0.95}})
					return Result{Stdout: string(out)}, nil
				}
				return base(ctx, args, d)
			}
			ctx := context.Background()
			if scenario == "parent deadline" {
				c.Experiment.Limits.Deadline = "1h"
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 100*time.Millisecond)
				defer cancel()
			}
			err := c.Orchestrate(ctx, "")
			if scenario != "parent deadline" && err != nil {
				t.Fatal(err)
			}
			rec, err := c.Run.LoadRecord()
			if err != nil {
				t.Fatal(err)
			}
			status := "completed"
			if scenario == "master unavailable" {
				status = "failed"
			}
			if summaries.Load() != 1 || rec.Summary == nil || rec.Summary.Status != status || rec.TerminationReason != "deadline" || !rec.Valid {
				t.Fatalf("deadline summary missing: %+v", rec.Summary)
			}
			data, err := os.ReadFile(filepath.Join(c.Run.Dir, "researchers", "summary.md"))
			if err != nil {
				t.Fatal(err)
			}
			for _, text := range []string{"Final saved findings from alpha", "Final saved findings from beta", "Research ended: deadline", "Estimated spend"} {
				if !strings.Contains(string(data), text) {
					t.Errorf("final report omitted %q", text)
				}
			}
		})
	}
}

func TestGuestDeadlineFinalizesSavedAndPartialFindings(t *testing.T) {
	for _, saved := range []bool{false, true} {
		t.Run(map[bool]string{false: "partial output", true: "saved report"}[saved], func(t *testing.T) {
			dir := t.TempDir()
			ctrl := filepath.Join(dir, "control.json")
			mustWrite(t, ctrl, `{"state":"go"}`)
			calls := 0
			out, err := runGuestRounds(ResearcherIdentity{Handle: "RESEARCHER-fixture", Alias: "fixture"}, "codex", "fixture", "u", "goal", guestRoundDeps{
				workDir: dir, controlPath: ctrl, maxRounds: 3, post: func(Message) error { return nil },
				runBrain: func(context.Context, string) (string, error) {
					calls++
					if saved {
						mustWrite(t, filepath.Join(dir, "report.md"), "Durable puffin finding")
					}
					mustWrite(t, ctrl, `{"state":"stop","reason":"deadline"}`)
					return `{"report":"Partial puffin finding"}`, context.DeadlineExceeded
				},
			})
			want := "Partial puffin finding"
			if saved {
				want = "Durable puffin finding"
			}
			if err != nil || out == nil || calls != 1 || out.StopReason != "deadline" || !strings.Contains(out.Report, want) || !strings.Contains(out.Report, "Research deadline reached") {
				t.Fatalf("deadline lost findings: %+v %v", out, err)
			}
			data, _ := os.ReadFile(filepath.Join(dir, "report.md"))
			if string(data) != out.Report {
				t.Fatal("returned report was not persisted")
			}
		})
	}
}

func TestExplicitCancellationStillSkipsMasterInference(t *testing.T) {
	c := fakeSupervisor(t, func(context.Context, string) (Result, error) { return Result{}, nil })
	rc, err := BeginRun("summary-test")
	if err != nil {
		t.Fatal(err)
	}
	c.Run = rc
	c.Run.Members = []Member{{Beam: core.Beam{Alias: "alpha", UUID: "u-alpha"}}}
	cfg := testBudgetConfig(3)
	c.Experiment.Research.Budget = &cfg.Policy
	c.Experiment.Research.Summary = SummaryPolicy{Enabled: true, Master: "first"}
	if err := c.Run.SaveRecord(RunRecord{RunID: rc.ID, Agents: 1}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.finalizeSummary(ctx, "none", "deadline"); err != nil {
		t.Fatal(err)
	}
	rec, err := rc.LoadRecord()
	if err != nil || rec.Summary == nil || rec.Summary.Status != "skipped" {
		t.Fatalf("explicit cancellation was ignored: %+v %v", rec.Summary, err)
	}
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatal("cancellation test setup")
	}
}

func TestGuestSummaryOutlivesResearchDeadlineButHonorsStop(t *testing.T) {
	for _, reason := range []string{"operator_stop", "cleanup", "new_run"} {
		t.Run(reason, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "control.json")
			mustWrite(t, path, `{"run_id":"run-summary","state":"stop","reason":"deadline","deadline":"2000-01-01T00:00:00Z"}`)
			ctx, cancel := guestSummaryContext(path, "run-summary", time.Hour)
			defer cancel()
			if end, ok := ctx.Deadline(); !ok || time.Until(end) < 59*time.Minute {
				t.Fatalf("summary limit %v %v", end, ok)
			}
			select {
			case <-ctx.Done():
				t.Fatal("expired research deadline stopped the summary")
			case <-time.After(250 * time.Millisecond):
			}
			control := `{"run_id":"run-summary","state":"stop","reason":"` + reason + `"}`
			if reason == "new_run" {
				control = `{"run_id":"run-other","state":"go"}`
			}
			if err := atomicObserverWrite(path, []byte(control)); err != nil {
				t.Fatal(err)
			}
			select {
			case <-ctx.Done():
				if !errors.Is(ctx.Err(), context.Canceled) {
					t.Fatalf("stop returned %v", ctx.Err())
				}
			case <-time.After(2 * time.Second):
				t.Fatal("stop signal did not cancel the summary")
			}
		})
	}
}

func TestClientRunWithoutTimeoutStillHonorsCancellation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tsh")
	mustWrite(t, path, "#!/bin/sh\nprintf completed\n")
	if err := os.Chmod(path, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	client := &Client{}
	result, err := client.Run(context.Background(), []string{"beams", "exec"}, noCommandTimeout)
	if err != nil || result.Stdout != "completed" {
		t.Fatalf("unbounded command failed: %+v %v", result, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := client.Run(ctx, []string{"beams", "exec"}, noCommandTimeout); !errors.Is(err, context.Canceled) {
		t.Fatalf("unbounded command ignored cancellation: %v", err)
	}
}

func TestDeadlineCannotReplaceOperatorStop(t *testing.T) {
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	rc, err := BeginRun("deadline-test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rc.SaveControl(runControlStop, "operator_stop"); err != nil {
		t.Fatal(err)
	}
	ctrl, err := rc.SaveControl(runControlStop, "deadline")
	if err != nil || ctrl.State != runControlStop || ctrl.Reason != "operator_stop" {
		t.Fatalf("deadline replaced the explicit stop: %+v %v", ctrl, err)
	}
}

func TestHoldResumePreservesCompletedRoundCap(t *testing.T) {
	var c *Supervisor
	var calls atomic.Int64
	var held sync.Once
	ready := make(chan struct{})
	c = fakeSupervisor(t, func(ctx context.Context, alias string) (Result, error) {
		held.Do(func() {
			if _, err := c.Run.SaveControl(runControlHold, "operator_hold"); err != nil {
				t.Error(err)
			}
		})
		if calls.Add(1) == 2 {
			close(ready)
		}
		out, _ := json.Marshal(workOut{Report: "Saved findings from " + alias, Rounds: 1})
		return Result{Stdout: string(out)}, nil
	})
	c.Experiment.Limits.MaxRounds = 1
	c.Experiment.Limits.Deadline = "10s"
	c.Experiment.Verifier = Verifier{}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	resumed := make(chan struct{})
	go func() {
		defer close(resumed)
		select {
		case <-ready:
		case <-ctx.Done():
			return
		}
		// Let both workers enter the supervisor's hold wait before resuming.
		time.Sleep(300 * time.Millisecond)
		if _, err := c.Run.SaveControl(runControlGo, "operator_resume"); err != nil {
			t.Error(err)
		}
	}()
	err := c.Orchestrate(ctx, "")
	<-resumed
	if err != nil {
		t.Fatal(err)
	}
	rec, err := c.Run.LoadRecord()
	if err != nil || calls.Load() != 2 || len(rec.Researchers) != 2 {
		t.Fatalf("resume repeated completed work: calls=%d record=%+v error=%v", calls.Load(), rec, err)
	}
	for _, r := range rec.Researchers {
		data, err := os.ReadFile(filepath.Join(c.Run.researcherDir(r.Alias), "report.md"))
		if err != nil || !strings.Contains(string(data), "Saved findings from "+r.Alias) || r.Rounds != 1 {
			t.Fatalf("resume lost completed findings: researcher=%+v report=%q error=%v", r, data, err)
		}
	}
}
