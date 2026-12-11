package swarm

import "strings"

// CheckSet is one side of an experiment verifier.
type CheckSet struct {
	Checks []Check `json:"checks,omitempty"`
	Mode   string  `json:"mode,omitempty"`
	Need   int     `json:"need,omitempty"`
}

func (set CheckSet) empty() bool {
	return len(set.Checks) == 0
}

// ResearcherSpec is one researcher in an experiment. The supervisor does not
// assign a route. Perspective is an optional opening hint.
type ResearcherSpec struct {
	Member      Member
	Perspective string
}

func (c *Supervisor) sharedObjective(goal string) (id string, checks CheckSet, boundGoal string) {
	goal = strings.TrimSpace(goal)
	if c != nil && c.Experiment != nil {
		ch := *c.Experiment
		id := strings.TrimSpace(ch.ID)
		if id == "" {
			id = "EXPERIMENT"
		}
		bound := goal
		if bound == "" {
			bound = ch.agentGoal()
		}
		guest := ch.guestChecks()
		// The guest reports a candidate; only the supervisor's recheck knows the expected value.
		for i := range guest.Checks {
			guest.Checks[i].Contains = ""
		}
		return id, guest, bound
	}
	if goal == "" {
		goal = "Achieve the objective in this environment."
	}
	return "EXPERIMENT", CheckSet{}, goal
}

func (c *Supervisor) needsLabBeam() bool {
	if c == nil || c.Experiment == nil {
		return false
	}
	return c.Experiment.needsLabBeam()
}

func (c *Supervisor) researcherSpecs() []ResearcherSpec {
	agents := c.agents()
	out := make([]ResearcherSpec, 0, len(agents))
	for _, m := range agents {
		seed := ""
		if c.diversity() == DiversitySoft {
			if pseed, ok := perspectiveFor(c.perspectiveCatalog(), agents, m.Alias); ok {
				seed = pseed.ID
			}
		}
		out = append(out, ResearcherSpec{Member: m, Perspective: seed})
	}
	return out
}

func specPerspective(specs []ResearcherSpec, alias string) string {
	for _, s := range specs {
		if s.Member.Alias == alias {
			return s.Perspective
		}
	}
	return ""
}
