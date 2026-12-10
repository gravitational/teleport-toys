package swarm

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/core"
)

type Member struct {
	core.Beam
	Created bool `json:"created"`
}

type State struct {
	Proxy     string   `json:"proxy,omitempty"`
	Cluster   string   `json:"cluster,omitempty"`
	User      string   `json:"user,omitempty"`
	Roles     []string `json:"roles,omitempty"`
	Region    string   `json:"region,omitempty"`
	Phase     string   `json:"phase,omitempty"`
	Agents    int      `json:"agents,omitempty"` // legacy; experiment/CLI now owns researcher count
	UpdatedAt string   `json:"updated_at"`
	Beams     []Member `json:"beams"`
	LabBeam   LabBeam  `json:"lab_beam,omitempty"`
}

// LabBeam is an extra Teleport beam an experiment provisions as a target.
// It is not a researcher.
type LabBeam struct {
	Alias string `json:"alias,omitempty"`
	UUID  string `json:"uuid,omitempty"`
	URL   string `json:"url,omitempty"`
}

func (f LabBeam) ShortUUID() string {
	if len(f.UUID) >= 8 {
		return f.UUID[:8]
	}
	return f.UUID
}

func StatePath() (string, error) {
	root, err := SwarmDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "state.json"), nil
}

func LoadState() (*State, error) {
	path, err := StatePath()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &State{}, nil
		}
		return nil, err
	}
	var st State
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, fmt.Errorf("parse state: %w", err)
	}
	return &st, nil
}

func (s *State) Save() error {
	path, err := StatePath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX); err != nil {
		return err
	}
	defer unix.Flock(int(lock.Fd()), unix.LOCK_UN)

	s.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (s *State) isLabBeam(m Member) bool {
	if s == nil {
		return false
	}
	return sameLabBeam(m.UUID, m.Alias, s.LabBeam)
}

func sameLabBeam(uuid, alias string, lab LabBeam) bool {
	fu := strings.TrimSpace(lab.UUID)
	fa := strings.TrimSpace(lab.Alias)
	if fu == "" && fa == "" {
		return false
	}
	uuid = strings.TrimSpace(uuid)
	alias = strings.TrimSpace(alias)
	if fu != "" && uuid != "" && uuid == fu {
		return true
	}
	if fa != "" && alias != "" && alias == fa {
		return true
	}
	return false
}

func (s *State) agents() []Member {
	out := make([]Member, 0, len(s.Beams))
	for _, m := range s.Beams {
		if s.isLabBeam(m) {
			continue
		}
		out = append(out, m)
	}
	return out
}
