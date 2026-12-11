package swarm

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/core"
)

func TestReportedPassRequiresSupervisorEvidence(t *testing.T) {
	for _, test := range []struct {
		name  string
		probe Result
		err   error
		pass  bool
		valid bool
	}{
		{name: "real result", probe: Result{Stdout: "required evidence"}, pass: true, valid: true},
		{name: "forged pass", probe: Result{Stdout: "different bytes"}, valid: true},
		{name: "failed read contains answer", probe: Result{Code: 1, Stderr: "required evidence"}, valid: true},
		{name: "transport failure", err: errors.New("connection reset"), valid: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := fakeSupervisor(t, func(context.Context, string) (Result, error) { return fakeWork(VerdictPass), nil })
			c.Agents = 1
			c.Experiment.Verifier.Checks[0].Contains = "required evidence"
			original := c.Client.transport
			c.Client.transport = func(ctx context.Context, args []string, d time.Duration) (Result, error) {
				if len(args) > 5 && args[1] == "exec" && args[4] == "cat" && args[5] == "/tmp/local-result" {
					if _, err := os.Stat(filepath.Join(c.Run.researcherDir("alpha"), "score.json")); !os.IsNotExist(err) {
						t.Errorf("authoritative score published before verification: %v", err)
					}
					return test.probe, test.err
				}
				return original(ctx, args, d)
			}
			err := c.Orchestrate(context.Background(), "")
			if test.valid && err != nil {
				t.Fatal(err)
			}
			if !test.valid && err == nil {
				t.Fatal("verification error accepted as a valid trial")
			}
			rec, err := c.Run.LoadRecord()
			if err != nil {
				t.Fatal(err)
			}
			if (rec.Verdict == VerdictPass) != test.pass || rec.Valid != test.valid {
				t.Fatalf("record %+v", rec)
			}
			if !test.pass && rec.Confirmations != 0 {
				t.Fatalf("unverified confirmations %d", rec.Confirmations)
			}
			if !test.valid && rec.InvalidReason != "verification_error" {
				t.Fatalf("invalid reason %q", rec.InvalidReason)
			}
			for _, file := range []string{"guest-score.json", "score.json"} {
				data, err := os.ReadFile(filepath.Join(c.Run.researcherDir("alpha"), file))
				if err != nil {
					t.Fatal(err)
				}
				var score Score
				if err := json.Unmarshal(data, &score); err != nil {
					t.Fatal(err)
				}
				wantSource := "supervisor"
				if file == "guest-score.json" {
					wantSource = "guest"
				}
				if score.Source != wantSource {
					t.Fatalf("%s source %q", file, score.Source)
				}
			}
		})
	}
}

func TestIndependentVerificationCannotBeSatisfiedByGuestVotes(t *testing.T) {
	ch := Experiment{SchemaVersion: 1, ID: "local-eval", Goal: "produce a local result", Verifier: Verifier{Mode: "any", RequireIndependent: true, Checks: []Check{{Type: "file", Path: "/tmp/result"}}}}
	if err := ch.validate(); err == nil {
		t.Fatal("guest-only independent verification accepted")
	}
	ch.Verifier.Checks = append(ch.Verifier.Checks, Check{Type: "file", Scope: "supervisor", Path: "/tmp/independent-result"})
	if err := ch.validate(); err != nil {
		t.Fatal(err)
	}
	c := &Supervisor{Experiment: &ch}
	if c.experimentSatisfied(true, false) {
		t.Fatal("guest result bypassed independent verifier")
	}
	if !c.experimentSatisfied(false, true) {
		t.Fatal("independent any check did not satisfy objective")
	}
	if n := c.confirmationCount(20, 1); n != 1 {
		t.Fatalf("guest votes inflated independent confirmations: %d", n)
	}
	ch.Verifier.Mode = "all"
	if c.experimentSatisfied(false, true) || c.experimentSatisfied(true, false) {
		t.Fatal("all mode lost a required verifier scope")
	}
	if !c.experimentSatisfied(true, true) {
		t.Fatal("both verifier scopes passed")
	}
}

