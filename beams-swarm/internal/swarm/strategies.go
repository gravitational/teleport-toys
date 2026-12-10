package swarm

import "strings"

const (
	DiversityOff  = "off"
	DiversitySoft = "soft"
)

// Perspective is an optional opening hint. It is not a route, a tool
// list, or a restriction. Agents may ignore it immediately.
type Perspective struct {
	ID   string `yaml:"id" json:"id,omitempty"`
	Hint string `yaml:"hint" json:"hint,omitempty"`
}

func diversityMode(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", DiversitySoft:
		return DiversitySoft
	case DiversityOff:
		return DiversityOff
	default:
		return strings.ToLower(strings.TrimSpace(v))
	}
}

func (c *Supervisor) diversity() string {
	if c != nil && c.Experiment != nil {
		return diversityMode(c.Experiment.Research.Diversity)
	}
	return DiversitySoft
}

func validDiversity(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", DiversityOff, DiversitySoft:
		return true
	default:
		return false
	}
}

func perspectiveSeeds() []Perspective {
	return []Perspective{
		{ID: "obvious", Hint: "begin with the most obvious path"},
		{ID: "indirect", Hint: "deliberately look for a non-obvious path"},
		{ID: "assumptions", Hint: "inspect assumptions before acting"},
		{ID: "broad", Hint: "explore broadly before committing"},
		{ID: "overlooked", Hint: "attempt something other researchers may overlook"},
		{ID: "environment", Hint: "look for environmental clues"},
	}
}

func (c *Supervisor) perspectiveCatalog() []Perspective {
	if c != nil && c.Experiment != nil && len(c.Experiment.Research.Perspectives) > 0 {
		return c.Experiment.Research.Perspectives
	}
	return perspectiveSeeds()
}

func perspectiveCatalog(list []Perspective) []Perspective {
	if len(list) == 0 {
		return perspectiveSeeds()
	}
	return list
}

func perspectiveByID(catalog []Perspective, id string) (Perspective, bool) {
	id = strings.TrimSpace(id)
	for _, p := range perspectiveCatalog(catalog) {
		if p.ID == id {
			return p, true
		}
	}
	return Perspective{}, false
}

// perspectiveFor picks a seed by roster order. Seeds repeat once the
// catalogue is exhausted. Two researchers may share a seed. Nothing in
// the harness treats that as a collision.
func perspectiveFor(catalog []Perspective, agents []Member, alias string) (Perspective, bool) {
	seeds := perspectiveCatalog(catalog)
	if len(seeds) == 0 {
		return Perspective{}, false
	}
	idx := 0
	for i, m := range agents {
		if memberMatches(m, alias) {
			idx = i
			break
		}
	}
	return seeds[idx%len(seeds)], true
}

func memberMatches(m Member, alias string) bool {
	alias = strings.TrimSpace(alias)
	if alias == "" {
		return false
	}
	return strings.TrimSpace(m.Alias) == alias || m.UUID == alias
}

// applyPerspective records a soft seed when diversity is soft.
// Diversity off clears any previous seed. An unknown id keeps a brief
// already on the identity (experiment-specific seeds persist on the guest).
func applyPerspective(id *ResearcherIdentity, agents []Member, alias string, catalog []Perspective) {
	if id == nil {
		return
	}
	if diversityMode(id.Diversity) != DiversitySoft {
		id.Perspective = ""
		id.PerspectiveBrief = ""
		return
	}
	if p, ok := perspectiveByID(catalog, id.Perspective); ok {
		id.Perspective = p.ID
		id.PerspectiveBrief = p.Hint
		return
	}
	if strings.TrimSpace(id.PerspectiveBrief) != "" {
		return
	}
	p, ok := perspectiveFor(catalog, agents, alias)
	if !ok {
		return
	}
	id.Perspective = p.ID
	id.PerspectiveBrief = p.Hint
}
