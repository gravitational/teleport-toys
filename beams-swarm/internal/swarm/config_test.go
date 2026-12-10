package swarm

import (
	"path/filepath"
	"testing"
)

func TestParseTeleportStatusJSON(t *testing.T) {
	profile, err := ParseTeleportStatusJSON([]byte(`{
		"active": {
			"profile_url": "https://beams.example.com:443",
			"cluster": "root-cluster",
			"username": "owner@example.com",
			"roles": ["access", "swarm-operator", "access"],
			"traits": {"team": ["research"]}
		}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if profile.Proxy != "beams.example.com:443" || profile.Cluster != "root-cluster" || profile.User != "owner@example.com" {
		t.Fatalf("profile %+v", profile)
	}
	if len(profile.Roles) != 2 || profile.Roles[0] != "access" || profile.Roles[1] != "swarm-operator" {
		t.Fatalf("roles %v", profile.Roles)
	}
	if got := profile.Traits["team"]; len(got) != 1 || got[0] != "research" {
		t.Fatalf("traits %v", profile.Traits)
	}
}

func TestParseTeleportStatusJSONNeedsActiveProfile(t *testing.T) {
	if _, err := ParseTeleportStatusJSON([]byte(`{"active":null,"profiles":[]}`)); err == nil {
		t.Fatal("missing active profile was accepted")
	}
}

func TestSwarmDirUsesEnvironmentOverride(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	t.Setenv("BEAM_SWARM_DIR", dir)
	got, err := SwarmDir()
	if err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.Abs(dir)
	if got != want {
		t.Fatalf("SwarmDir() = %q, want %q", got, want)
	}
}