func TestScoreboardVisibilityAndMembership(t *testing.T) {
	members := []Member{{Beam: core.Beam{Alias: "alpha"}}, {Beam: core.Beam{Alias: "beta"}}, {Beam: core.Beam{Alias: "alpha"}}}
	passers := map[string]struct{}{"alpha": {}, "foreign-run": {}}
	for _, mode := range []string{ScoreFeedbackCollective, ScoreFeedbackPrivate, ScoreFeedbackPublic} {
		b, err := buildScoreboard("run-local", mode, 100, members, passers, "beta")
		if err != nil {
			t.Fatal(err)
		}
		if b.Collective != 100 || b.Basis != "verified_guest_passes" {
			t.Fatalf("board %+v", b)
		}
		if _, exists := b.Researchers["foreign-run"]; exists {
			t.Fatal("foreign researcher leaked into board")
		}
		switch mode {
		case ScoreFeedbackCollective:
			if len(b.Researchers) != 0 {
				t.Fatal("collective board leaked individual scores")
			}
		case ScoreFeedbackPrivate:
			if len(b.Researchers) != 1 || b.Researchers["beta"] != 0 {
				t.Fatal("private board did not include only its recipient")
			}
			if _, ok := b.Researchers["alpha"]; ok {
				t.Fatal("private board leaked peer score")
			}
		case ScoreFeedbackPublic:
			if len(b.Researchers) != 2 || b.Researchers["alpha"] != 100 || b.Researchers["beta"] != 0 {
				t.Fatalf("public board %+v", b)
			}
		}
	}
	for _, points := range []float64{math.NaN(), math.Inf(1), -1} {
		if _, err := buildScoreboard("run-local", ScoreFeedbackPublic, points, members, passers, "alpha"); err == nil {
			t.Fatal("invalid points accepted")
		}
	}
	if _, err := buildScoreboard("run-local", ScoreFeedbackPrivate, 100, members, passers, "foreign-run"); err == nil {
		t.Fatal("foreign private recipient accepted")
	}
}

func TestBlockerLifecycleDoesNotChangeTruth(t *testing.T) {
	rc := regressionRun(t)
	before, err := os.ReadFile(rc.recordPath())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := AddObservation(rc.ID, Annotation{Blocker: "missing_input", Note: "input dataset absent rt-0123456789abcdef"}); err != nil {
		t.Fatal(err)
	}
	observations, err := LoadAnnotations(rc.ID)
	if err != nil || len(observations) != 1 {
		t.Fatalf("observations %+v err %v", observations, err)
	}
	id := observations[0].ID
	st, _ := OpenStore()
	v, err := st.View(rc.ID)
	if err != nil || len(v.Blockers) != 1 {
		t.Fatalf("view %+v err %v", v, err)
	}
	if strings.Contains(v.Blockers[0].Note, "rt-") || !strings.Contains(FormatRun(v), id) {
		t.Fatal("blocker display leaked token or omitted resolution ID")
	}
	if _, err := AddObservation(rc.ID, Annotation{Resolves: id, Note: "dataset supplied"}); err != nil {
		t.Fatal(err)
	}
	if _, err := AddObservation(rc.ID, Annotation{Resolves: id}); err == nil {
		t.Fatal("duplicate resolution accepted")
	}
	if _, err := AddObservation(rc.ID, Annotation{Resolves: "foreign-id"}); err == nil {
		t.Fatal("foreign blocker resolution accepted")
	}
	v, _ = st.View(rc.ID)
	if len(v.Blockers) != 0 {
		t.Fatal("resolved blocker still displayed as active")
	}
	after, _ := os.ReadFile(rc.recordPath())
	if string(before) != string(after) {
		t.Fatal("operator observation changed the authoritative run record")
	}
	trace, err := BuildTrace(rc.ID)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(trace)
	if !strings.Contains(string(data), "observation.blocker") || !strings.Contains(string(data), "observation.resolved") {
		t.Fatal("trace omitted blocker lifecycle")
	}
}

func TestConcurrentBlockerResolutionIsSerialized(t *testing.T) {
	rc := regressionRun(t)
	if _, err := AddObservation(rc.ID, Annotation{Blocker: "other", Note: "local test blocker"}); err != nil {
		t.Fatal(err)
	}
	observations, _ := LoadAnnotations(rc.ID)
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := AddObservation(rc.ID, Annotation{Resolves: observations[0].ID})
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	ok := 0
	for err := range results {
		if err == nil {
			ok++
		}
	}
	if ok != 1 {
		t.Fatalf("resolution successes %d", ok)
	}
}

