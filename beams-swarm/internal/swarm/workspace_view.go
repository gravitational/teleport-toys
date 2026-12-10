package swarm

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// WorkspaceView is a read-only catalog. Availability describes local assignment,
// not a fresh remote health or model capability check. Starting a run checks both.
type WorkspaceView struct {
	User    string `json:"user,omitempty"`
	Cluster string `json:"cluster,omitempty"`
	// Access is "teleport" when Teleport verified the viewer as an operator.
	// Roles are the operator roles that admitted them.
	Access      string           `json:"access,omitempty"`
	Roles       []string         `json:"roles,omitempty"`
	Controller  ControllerView   `json:"controller"`
	Researchers []PoolResearcher `json:"researchers"`
	Experiments []DefinitionView `json:"experiments"`
	Error       string           `json:"error,omitempty"`
}

type PoolResearcher struct {
	Alias      string `json:"alias"`
	UUID       string `json:"uuid,omitempty"`
	Region     string `json:"region,omitempty"`
	State      string `json:"state"`
	RunID      string `json:"run_id,omitempty"`
	Expires    string `json:"expires,omitempty"`
	RecordedAt string `json:"recorded_at,omitempty"`
}

type DefinitionView struct {
	Budget       *BudgetPolicyView      `json:"budget,omitempty"`
	FinalSummary *SummaryPolicy         `json:"final_summary,omitempty"`
	LiveSummary  *LiveSummaryPolicyView `json:"live_summary,omitempty"`
	ID           string                 `json:"id"`
	Name         string                 `json:"name"`
	Example      bool                   `json:"example,omitempty"`
	Goal         string                 `json:"goal,omitempty"`
	Agents       int                    `json:"agents,omitempty"`
	Deadline     string                 `json:"deadline,omitempty"`
	Judging      string                 `json:"judging,omitempty"` // automatic, review, none
	Error        string                 `json:"error,omitempty"`
	Provider     string                 `json:"provider,omitempty"`
	Model        string                 `json:"model,omitempty"`
}

func (s *RunStore) workspace() WorkspaceView {
	now := time.Now()
	storeCat := filepath.Join(s.root, experimentsDir)
	v := s.workspaceAt(storeCat, now)
	cwd, err := filepath.Abs(experimentsDir)
	if err != nil || cwd == storeCat {
		return v
	}
	seen := map[string]bool{}
	for _, e := range v.Experiments {
		seen[e.Name] = true
		seen[e.ID] = true
	}
	for _, e := range s.workspaceAt(cwd, now).Experiments {
		if seen[e.Name] || seen[e.ID] {
			continue
		}
		v.Experiments = append(v.Experiments, e)
	}
	return v
}

