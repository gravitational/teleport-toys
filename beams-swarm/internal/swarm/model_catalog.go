package swarm

import (
	"path/filepath"
	"sort"
	"strings"
)

type modelCatalog struct {
	Models       map[string][]string `json:"models"`
	BudgetModels map[string][]string `json:"budget_models"`
	BudgetError  string              `json:"budget_error,omitempty"`
}

func experimentModelCatalog(catalog, name string) modelCatalog {
	// Suggested IDs include Claude settings and Codex model/list on Beams.
	// This is not a live availability check; clusters may configure other models.
	models := map[string][]string{
		"claude": {"claude-sonnet-5", "claude-opus-5[1m]", "claude-opus-4-6[1m]"},
		"codex":  {"openai.gpt-5.6-sol", "openai.gpt-5.6-terra", "openai.gpt-5.6-luna", "openai.gpt-5.5", "openai.gpt-5.4"},
	}
	priced, err := experimentModelChoices(catalog, name)
	result := modelCatalog{Models: models, BudgetModels: priced}
	if err != nil {
		result.BudgetModels = map[string][]string{"claude": {}, "codex": {}}
		result.BudgetError = "Could not load model price estimates."
		return result
	}
	for provider, ids := range priced {
		for _, id := range ids {
			found := false
			for _, choice := range models[provider] {
				found = found || choice == id
			}
			if !found {
				models[provider] = append(models[provider], id)
			}
		}
	}
	return result
}

// Model choices come from the same prices used to validate a budget. Existing
// experiments may use their own inline rates or a different pricing file.
func experimentModelChoices(catalog, name string) (map[string][]string, error) {
	var policy *BudgetPolicy
	if name != "" {
		path, err := experimentFile(catalog, name)
		if err != nil {
			return nil, err
		}
		ch, err := LoadExperiment(path)
		if err != nil {
			return nil, err
		}
		policy = ch.Research.Budget
	}
	if policy == nil {
		ch := Experiment{Research: Research{Budget: &BudgetPolicy{AgentBudgetUSD: 1, PricingFile: "../" + budgetEstimateFile}}}
		if err := ch.resolveBudgetPricing(filepath.Join(catalog, "new.yaml")); err != nil {
			return nil, err
		}
		if err := ch.validateBudget(); err != nil {
			return nil, err
		}
		policy = ch.Research.Budget
	}
	choices := map[string][]string{"claude": {}, "codex": {}}
	for key := range policy.Models {
		provider, model, _ := strings.Cut(key, "/")
		choices[provider] = append(choices[provider], model)
	}
	for _, model := range []string{"claude-opus-5[1m]", "claude-opus-4-6[1m]"} {
		if _, explicit := policy.Models["claude/"+model]; !explicit {
			if _, ok := budgetModelPricing(*policy, "claude", model); ok {
				choices["claude"] = append(choices["claude"], model)
			}
		}
	}
	for provider := range choices {
		sort.Strings(choices[provider])
		// Retain the existing automatic budget selection when Sonnet is priced.
		if provider == "claude" {
			for i, model := range choices[provider] {
				if model == "claude-sonnet-4-6" {
					choices[provider] = append([]string{model}, append(choices[provider][:i], choices[provider][i+1:]...)...)
					break
				}
			}
		}
	}
	return choices, nil
}