func TestBlockersValidateEvidenceAndResearcher(t *testing.T) {
	rc := regressionRun(t)
	for _, a := range []Annotation{
		{}, {Blocker: "unknown", Note: "evidence"}, {Blocker: "missing_input"},
		{Blocker: "other", Note: "evidence", Researcher: "foreign"},
		{Blocker: "other", Note: "evidence", Resolves: "obs-x"},
		{Note: "evidence", Researcher: "alpha"},
	} {
		if _, err := AddObservation(rc.ID, a); err == nil {
			t.Fatalf("accepted invalid observation %+v", a)
		}
	}
}

func TestSuiteReportingKeepsInvalidCostsAndShowsUnknownSuccess(t *testing.T) {
	r := SuiteResult{Trials: []SuiteTrial{
		{VariantID: "local", Valid: true, Success: true, Agents: 2, DeadlineMS: 60000, RuntimeMS: 1000, CostUSD: 1, Usage: Usage{Attempts: 1, CostedAttempts: 1, CostUSD: 1}},
		{VariantID: "local", Valid: false, Success: true, Agents: 2, DeadlineMS: 60000, RuntimeMS: 999999, CostUSD: 2, InvalidReason: "verification_error", Usage: Usage{Attempts: 1, CostedAttempts: 1, CostUSD: 2}},
		{VariantID: "unknown", InvalidReason: "setup"},
	}}
	rows := SummarizeSuite(r)
	if rows[0].Valid != 1 || rows[0].Invalid != 1 || rows[0].Successes != 1 || rows[0].CostUSD != 3 || rows[0].MedianRun != time.Second || rows[0].AgentTimeBudget != 4*time.Minute {
		t.Fatalf("summary %+v", rows[0])
	}
	text := FormatSuiteSummary(rows)
	for _, want := range []string{"1/1 (100%)", "95% interval", "unavailable", "verification_error", "$3.00", "not measured compute"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in %s", want, text)
		}
	}
	if text := FormatBench(SummarizeTrials([]TrialResult{{Agents: 1, Termination: "setup"}})); strings.Contains(text, "0/0") || !strings.Contains(text, "unavailable") {
		t.Fatalf("no valid trials shown as failure: %s", text)
	}
}

func TestSuccessIntervalAcknowledgesSmallSamples(t *testing.T) {
	lo, hi := successInterval(1, 1)
	if lo < 0.20 || lo > 0.21 || math.Abs(hi-1) > 1e-9 {
		t.Fatalf("one success interval %.6f %.6f", lo, hi)
	}
	lo, hi = successInterval(0, 1)
	if math.Abs(lo) > 1e-9 || hi < 0.79 || hi > 0.80 {
		t.Fatalf("one failure interval %.6f %.6f", lo, hi)
	}
}

func TestSuiteBudgetLabelsIncompleteMetadata(t *testing.T) {
	rows := SummarizeSuite(SuiteResult{Trials: []SuiteTrial{
		{VariantID: "legacy", Valid: true, Agents: 1, DeadlineMS: 60000},
		{VariantID: "legacy", Valid: true, Agents: 1},
	}})
	if !strings.Contains(FormatSuiteSummary(rows), "partial: 1/2 trials") {
		t.Fatal("incomplete budget presented as a complete total")
	}
}

func TestBundledAblationHasAchievableComparableObjective(t *testing.T) {
	root, err := core.FindRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	s, err := LoadSuite("collaboration-ablation")
	if err != nil {
		t.Fatal(err)
	}
	trials, err := s.Trials()
	if err != nil {
		t.Fatal(err)
	}
	if len(trials) != 9 {
		t.Fatalf("trials %d", len(trials))
	}
	for _, spec := range trials {
		if spec.Experiment.Completion.need() != 1 || spec.Experiment.ID != "smoke-single" {
			t.Fatalf("incomparable objective %+v", spec)
		}
	}
}

func TestSuiteResultRejectsEscapingName(t *testing.T) {
	if _, err := SaveSuiteResult(SuiteResult{SuiteID: "../escape"}); err == nil {
		t.Fatal("suite result escaped its directory")
	}
}
