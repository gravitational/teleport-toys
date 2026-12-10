package swarm

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestObserverRequiresFullVerifierSuccess(t *testing.T) {
	rc := regressionRun(t)
	experiment, err := json.Marshal(Experiment{Verifier: Verifier{Mode: "all", RequireIndependent: true}, Completion: Completion{Confirmations: 1}})
	if err != nil {
		t.Fatal(err)
	}
	store, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, verdict, terminated string
		solved, want              bool
	}{
		{name: "independent count without guest scope"},
		{name: "live full predicate", solved: true, want: true},
		{name: "finished failure", verdict: "fail", terminated: time.Now().UTC().Format(time.RFC3339), solved: true},
		{name: "finished success", verdict: "pass", terminated: time.Now().UTC().Format(time.RFC3339), want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := RunRecord{RunID: rc.ID, Confirmations: 1, Experiment: experiment, Verdict: tc.verdict, TerminatedAt: tc.terminated}
			if err := rc.SaveRecord(rec); err != nil {
				t.Fatal(err)
			}
			if _, err := rc.writeControl(RunControl{State: runControlGo, Solved: tc.solved}); err != nil {
				t.Fatal(err)
			}
			view, err := store.View(rc.ID)
			if err != nil {
				t.Fatal(err)
			}
			if view.Verifier.Reached != tc.want || view.Overview.Reached != tc.want {
				t.Fatalf("verifier=%+v overview=%+v", view.Verifier, view.Overview)
			}
		})
	}
}

func TestSuiteUnknownTrialUsageMakesTotalsPartial(t *testing.T) {
	rows := SummarizeSuite(SuiteResult{Trials: []SuiteTrial{
		{VariantID: "local", Valid: true, CostUSD: 2, Usage: Usage{Attempts: 1, CostedAttempts: 1, ReportedAttempts: 1, Reported: true, CostUSD: 2, TotalTokens: 12}},
		{VariantID: "local", InvalidReason: "lost_accounting"},
	}})
	text := FormatSuiteSummary(rows)
	for _, want := range []string{"$2.00 (partial)", "complete cost metadata: 1/2 trials", "complete token metadata: 1/2 trials", "lost_accounting"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in %s", want, text)
		}
	}
	legacy := FormatSuiteSummary(SummarizeSuite(SuiteResult{Trials: []SuiteTrial{{VariantID: "legacy", CostUSD: 3}}}))
	if !strings.Contains(legacy, "$3.00 (partial)") {
		t.Fatalf("legacy cost discarded: %s", legacy)
	}
}

func TestSuiteSavePublishesWholeSnapshots(t *testing.T) {
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	result := SuiteResult{SuiteID: "local", Trials: []SuiteTrial{{VariantID: "local", TrialID: "first"}}}
	path, err := SaveSuiteResult(result)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				if _, err := SaveSuiteResult(result); err != nil {
					t.Error(err)
				}
				got, err := LoadSuiteResult("local")
				if err != nil || len(got.Trials) != 1 || got.Trials[0].TrialID != "first" || got.Finished != "" {
					t.Errorf("incomplete snapshot: %+v %v", got, err)
				}
			}
		}()
	}
	wg.Wait()
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	bad := SuiteResult{SuiteID: "local", Trials: []SuiteTrial{{CostUSD: math.NaN()}}}
	if _, err := SaveSuiteResult(bad); err == nil {
		t.Fatal("invalid evidence accepted")
	}
	after, err := os.ReadFile(path)
	if err != nil || string(before) != string(after) {
		t.Fatalf("failed save changed previous evidence: %v", err)
	}
	temps, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".suite-*"))
	if err != nil || len(temps) != 0 {
		t.Fatalf("temporary evidence files remain: %v %v", temps, err)
	}
}
