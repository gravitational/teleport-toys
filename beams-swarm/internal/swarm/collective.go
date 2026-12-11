package swarm

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const guestIdentityPath = "/home/beams/swarm/identity.json"

type Peer struct {
	Handle string `json:"handle"`
	Alias  string `json:"alias"`
	UUID   string `json:"uuid"`
}

// ResearcherIdentity is the dossier written onto a beam at spawn.
// It names the researcher, the other researchers, and the shared goal.
type ResearcherIdentity struct {
	Handle              string         `json:"handle"`
	Alias               string         `json:"alias"`
	UUID                string         `json:"uuid"`
	Owner               string         `json:"owner"`
	Peers               []Peer         `json:"peers"`
	Goal                string         `json:"goal"`
	ExperimentID        string         `json:"experiment_id"`
	Checks              CheckSet       `json:"checks"`
	Perspective         string         `json:"perspective,omitempty"`
	PerspectiveBrief    string         `json:"perspective_brief,omitempty"`
	Diversity           string         `json:"diversity,omitempty"`
	Communication       string         `json:"communication,omitempty"`
	Artifacts           string         `json:"artifacts,omitempty"`
	Memory              string         `json:"memory,omitempty"`
	MemoryNamespace     string         `json:"memory_namespace,omitempty"`
	ResearcherID        string         `json:"researcher_id,omitempty"`
	ContextPath         string         `json:"context_path,omitempty"`
	ScoreVisibility     string         `json:"score_visibility,omitempty"`
	ScorePoints         float64        `json:"score_points,omitempty"`
	Deadline            string         `json:"deadline,omitempty"`
	HasVerifier         bool           `json:"has_verifier,omitempty"`
	HasExternalVerifier bool           `json:"has_external_verifier,omitempty"`
	ReviewRequired      bool           `json:"review_required,omitempty"`
	Subagents           SubagentPolicy `json:"subagents,omitempty"`
}

func researcherHandle(alias string) string {
	a := strings.TrimSpace(alias)
	if a == "" {
		a = "unknown"
	}
	return "RESEARCHER-" + a
}

func (st *State) identityFor(m Member, goal string) ResearcherIdentity {
	peers := make([]Peer, 0, len(st.Beams))
	for _, p := range st.Beams {
		if st.isLabBeam(p) {
			continue
		}
		peers = append(peers, Peer{
			Handle: researcherHandle(p.Alias),
			Alias:  p.Alias,
			UUID:   p.UUID,
		})
	}
	return ResearcherIdentity{
		Handle: researcherHandle(m.Alias),
		Alias:  m.Alias,
		UUID:   m.UUID,
		Owner:  st.User,
		Peers:  peers,
		Goal:   strings.TrimSpace(goal),
	}
}

func (id ResearcherIdentity) peerHandles() []string {
	out := make([]string, 0, len(id.Peers))
	for _, p := range id.Peers {
		if p.Handle != "" && p.Handle != id.Handle {
			out = append(out, p.Handle)
		}
	}
	return out
}

func (st *State) selfFromEnv() Member {
	if st == nil {
		return Member{}
	}
	id := strings.TrimSpace(os.Getenv("BEAM_ID"))
	alias := strings.TrimSpace(os.Getenv("BEAM_ALIAS"))
	if id != "" {
		for _, m := range st.Beams {
			if m.UUID == id {
				return m
			}
		}
	}
	if alias != "" {
		for _, m := range st.Beams {
			if m.Alias == alias {
				return m
			}
		}
	}
	return Member{}
}

func resolveGuestIdentityTask(st *State, goal, experimentID string, checks CheckSet) (ResearcherIdentity, error) {
	m := st.selfFromEnv()
	if strings.TrimSpace(m.UUID) == "" && strings.TrimSpace(m.Alias) == "" {
		return ResearcherIdentity{}, fmt.Errorf("cannot resolve self in roster")
	}
	loaded, loadErr := loadGuestIdentity()
	if loadErr == nil && loaded.UUID != "" && m.UUID != "" && loaded.UUID != m.UUID {
		return ResearcherIdentity{}, fmt.Errorf("identity uuid %s does not match self %s", loaded.UUID, m.UUID)
	}
	id := st.identityFor(m, goal)
	if loadErr == nil {
		if strings.TrimSpace(experimentID) == "" {
			experimentID = loaded.ExperimentID
		}
		if checks.empty() {
			checks = loaded.Checks
		}
	}
	id.ExperimentID = strings.TrimSpace(experimentID)
	id.Checks = checks
	if loadErr == nil {
		if id.Diversity == "" {
			id.Diversity = loaded.Diversity
		}
		if id.ResearcherID == "" {
			id.ResearcherID = loaded.ResearcherID
		}
		if id.Communication == "" {
			id.Communication = loaded.Communication
		}
		if id.Artifacts == "" {
			id.Artifacts = loaded.Artifacts
		}
		if id.Memory == "" {
			id.Memory = loaded.Memory
			id.MemoryNamespace = loaded.MemoryNamespace
		}
		if id.Perspective == "" {
			id.Perspective = loaded.Perspective
			id.PerspectiveBrief = loaded.PerspectiveBrief
		}
		if id.ContextPath == "" {
			id.ContextPath = loaded.ContextPath
		}
		if id.ScoreVisibility == "" {
			id.ScoreVisibility = loaded.ScoreVisibility
		}
		id.Deadline, id.ScorePoints = loaded.Deadline, loaded.ScorePoints
		id.HasVerifier = loaded.HasVerifier
		id.HasExternalVerifier = loaded.HasExternalVerifier
		id.ReviewRequired = loaded.ReviewRequired
		if !id.Subagents.Enabled {
			id.Subagents = loaded.Subagents
		}
	}
	applyPerspective(&id, st.agents(), m.Alias, nil)
	return id, nil
}

func loadGuestIdentity() (ResearcherIdentity, error) {
	data, err := os.ReadFile(guestIdentityPath)
	if err != nil {
		return ResearcherIdentity{}, err
	}
	var id ResearcherIdentity
	if err := json.Unmarshal(data, &id); err != nil {
		return ResearcherIdentity{}, err
	}
	if strings.TrimSpace(id.Handle) == "" {
		return ResearcherIdentity{}, fmt.Errorf("identity.json missing handle")
	}
	return id, nil
}

func persistGuestIdentity(id ResearcherIdentity) error {
	data, err := json.MarshalIndent(id, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(guestIdentityPath), 0o755); err != nil {
		return err
	}
	return os.WriteFile(guestIdentityPath, append(data, '\n'), 0o600)
}

func guestFromHandle() string {
	if id, err := loadGuestIdentity(); err == nil && strings.TrimSpace(id.Handle) != "" {
		return id.Handle
	}
	if h := strings.TrimSpace(os.Getenv("BEAM_HANDLE")); h != "" {
		return h
	}
	alias := strings.TrimSpace(os.Getenv("BEAM_ALIAS"))
	if alias == "" {
		alias, _ = os.Hostname()
	}
	return alias
}
