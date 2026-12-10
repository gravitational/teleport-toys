package swarm

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

var experimentEditMu sync.Mutex
var errExperimentChanged = errors.New("This experiment changed since you opened it. Close the editor and reopen it before saving.")

// ExperimentUpdate changes only form fields. Omitted fields and the rest of the
// YAML document (including pricing, fixtures, checks and comments) stay intact.
type ExperimentUpdate struct {
	Revision      string            `json:"revision"`
	Goal          *string           `json:"goal,omitempty"`
	Agents        *int              `json:"agents,omitempty"`
	Deadline      *string           `json:"deadline,omitempty"`
	TurnTimeout   *string           `json:"turn_timeout,omitempty"`
	MaxRounds     *int              `json:"max_rounds,omitempty"`
	Primary       *RunnerUpdate     `json:"primary,omitempty"`
	Fallback      *[]RunnerUpdate   `json:"fallback,omitempty"`
	Budget        *BudgetPolicyView `json:"budget,omitempty"`
	BudgetEnabled *bool             `json:"budget_enabled,omitempty"`
	Summary       *SummaryPolicy    `json:"summary,omitempty"`
	LiveSummary   *bool             `json:"live_summary,omitempty"`
}
type RunnerUpdate struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

func updateExperimentHandler(w http.ResponseWriter, r *http.Request) {
	if !dashboardWrite(w, r) {
		return
	}
	var d ExperimentUpdate
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		http.Error(w, "invalid experiment update: "+err.Error(), http.StatusBadRequest)
		return
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		http.Error(w, "invalid experiment update", http.StatusBadRequest)
		return
	}
	if err := updateExperiment(experimentsDir, r.PathValue("name"), d); err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, errNoExperiment) {
			status = http.StatusNotFound
		}
		if errors.Is(err, errExperimentChanged) {
			status = http.StatusConflict
		}
		http.Error(w, err.Error(), status)
		return
	}
	detail, err := experimentDetail(experimentsDir, r.PathValue("name"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, detail)
}

