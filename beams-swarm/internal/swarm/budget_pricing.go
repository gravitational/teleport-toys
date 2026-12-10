package swarm

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

const budgetEstimateFile = "budget-estimate.yaml"

func budgetPricingPath(experimentPath, ref string) string {
	if filepath.IsAbs(ref) {
		return filepath.Clean(ref)
	}
	return filepath.Join(filepath.Dir(experimentPath), ref)
}

// Resolve rates only when loading an operator's YAML definition. Run snapshots
// and guest policies carry the resolved rates, so they never read a pricing file.
func (ch *Experiment) resolveBudgetPricing(experimentPath string) error {
	p := ch.Research.Budget
	if p == nil || p.PricingFile == "" {
		return nil
	}
	if len(p.Models) > 0 {
		return fmt.Errorf("research.budget: use pricing_file or inline models, not both")
	}
	ref := strings.TrimSpace(p.PricingFile)
	if ref == "" {
		return fmt.Errorf("research.budget.pricing_file must name a YAML file")
	}
	data, err := os.ReadFile(budgetPricingPath(experimentPath, ref))
	if err != nil {
		return fmt.Errorf("read research.budget.pricing_file %q: %w", ref, err)
	}
	var pricing struct {
		Models map[string]ModelPricing `yaml:"models"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&pricing); err != nil {
		return fmt.Errorf("parse research.budget.pricing_file %q: %w", ref, err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("research.budget.pricing_file %q must contain one YAML document", ref)
	}
	if len(pricing.Models) == 0 {
		return fmt.Errorf("research.budget.pricing_file %q requires model pricing entries", ref)
	}
	p.PricingFile = ref
	p.Models = pricing.Models
	return nil
}
