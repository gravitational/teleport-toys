package swarm

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const pricingExperiment = `id: priced
goal: Research a puffin photograph.
research:
  budget:
    agent_budget_usd: 5
    pricing_file: ../budget-estimate.yaml
runner:
  primary:
    provider: codex
    model: test-model
limits:
  agents: 2
  deadline: 3m
`

const pricingRates = `models:
  codex/test-model:
    input_usd_per_million: 2
    output_usd_per_million: 10
    cache_read_usd_per_million: 0.5
    cache_write_usd_per_million: 3
`

func TestSharedPricingResolvesRelativeToExperimentAndFreezesRunRates(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "experiments", "priced.yaml")
	rates := filepath.Join(root, "budget-estimate.yaml")
	mustWrite(t, path, pricingExperiment)
	mustWrite(t, rates, pricingRates)
	// The caller's working directory does not determine the reference's meaning.
	t.Chdir(t.TempDir())
	ch, err := LoadExperiment(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := ch.Research.Budget.Models["codex/test-model"]; got != (ModelPricing{InputUSD: 2, OutputUSD: 10, CacheReadUSD: 0.5, CacheWriteUSD: 3}) {
		t.Fatalf("rates were not loaded: %+v", got)
	}
	blob, hash, err := ch.canonical()
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, rates, strings.Replace(pricingRates, "input_usd_per_million: 2", "input_usd_per_million: 4", 1))
	later, err := LoadExperiment(path)
	if err != nil {
		t.Fatal(err)
	}
	_, nextHash, err := later.canonical()
	if err != nil || hash == nextHash {
		t.Fatalf("changed rates did not change the snapshot hash: %v", err)
	}
	if err := os.Remove(rates); err != nil {
		t.Fatal(err)
	}
	var saved Experiment
	if err := json.Unmarshal(blob, &saved); err != nil {
		t.Fatal(err)
	}
	if err := saved.validate(); err != nil {
		t.Fatalf("saved run depended on the deleted pricing file: %v", err)
	}
	if !reflect.DeepEqual(saved.Research.Budget.Models, ch.Research.Budget.Models) || saved.Research.Budget.Models["codex/test-model"].InputUSD != 2 {
		t.Fatal("saved run rates changed")
	}
}

func TestSharedPricingRejectsInvalidConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name, body, rates, want string
	}{
		{"missing", pricingExperiment, "", "read research.budget.pricing_file"},
		{"empty", pricingExperiment, "models: {}", "requires model pricing entries"},
		{"malformed", pricingExperiment, "models: [", "parse research.budget.pricing_file"},
		{"unknown field", pricingExperiment, pricingRates + "typo: 42\n", "field typo"},
		{"unknown rate", pricingExperiment, pricingRates + "    input_usd_per_milion: 4\n", "field input_usd_per_milion"},
		{"multiple documents", pricingExperiment, pricingRates + "---\nmodels: {}\n", "one YAML document"},
		{"unpriced model", pricingExperiment, strings.ReplaceAll(pricingRates, "test-model", "other-model"), "matching research.budget.models pricing"},
		{"invalid rate", pricingExperiment, strings.Replace(pricingRates, "input_usd_per_million: 2", "input_usd_per_million: -2", 1), "requires positive input/output"},
		{"both sources", strings.Replace(pricingExperiment, "    pricing_file:", "    models:\n      codex/test-model: {input_usd_per_million: 2, output_usd_per_million: 10}\n    pricing_file:", 1), pricingRates, "not both"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "experiments", "priced.yaml")
			mustWrite(t, path, tc.body)
			if tc.rates != "" {
				mustWrite(t, filepath.Join(root, "budget-estimate.yaml"), tc.rates)
			}
			if _, err := LoadExperiment(path); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %q, got %v", tc.want, err)
			}
		})
	}
}

func TestControllerCatalogArchiveIncludesPricingWithoutUnrelatedFiles(t *testing.T) {
	root := t.TempDir()
	catalog := filepath.Join(root, "experiments")
	mustWrite(t, filepath.Join(catalog, "priced.yaml"), pricingExperiment)
	mustWrite(t, filepath.Join(root, "budget-estimate.yaml"), pricingRates)
	mustWrite(t, filepath.Join(root, "unrelated-private-file.txt"), "do not deploy")
	bundle := strings.ReplaceAll(pricingExperiment, "id: priced", "id: bundle")
	bundle = strings.ReplaceAll(bundle, "../budget-estimate.yaml", "../../budget-estimate.yaml")
	mustWrite(t, filepath.Join(catalog, "bundle", "experiment.yaml"), bundle)
	archive := filepath.Join(t.TempDir(), "experiments.tar.gz")
	if err := archiveExperimentCatalog(catalog, archive); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	deployed := t.TempDir()
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if !filepath.IsLocal(h.Name) || strings.Contains(h.Name, "unrelated-private") {
			t.Fatalf("unexpected archive entry: %q", h.Name)
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		mustWrite(t, filepath.Join(deployed, h.Name), string(data))
	}
	for _, name := range []string{"priced.yaml", "bundle/experiment.yaml"} {
		if _, err := LoadExperiment(filepath.Join(deployed, "experiments", name)); err != nil {
			t.Fatalf("deployed %s lost its pricing: %v", name, err)
		}
	}
	// References outside the deployment root must fail rather than silently
	// producing a controller catalog with unavailable or differently resolved rates.
	mustWrite(t, filepath.Join(catalog, "priced.yaml"), strings.ReplaceAll(pricingExperiment, "../budget-estimate.yaml", "../../outside.yaml"))
	if err := archiveExperimentCatalog(catalog, archive); err == nil || !strings.Contains(err.Error(), "inside") {
		t.Fatalf("accepted pricing outside the deployment root: %v", err)
	}
}

func TestUnbudgetedControllerCatalogPreservesOptionalDashboardPricing(t *testing.T) {
	for _, ratesPresent := range []bool{false, true} {
		root := t.TempDir()
		catalog := filepath.Join(root, "experiments")
		mustWrite(t, filepath.Join(catalog, "direct.yaml"), "id: direct\ngoal: Research puffins\n")
		if ratesPresent {
			mustWrite(t, filepath.Join(root, budgetEstimateFile), pricingRates)
		}
		archive := filepath.Join(t.TempDir(), "catalog.tar.gz")
		if err := archiveExperimentCatalog(catalog, archive); err != nil {
			t.Fatal(err)
		}
		f, err := os.Open(archive)
		if err != nil {
			t.Fatal(err)
		}
		gz, err := gzip.NewReader(f)
		if err != nil {
			f.Close()
			t.Fatal(err)
		}
		found := false
		tr := tar.NewReader(gz)
		for {
			header, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			if header.Name == budgetEstimateFile {
				data, err := io.ReadAll(tr)
				if err != nil || string(data) != pricingRates {
					t.Fatalf("dashboard rates changed: %s %v", data, err)
				}
				found = true
			}
		}
		gz.Close()
		f.Close()
		if found != ratesPresent {
			t.Fatalf("optional dashboard pricing missing: present=%v found=%v", ratesPresent, found)
		}
	}
}
