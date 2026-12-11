package swarm

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const suitesDir = "suites"

// Suite groups experiment variants into repeatable trials. It is orchestration
// metadata only; researchers never receive suite or variant instructions.
type Suite struct {
	SchemaVersion int            `yaml:"schema_version,omitempty" json:"schema_version,omitempty"`
	ID            string         `yaml:"id" json:"id"`
	Experiment    string         `yaml:"experiment" json:"experiment"`
	Repeats       int            `yaml:"repeats,omitempty" json:"repeats,omitempty"`
	Seed          int64          `yaml:"seed,omitempty" json:"seed,omitempty"`
	Order         string         `yaml:"order,omitempty" json:"order,omitempty"`
	MemoryPolicy  string         `yaml:"memory_policy,omitempty" json:"memory_policy,omitempty"`
	Variants      []SuiteVariant `yaml:"variants" json:"variants"`
}

type SuiteVariant struct {
	Population    *Population     `yaml:"population,omitempty" json:"population,omitempty"`
	Subagents     *SubagentPolicy `yaml:"subagents,omitempty" json:"subagents,omitempty"`
	Deadline      string          `yaml:"deadline,omitempty" json:"deadline,omitempty"`
	ID            string          `yaml:"id" json:"id"`
	Agents        int             `yaml:"agents,omitempty" json:"agents,omitempty"`
	Communication string          `yaml:"communication,omitempty" json:"communication,omitempty"`
	Seed          int64           `yaml:"seed,omitempty" json:"seed,omitempty"`
}

type TrialSpec struct {
	MemoryInputDir string
	MemoryInputSHA string
	SuiteID        string
	VariantID      string
	TrialID        string
	Attempt        int
	Seed           int64
	Agents         int
	Experiment     Experiment
}

type SuiteResult struct {
	SuiteID  string       `json:"suite_id"`
	Started  string       `json:"started"`
	Finished string       `json:"finished,omitempty"`
	Trials   []SuiteTrial `json:"trials"`
}

type SuiteTrial struct {
	FirstPassMS   int64             `json:"first_pass_ms,omitempty"`
	Population    Population        `json:"population,omitempty"`
	Subagents     SubagentPolicy    `json:"subagents,omitempty"`
	Fingerprint   map[string]string `json:"fingerprint,omitempty"`
	ExperimentSHA string            `json:"experiment_sha256,omitempty"`
	MemoryPolicy  string            `json:"memory_policy,omitempty"`
	VariantID     string            `json:"variant_id"`
	TrialID       string            `json:"trial_id"`
	RunID         string            `json:"run_id,omitempty"`
	Attempt       int               `json:"attempt"`
	Seed          int64             `json:"seed"`
	Valid         bool              `json:"valid"`
	InvalidReason string            `json:"invalid_reason,omitempty"`
	Success       bool              `json:"success"`
	Agents        int               `json:"agents"`
	RuntimeMS     int64             `json:"runtime_ms"`
	CostUSD       float64           `json:"cost_usd,omitempty"`
	Usage         Usage             `json:"usage,omitempty"`
	DeadlineMS    int64             `json:"deadline_ms,omitempty"`
}

func LoadSuite(ref string) (Suite, error) {
	path := strings.TrimSpace(ref)
	if path == "" {
		return Suite{}, fmt.Errorf("suite name required")
	}
	if !strings.Contains(path, string(filepath.Separator)) && !strings.HasSuffix(path, ".yaml") {
		path = filepath.Join(suitesDir, path+".yaml")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Suite{}, err
	}
	var s Suite
	if err := yaml.Unmarshal(data, &s); err != nil {
		return Suite{}, fmt.Errorf("parse suite: %w", err)
	}
	if s.SchemaVersion == 0 {
		s.SchemaVersion = 1
	}
	if s.SchemaVersion != 1 {
		return Suite{}, fmt.Errorf("unsupported suite schema_version %d", s.SchemaVersion)
	}
	if strings.TrimSpace(s.ID) == "" || strings.TrimSpace(s.Experiment) == "" {
		return Suite{}, fmt.Errorf("suite needs id and experiment")
	}
	if !safeName(s.ID) {
		return Suite{}, fmt.Errorf("suite id must be a safe name")
	}
	if s.Repeats <= 0 {
		s.Repeats = 1
	}
	if s.Order == "" {
		s.Order = "interleaved"
	}
	if s.Order != "interleaved" && s.Order != "grouped" {
		return Suite{}, fmt.Errorf("suite order must be interleaved or grouped")
	}
	if s.MemoryPolicy == "" {
		s.MemoryPolicy = "off"
	}
	if s.MemoryPolicy != "off" && s.MemoryPolicy != "frozen" && s.MemoryPolicy != "inherit" {
		return Suite{}, fmt.Errorf("memory_policy must be off, frozen or inherit")
	}
	if len(s.Variants) == 0 {
		return Suite{}, fmt.Errorf("suite needs at least one variant")
	}
	seen := map[string]struct{}{}
	for i := range s.Variants {
		v := &s.Variants[i]
		v.ID = strings.TrimSpace(v.ID)
		if v.ID == "" {
			return Suite{}, fmt.Errorf("variant %d needs id", i+1)
		}
		if _, ok := seen[v.ID]; ok {
			return Suite{}, fmt.Errorf("duplicate variant %q", v.ID)
		}
		seen[v.ID] = struct{}{}
		if v.Agents != 0 {
			if err := ValidateAgents(v.Agents); err != nil {
				return Suite{}, fmt.Errorf("variant %s: %w", v.ID, err)
			}
		}
		switch strings.ToLower(strings.TrimSpace(v.Communication)) {
		case "", CommunicationBoard, CommunicationOff:
		default:
			return Suite{}, fmt.Errorf("variant %s communication %q", v.ID, v.Communication)
		}
	}
	return s, nil
}

