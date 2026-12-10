package swarm

import (
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDashboardBudgetViewsIncludeConfiguredAndRecordedAllowances(t *testing.T) {
	root, catalog := t.TempDir(), t.TempDir()
	definition := `id: puffin
research:
  budget:
    agent_budget_usd: 5
    models:
      codex/gpt-5.4:
        input_usd_per_million: 2.5
        output_usd_per_million: 15
  summary:
    enabled: true
    timeout: 1ns # legacy field is ignored
runner:
  env:
    SECRET: never-publish
limits:
  agents: 2
`
	mustWrite(t, filepath.Join(catalog, "puffin.yaml"), definition)
	store := &RunStore{root: root}
	catalogView := store.workspaceAt(catalog, time.Now())
	if len(catalogView.Experiments) != 1 {
		t.Fatalf("catalog: %+v", catalogView)
	}
	detail, err := experimentDetail(catalog, "puffin")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []struct {
		Budget  *BudgetPolicyView
		Summary *SummaryPolicy
	}{
		{catalogView.Experiments[0].Budget, catalogView.Experiments[0].FinalSummary},
		{detail.Research.Budget, detail.Research.FinalSummary},
	} {
		if v.Budget == nil || v.Budget.AgentBudgetUSD != 5 {
			t.Fatalf("configured budget: %+v", v.Budget)
		}
		if v.Summary == nil || v.Summary.Master != "first" {
			t.Fatalf("summary policy: %+v", v.Summary)
		}
	}
	data, _ := json.Marshal(detail)
	if strings.Contains(string(data), "never-publish") || strings.Contains(string(data), "input_usd_per_million") || strings.Contains(string(data), "timeout") {
		t.Fatalf("published execution configuration: %s", data)
	}
	const id = "run-0123456789abcdef"
	mustWrite(t, filepath.Join(root, "runs", id, "run.json"), `{"run_id":"`+id+`","experiment_id":"puffin","terminated_at":"2026-10-05T10:00:00Z","termination_reason":"budget_almost_reached","budget":{"limit_usd":12,"estimated_usd":9.5,"remaining_usd":2.5,"observed_beams":2,"total_beams":2}}`)
	rr := httptest.NewRecorder()
	DashboardHandler(store).ServeHTTP(rr, httptest.NewRequest("GET", "/api/runs", nil))
	var history []RunSummary
	if rr.Code != 200 || json.Unmarshal(rr.Body.Bytes(), &history) != nil || len(history) != 1 || history[0].Budget == nil || history[0].Budget.EstimatedUSD != 9.5 {
		t.Fatalf("history missing recorded budget: %d %s", rr.Code, rr.Body.String())
	}
	// A budget-only snapshot must still be exposed before any usage is recorded.
	ex := experimentViewOf(experimentSnap{Research: Research{Budget: &BudgetPolicy{AgentBudgetUSD: 5}}}, RunRecord{})
	if ex == nil || ex.Budget == nil || ex.Budget.AgentBudgetUSD != 5 {
		t.Fatal("budget-only experiment omitted")
	}
}