func updateExperiment(catalog, name string, d ExperimentUpdate) error {
	experimentEditMu.Lock()
	defer experimentEditMu.Unlock()
	path, catalog, err := experimentInCatalogs(catalog, name)
	if err != nil {
		return err
	}
	// Editing is restricted to actual catalog files, including directory bundles.
	root, err := filepath.EvalSymlinks(catalog)
	if err != nil {
		return err
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	abs, _ := filepath.Abs(path)
	catalogAbs, _ := filepath.Abs(catalog)
	rel, err := filepath.Rel(catalogAbs, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return errNoExperiment
	}
	rootAbs, _ := filepath.Abs(root)
	real, _ := filepath.Abs(resolved)
	if filepath.Join(rootAbs, rel) != real {
		return fmt.Errorf("experiment links cannot be edited")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if d.Revision == "" || d.Revision != experimentRevision(data) {
		return errExperimentChanged
	}
	if len(data) > 1<<20 {
		return fmt.Errorf("experiment is too large")
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return err
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return fmt.Errorf("experiment must be a mapping")
	}
	set := func(value any, path ...string) error { return setExperimentField(doc.Content[0], value, path...) }
	if d.Goal != nil {
		if strings.TrimSpace(*d.Goal) == "" {
			return fmt.Errorf("goal required")
		}
		if err := set(strings.TrimSpace(*d.Goal), "goal"); err != nil {
			return err
		}
	}
	if d.Agents != nil {
		if err := ValidateAgents(*d.Agents); err != nil {
			return err
		}
		if err := set(*d.Agents, "limits", "agents"); err != nil {
			return err
		}
	}
	for _, field := range []struct {
		key   string
		value *string
	}{{"deadline", d.Deadline}, {"turn_timeout", d.TurnTimeout}} {
		if field.value == nil {
			continue
		}
		value := strings.TrimSpace(*field.value)
		if value != "" {
			if duration, err := time.ParseDuration(value); err != nil || duration <= 0 {
				return fmt.Errorf("%s: use a positive duration such as 3m", field.key)
			}
		}
		if err := set(value, "limits", field.key); err != nil {
			return err
		}
	}
	if d.MaxRounds != nil {
		if *d.MaxRounds < 0 {
			return fmt.Errorf("rounds must be nonnegative")
		}
		if err := set(*d.MaxRounds, "limits", "max_rounds"); err != nil {
			return err
		}
	}
	var original Experiment
	if err := doc.Decode(&original); err != nil {
		return err
	}
	setRunner := func(p RunnerUpdate, node *yaml.Node) error {
		provider := strings.ToLower(strings.TrimSpace(p.Provider))
		if provider != "claude" && provider != "codex" {
			return fmt.Errorf("provider must be claude or codex")
		}
		if err := setExperimentField(node, provider, "provider"); err != nil {
			return err
		}
		return setExperimentField(node, strings.TrimSpace(p.Model), "model")
	}
	if d.Primary != nil {
		if len(original.Runner.Argv) > 0 || len(original.Runner.Primary.Argv) > 0 {
			return fmt.Errorf("custom runners cannot be changed with this form")
		}
		node, err := experimentField(doc.Content[0], "runner", "primary")
		if err != nil {
			return err
		}
		if err := setRunner(*d.Primary, node); err != nil {
			return err
		}
	}
	if d.Fallback != nil {
		// Existing fallback chains retain effort/argv and all fields at each index.
		if len(*d.Fallback) != len(original.Runner.Fallback) {
			return fmt.Errorf("fallback chain length cannot be changed with this form")
		}
		node, err := experimentField(doc.Content[0], "runner", "fallback")
		if err != nil {
			return err
		}
		if len(*d.Fallback) > 0 && node.Kind != yaml.SequenceNode {
			return fmt.Errorf("invalid fallback chain")
		}
		for i, p := range *d.Fallback {
			if len(original.Runner.Fallback[i].Argv) > 0 {
				if p.Provider != original.Runner.Fallback[i].Provider || p.Model != original.Runner.Fallback[i].Model {
					return fmt.Errorf("custom runners cannot be changed with this form")
				}
				continue
			}
			if err := setRunner(p, node.Content[i]); err != nil {
				return err
			}
		}
	}
	if d.BudgetEnabled != nil && !*d.BudgetEnabled {
		if d.Budget != nil {
			return fmt.Errorf("a disabled budget cannot include an allowance")
		}
		if err := removeExperimentField(doc.Content[0], "research", "budget"); err != nil {
			return err
		}
	} else if d.Budget != nil {
		if original.Research.Budget == nil {
			ref, err := filepath.Rel(filepath.Dir(path), filepath.Join(catalog, "..", budgetEstimateFile))
			if err != nil {
				return err
			}
			if err := set(filepath.ToSlash(ref), "research", "budget", "pricing_file"); err != nil {
				return err
			}
		}
		if err := set(d.Budget.AgentBudgetUSD, "research", "budget", "agent_budget_usd"); err != nil {
			return err
		}
	} else if d.BudgetEnabled != nil && *d.BudgetEnabled && original.Research.Budget == nil {
		return fmt.Errorf("enabling a budget requires an allowance per researcher")
	}
	if d.Summary != nil {
		for key, value := range map[string]any{"enabled": d.Summary.Enabled, "master": d.Summary.Master} {
			if err := set(value, "research", "summary", key); err != nil {
				return err
			}
		}
	}
	// Live summaries are on by default, so only an opt-out is written.
	if live := original.Research.LiveSummary; d.LiveSummary != nil && !*d.LiveSummary {
		if err := set(false, "research", "live_summary", "enabled"); err != nil {
			return err
		}
	} else if d.LiveSummary != nil && live.Enabled != nil {
		keys := []string{"research", "live_summary", "enabled"}
		if live == (LiveSummaryPolicy{Enabled: live.Enabled}) {
			keys = keys[:2]
		}
		if err := removeExperimentField(doc.Content[0], keys...); err != nil {
			return err
		}
	}
	var ch Experiment
	if err := doc.Decode(&ch); err != nil {
		return err
	}
	if err := ch.resolveBudgetPricing(path); err != nil {
		return err
	}
	ch.normalize()
	if err := ch.validate(); err != nil {
		return err
	}
	var body bytes.Buffer
	enc := yaml.NewEncoder(&body)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return err
	}
	if err := enc.Close(); err != nil {
		return err
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".experiment-edit-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := f.Chmod(info.Mode().Perm()); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(body.Bytes()); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	latest, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if experimentRevision(latest) != d.Revision {
		return errExperimentChanged
	}
	return os.Rename(f.Name(), path)
}

func experimentField(node *yaml.Node, keys ...string) (*yaml.Node, error) {
	for _, key := range keys {
		if node.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("cannot edit %s in a non-mapping field", key)
		}
		var child *yaml.Node
		for i := 0; i < len(node.Content); i += 2 {
			if node.Content[i].Value == key {
				child = node.Content[i+1]
				break
			}
		}
		if child == nil {
			child = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			node.Content = append(node.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, child)
		}
		node = child
	}
	return node, nil
}
func setExperimentField(node *yaml.Node, value any, keys ...string) error {
	target, err := experimentField(node, keys...)
	if err != nil {
		return err
	}
	var replacement yaml.Node
	if err := replacement.Encode(value); err != nil {
		return err
	}
	replacement.HeadComment, replacement.LineComment, replacement.FootComment = target.HeadComment, target.LineComment, target.FootComment
	if len(keys) == 1 && keys[0] == "goal" {
		replacement.Style = yaml.LiteralStyle
	}
	*target = replacement
	return nil
}

func removeExperimentField(node *yaml.Node, keys ...string) error {
	for index, key := range keys {
		if node.Kind != yaml.MappingNode {
			return fmt.Errorf("experiment field %q must be a mapping", key)
		}
		var child *yaml.Node
		for i := 0; i < len(node.Content); i += 2 {
			if node.Content[i].Value == key {
				if index == len(keys)-1 {
					node.Content = append(node.Content[:i], node.Content[i+2:]...)
					return nil
				}
				child = node.Content[i+1]
				break
			}
		}
		if child == nil {
			return nil
		}
		node = child
	}
	return nil
}