func (s Suite) Trials() ([]TrialSpec, error) {
	path, err := ResolveExperiment(s.Experiment)
	if err != nil {
		return nil, err
	}
	base, err := LoadExperiment(path)
	if err != nil {
		return nil, err
	}
	var out []TrialSpec
	for _, v := range s.Variants {
		for i := 0; i < s.Repeats; i++ {
			ch := base
			if v.Population != nil {
				ch.Population = *v.Population
				ch.Population.Runners = append([]PopRunner(nil), v.Population.Runners...)
			}
			if v.Subagents != nil {
				ch.Research.Subagents = *v.Subagents
			}
			if v.Deadline != "" {
				ch.Limits.Deadline = v.Deadline
			}
			if s.MemoryPolicy == "" || s.MemoryPolicy == "off" {
				ch.Research.Memory = MemoryOff
				ch.Research.MemoryNamespace = ""
			}
			seedBase := s.Seed
			if v.Seed != 0 {
				seedBase = v.Seed
			}
			if seedBase == 0 {
				seedBase = 1
			}
			seed := seedBase + int64(i)
			ch.Seed = seed
			ch.Population.Seed = seed
			if v.Agents > 0 {
				ch.Limits.Agents = v.Agents
			}
			if strings.TrimSpace(v.Communication) != "" {
				ch.Research.Communication = v.Communication
			}
			if err := ch.validate(); err != nil {
				return nil, fmt.Errorf("variant %s: %w", v.ID, err)
			}
			if ch.Limits.Agents > 0 && len(ch.Population.Runners) > 0 {
				aliases := make([]string, ch.Limits.Agents)
				for n := range aliases {
					aliases[n] = fmt.Sprintf("trial-%d", n)
				}
				if _, err := assignRunners(aliases, ch.Population); err != nil {
					return nil, fmt.Errorf("variant %s: %w", v.ID, err)
				}
			}
			if len(ch.guestChecks().Checks) > 0 && len(ch.supervisorChecks().Checks) == 0 && ch.Limits.Agents > 0 && ch.Completion.need() > ch.Limits.Agents {
				return nil, fmt.Errorf("variant %s requires %d distinct confirmations from %d researchers", v.ID, ch.Completion.need(), ch.Limits.Agents)
			}
			out = append(out, TrialSpec{
				SuiteID: s.ID, VariantID: v.ID,
				TrialID: fmt.Sprintf("%s-%03d", v.ID, i+1),
				Attempt: 1, Seed: seed, Agents: ch.Limits.Agents, Experiment: ch,
			})
		}
	}
	if s.Order == "" || s.Order == "interleaved" {
		out = interleaveTrials(out, len(s.Variants), s.Repeats)
	}
	return out, nil
}

func SaveSuiteResult(r SuiteResult) (string, error) {
	if !safeName(r.SuiteID) {
		return "", fmt.Errorf("suite id must be a safe name")
	}
	root, err := SwarmDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(root, "suites", r.SuiteID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "latest.json")
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, ".suite-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return "", err
	}
	return path, nil
}

// LoadSuiteResult reads recorded evidence without provisioning Beams or
// invoking a model. Legacy records can omit deadline and usage metadata.
func LoadSuiteResult(id string) (SuiteResult, error) {
	if !safeName(id) {
		return SuiteResult{}, fmt.Errorf("suite id must be a safe name")
	}
	root, err := SwarmDir()
	if err != nil {
		return SuiteResult{}, err
	}
	data, err := os.ReadFile(filepath.Join(root, "suites", id, "latest.json"))
	if err != nil {
		return SuiteResult{}, err
	}
	var result SuiteResult
	if err := json.Unmarshal(data, &result); err != nil {
		return SuiteResult{}, err
	}
	if result.SuiteID != id {
		return SuiteResult{}, fmt.Errorf("suite result id does not match requested suite")
	}
	return result, nil
}

