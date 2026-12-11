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

func (c *Supervisor) perspectiveCatalog() []Perspective {
	if c != nil && c.Experiment != nil {
		return c.Experiment.Research.Perspectives
	}
	return nil
}

func perspectiveByID(catalog []Perspective, id string) (Perspective, bool) {
	id = strings.TrimSpace(id)
	for _, p := range catalog {
		if p.ID == id {
			return p, true
		}
	}
	return Perspective{}, false
}

// perspectiveFor picks a seed by roster order. Seeds repeat once the
// catalogue is exhausted. Two researchers may share a seed. Nothing in
// the harness treats that as a collision. No catalogue means no seed.
func perspectiveFor(catalog []Perspective, agents []Member, alias string) (Perspective, bool) {
	if len(catalog) == 0 {
		return Perspective{}, false
	}
	idx := 0
	for i, m := range agents {
		if memberMatches(m, alias) {
			idx = i
			break
		}
	}
	return catalog[idx%len(catalog)], true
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
