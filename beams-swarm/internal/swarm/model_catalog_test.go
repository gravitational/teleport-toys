package swarm

import (
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

func TestModelChoicesUseSharedAndExperimentPricing(t *testing.T) {
	root := t.TempDir()
	catalog := filepath.Join(root, "experiments")
	mustWrite(t, filepath.Join(root, budgetEstimateFile), `models:
  codex/z-model: {input_usd_per_million: 2, output_usd_per_million: 10}
  codex/a-model: {input_usd_per_million: 2, output_usd_per_million: 10}
  claude/shared-model: {input_usd_per_million: 3, output_usd_per_million: 15}
`)
	mustWrite(t, filepath.Join(catalog, "custom.yaml"), `id: custom
runner:
  primary: {provider: claude, model: custom-model}
research:
  budget:
    agent_budget_usd: 5
    models:
      claude/custom-model: {input_usd_per_million: 3, output_usd_per_million: 15}
`)
	mustWrite(t, filepath.Join(catalog, "direct.yaml"), "id: direct\n")
	for _, name := range []string{"", "direct"} {
		choices, err := experimentModelChoices(catalog, name)
		want := map[string][]string{"codex": {"a-model", "z-model"}, "claude": {"shared-model"}}
		if err != nil || !reflect.DeepEqual(choices, want) {
			t.Fatalf("shared choices: %v %v", choices, err)
		}
	}
	choices, err := experimentModelChoices(catalog, "custom")
	if err != nil || !reflect.DeepEqual(choices, map[string][]string{"claude": {"custom-model"}, "codex": {}}) {
		t.Fatalf("experiment choices: %v %v", choices, err)
	}
}

func TestDashboardModelChoicesExposeIDsWithoutRates(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	mustWrite(t, budgetEstimateFile, pricingRates)
	mustWrite(t, filepath.Join(experimentsDir, "direct.yaml"), "id: direct\n")
	w := httptest.NewRecorder()
	DashboardHandler(&RunStore{root: t.TempDir()}).ServeHTTP(w, httptest.NewRequest("GET", "/api/models", nil))
	var choices modelCatalog
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &choices) != nil || !reflect.DeepEqual(choices.BudgetModels, map[string][]string{"codex": {"test-model"}, "claude": {}}) || !slices.Contains(choices.Models["claude"], "claude-opus-5[1m]") || !slices.Contains(choices.Models["codex"], "test-model") {
		t.Fatalf("model choices API: %d %s", w.Code, w.Body.String())
	}
}

func TestModelCatalogWithoutPricingStillOffersUnbudgetedChoices(t *testing.T) {
	choices := experimentModelCatalog(filepath.Join(t.TempDir(), "experiments"), "")
	if choices.BudgetError == "" || len(choices.BudgetModels["claude"]) != 0 || !slices.Contains(choices.Models["claude"], "claude-sonnet-5") || !slices.Contains(choices.Models["claude"], "claude-opus-4-6[1m]") {
		t.Fatalf("missing prices must not prevent direct model selection: %+v", choices)
	}
}

func TestModelCatalogSeparatesSuggestedModelsFromBudgetEstimates(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, budgetEstimateFile), `models:
  claude/claude-opus-4-6: {input_usd_per_million: 5.5, output_usd_per_million: 27.5}
  claude/claude-sonnet-4-6: {input_usd_per_million: 3.3, output_usd_per_million: 16.5}
`)
	choices := experimentModelCatalog(filepath.Join(root, "experiments"), "")
	if choices.BudgetError != "" || !slices.Contains(choices.Models["claude"], "claude-opus-4-6") || !slices.Contains(choices.BudgetModels["claude"], "claude-opus-4-6") || !slices.Contains(choices.BudgetModels["claude"], "claude-opus-4-6[1m]") || slices.Contains(choices.BudgetModels["claude"], "claude-opus-5[1m]") || choices.BudgetModels["claude"][0] != "claude-sonnet-4-6" || len(choices.BudgetModels["codex"]) != 0 {
		t.Fatalf("suggested and priced model choices: %+v", choices)
	}
	for _, model := range []string{"openai.gpt-5.6-sol", "openai.gpt-5.6-terra", "openai.gpt-5.6-luna", "openai.gpt-5.5", "openai.gpt-5.4"} {
		if !slices.Contains(choices.Models["codex"], model) {
			t.Fatalf("Codex Beam model %q missing from suggested choices", model)
		}
	}
}