type VariantSummary struct {
	MedianFirstPass time.Duration
	FirstPassTrials int
	Variant         string
	Trials          int
	Valid           int
	Invalid         int
	InvalidReasons  map[string]int
	Successes       int
	MedianRun       time.Duration
	CostUSD         float64
	Usage           Usage
	AgentTimeBudget time.Duration
	BudgetTrials    int
	CostTrials      int
	UsageTrials     int
}

func SummarizeSuite(r SuiteResult) []VariantSummary {
	by := map[string][]SuiteTrial{}
	var ids []string
	for _, t := range r.Trials {
		if _, ok := by[t.VariantID]; !ok {
			ids = append(ids, t.VariantID)
		}
		by[t.VariantID] = append(by[t.VariantID], t)
	}
	sort.Strings(ids)
	var out []VariantSummary
	for _, id := range ids {
		g := VariantSummary{Variant: id, Trials: len(by[id]), InvalidReasons: map[string]int{}}
		var ds []time.Duration
		var firstPasses []time.Duration
		for _, t := range by[id] {
			// Resource accounting includes invalid trials: failures still cost.
			g.CostUSD += t.CostUSD
			g.Usage = g.Usage.add(t.Usage)
			if t.Usage.CostStatus() == "reported" {
				g.CostTrials++
			}
			if t.Usage.TokenStatus() == "reported" {
				g.UsageTrials++
			}
			if t.DeadlineMS > 0 && t.Agents > 0 {
				g.AgentTimeBudget += time.Duration(t.DeadlineMS) * time.Millisecond * time.Duration(t.Agents)
				g.BudgetTrials++
			}
			if !t.Valid {
				g.Invalid++
				reason := strings.TrimSpace(t.InvalidReason)
				if reason == "" {
					reason = "unavailable"
				}
				g.InvalidReasons[reason]++
				continue
			}
			g.Valid++
			if t.Success {
				g.Successes++
				if t.FirstPassMS > 0 {
					firstPasses = append(firstPasses, time.Duration(t.FirstPassMS)*time.Millisecond)
				}
			}
			if t.RuntimeMS > 0 {
				ds = append(ds, time.Duration(t.RuntimeMS)*time.Millisecond)
			}
		}
		g.MedianRun = medianDuration(ds)
		g.MedianFirstPass = medianDuration(firstPasses)
		g.FirstPassTrials = len(firstPasses)
		out = append(out, g)
	}
	return out
}

func FormatSuiteSummary(rows []VariantSummary) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%-22s %-8s %-8s %-8s %-18s %-18s %-14s %-14s %-14s %s\n", "variant", "trials", "valid", "invalid", "success", "95% interval", "median_run", "first_pass", "agent_budget", "total cost")
	for _, r := range rows {
		cost := "unavailable"
		costStatus := r.Usage.CostStatus()
		if (costStatus == "reported" && r.CostTrials < r.Trials) || (costStatus == "unavailable" && r.CostUSD > 0) {
			costStatus = "partial"
		}
		switch costStatus {
		case "reported":
			cost = fmt.Sprintf("$%.2f", r.CostUSD)
		case "partial":
			cost = fmt.Sprintf("$%.2f (partial)", r.CostUSD)
		}
		budget := "unavailable"
		if r.AgentTimeBudget > 0 {
			budget = formatDur(r.AgentTimeBudget)
			if r.BudgetTrials < r.Trials {
				budget += fmt.Sprintf(" (partial: %d/%d trials)", r.BudgetTrials, r.Trials)
			}
		}
		firstPass := "unavailable"
		if r.FirstPassTrials > 0 {
			firstPass = formatDur(r.MedianFirstPass)
		}
		fmt.Fprintf(&b, "%-22s %-8d %-8d %-8d %-18s %-18s %-14s %-14s %-14s %s\n", r.Variant, r.Trials, r.Valid, r.Invalid, formatSuccess(r.Successes, r.Valid), formatInterval(r.Successes, r.Valid), formatDur(r.MedianRun), firstPass, budget, cost)
		fmt.Fprintf(&b, "  first-pass timing: %d/%d successful valid trials\n", r.FirstPassTrials, r.Successes)
		if r.Usage.Reported || r.Usage.TotalTokens > 0 {
			fmt.Fprintf(&b, "  reported tokens: %d; attempts with usage: %d/%d\n", r.Usage.TotalTokens, r.Usage.ReportedAttempts, r.Usage.Attempts)
		} else {
			fmt.Fprintln(&b, "  reported tokens: unavailable")
		}
		fmt.Fprintf(&b, "  complete cost metadata: %d/%d trials; complete token metadata: %d/%d trials\n", r.CostTrials, r.Trials, r.UsageTrials, r.Trials)
		writeInvalidReasons(&b, r.InvalidReasons)
	}
	fmt.Fprintln(&b, "Agent budget is the sum of configured researcher deadlines, not measured compute or token equivalence.")
	return b.String()
}