func (s *RunStore) workspaceAt(catalog string, now time.Time) WorkspaceView {
	v := WorkspaceView{Researchers: []PoolResearcher{}, Experiments: []DefinitionView{}, Controller: controllerViewFrom(s.root)}
	var st State
	if data, err := os.ReadFile(filepath.Join(s.root, "state.json")); err == nil {
		if json.Unmarshal(data, &st) != nil {
			v.Error = "The researcher pool could not be read."
		}
	} else if !os.IsNotExist(err) {
		v.Error = "The researcher pool could not be read."
	}
	v.User, v.Cluster = strings.TrimSpace(st.User), strings.TrimSpace(st.Cluster)
	if rec, err := peekSwarm(s.root); err == nil {
		if v.User == "" {
			v.User = strings.TrimSpace(rec.Owner)
		}
		if v.Cluster == "" {
			v.Cluster = strings.TrimSpace(rec.Cluster)
		}
	}
	if v.Cluster == "" {
		v.Cluster = clusterFromProxy(st.Proxy)
	}
	// Do not use loadLeases: it creates lock files and rewrites the book.
	book := leaseBook{Beams: map[string]BeamLease{}}
	leasesKnown := true
	if data, err := os.ReadFile(filepath.Join(s.root, "leases.json")); err == nil {
		leasesKnown = json.Unmarshal(data, &book) == nil
	} else if !os.IsNotExist(err) {
		leasesKnown = false
	}
	for _, member := range st.agents() {
		p := PoolResearcher{Alias: member.Alias, UUID: member.UUID, Region: member.Region, State: "available", RecordedAt: st.UpdatedAt}
		if end := member.LifetimeEnd(); !end.IsZero() {
			p.Expires = end.UTC().Format(time.RFC3339)
			if !end.After(now) {
				p.State = "expired"
			}
		}
		if !leasesKnown {
			p.State = "unknown"
		}
		lease, ok := book.Beams[member.Alias]
		if !ok {
			lease, ok = book.Beams[member.UUID]
		}
		if ok && leasesKnown {
			// Open and quarantined runs keep their Beams until cleanup
			// finishes. A finished run's leftover lease is free.
			switch s.leaseUse(lease.RunID) {
			case "in_run":
				p.State, p.RunID = "assigned", lease.RunID
			case "cleanup":
				p.State, p.RunID = "reserved", lease.RunID
			}
			if !member.LifetimeEnd().IsZero() && !member.LifetimeEnd().After(now) {
				p.State = "expired"
			}
		}
		v.Researchers = append(v.Researchers, p)
	}
	sort.Slice(v.Researchers, func(i, j int) bool { return v.Researchers[i].Alias < v.Researchers[j].Alias })
	entries, err := os.ReadDir(catalog)
	if err != nil && !os.IsNotExist(err) {
		v.Error = "The experiment catalog could not be read."
	}
	for _, entry := range entries {
		name := entry.Name()
		path := filepath.Join(catalog, name)
		if entry.IsDir() {
			path = filepath.Join(path, "experiment.yaml")
		} else if !strings.HasSuffix(name, ".yaml") && !strings.HasSuffix(name, ".yml") {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		name = strings.TrimSuffix(strings.TrimSuffix(name, ".yaml"), ".yml")
		d := DefinitionView{ID: name, Name: name}
		// Decode only display fields. Never execute validation, setup or verifier
		// commands, or publish arbitrary runner environment/configuration fields.
		var brief struct {
			ID       string `yaml:"id"`
			Example  bool   `yaml:"example"`
			Goal     string `yaml:"goal"`
			Limits   Limits `yaml:"limits"`
			Review   Review `yaml:"review"`
			Research struct {
				Budget      *BudgetPolicy     `yaml:"budget"`
				Summary     SummaryPolicy     `yaml:"summary"`
				LiveSummary LiveSummaryPolicy `yaml:"live_summary"`
			} `yaml:"research"`
			Runner struct {
				Primary struct {
					Provider string `yaml:"provider"`
					Model    string `yaml:"model"`
				} `yaml:"primary"`
			} `yaml:"runner"`
			// Count checks without decoding their expected values.
			Verifier struct {
				Checks []yaml.Node `yaml:"checks"`
			} `yaml:"verifier"`
		}
		if len(data) > 1<<20 || yaml.Unmarshal(data, &brief) != nil {
			d.Error = "Definition could not be read"
		} else {
			if brief.ID != "" {
				d.ID = brief.ID
			}
			d.Example = brief.Example
			d.Goal, d.Agents, d.Deadline = Scrub(brief.Goal), brief.Limits.Agents, brief.Limits.Deadline
			d.Provider = strings.TrimSpace(brief.Runner.Primary.Provider)
			d.Model = strings.TrimSpace(brief.Runner.Primary.Model)
			d.Judging = judgingKind(len(brief.Verifier.Checks), brief.Review.Required)
			d.Budget = budgetPolicyView(brief.Research.Budget)
			d.FinalSummary = summaryPolicyView(brief.Research.Summary)
			live := liveSummaryPolicyView(brief.Research.LiveSummary, Experiment{Limits: brief.Limits}.deadline())
			d.LiveSummary = &live
		}
		if !dashboardCatalogExperiment(d.Name, d.ID, d.Example, d.Error != "") {
			continue
		}
		v.Experiments = append(v.Experiments, d)
	}
	return v
}

// bundledLabExperiments are repo plumbing fixtures. The dashboard catalog
// shows example demos and operator-created definitions, not this lab set.
var bundledLabExperiments = map[string]bool{
	"smoke-collaboration": true, "smoke-single": true,
}

func dashboardCatalogExperiment(name, id string, example, unreadable bool) bool {
	if example || unreadable {
		return true
	}
	return !bundledLabExperiments[name] && !bundledLabExperiments[id]
}
