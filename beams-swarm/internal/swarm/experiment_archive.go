package swarm

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// Keep pricing references and the optional dashboard price defaults usable on
// controller Beams without copying unrelated repository files.
func archiveExperimentCatalog(catalog, dest string) error {
	root, err := filepath.Abs(filepath.Dir(catalog))
	if err != nil {
		return err
	}
	stage, err := os.MkdirTemp("", "swarm-experiment-catalog-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	if err := copyTree(catalog, filepath.Join(stage, filepath.Base(catalog))); err != nil {
		return err
	}
	// The UI can enable the first budget after deployment, even if all current
	// experiments use direct inference. A catalog without rates remains valid.
	defaultRates := filepath.Join(root, budgetEstimateFile)
	if _, err := os.Stat(defaultRates); err == nil {
		if err := copyFile(defaultRates, filepath.Join(stage, budgetEstimateFile)); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	err = filepath.WalkDir(catalog, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		// Only catalog definitions: top-level YAML and directory experiment.yaml.
		if filepath.Dir(path) != filepath.Clean(catalog) && entry.Name() != "experiment.yaml" {
			return nil
		}
		if !strings.HasSuffix(path, ".yaml") && !strings.HasSuffix(path, ".yml") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var ch Experiment
		if err := yaml.Unmarshal(data, &ch); err != nil {
			return fmt.Errorf("parse experiment %s: %w", path, err)
		}
		p := ch.Research.Budget
		if p == nil || p.PricingFile == "" {
			return nil
		}
		ref := strings.TrimSpace(p.PricingFile)
		src, err := filepath.Abs(budgetPricingPath(path, ref))
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, src)
		if err != nil || !filepath.IsLocal(rel) || filepath.IsAbs(ref) {
			return fmt.Errorf("experiment %s: controller pricing_file must be relative and inside %s", path, root)
		}
		out := filepath.Join(stage, rel)
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
			return err
		}
		if err := copyFile(src, out); err != nil {
			return fmt.Errorf("copy pricing_file for %s: %w", path, err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return tarGzDir(stage, dest, ".")
}
