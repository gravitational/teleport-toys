package swarm

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/core"
)

func TestValidatePhaseRef(t *testing.T) {
	ok := []string{"a", "swarm-researcher", "app1", "swarm-researcher@sha256:" + strings.Repeat("ab", 32)}
	for _, raw := range ok {
		if err := ValidatePhaseRef(raw); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
	}
	bad := []string{"", "Swarm", "-swarm", "swarm-", "has space", "a@sha256:abcd", strings.Repeat("a", 55)}
	for _, raw := range bad {
		if err := ValidatePhaseRef(raw); err == nil {
			t.Fatalf("accepted %q", raw)
		}
	}
	ch := Experiment{ID: "demo", Goal: "Find it.", Phase: "Not A Phase"}
	if err := ch.validate(); err == nil || !strings.Contains(err.Error(), "phase") {
		t.Fatalf("experiment: %v", err)
	}
}

func TestBeamMatchesPhase(t *testing.T) {
	if !beamMatchesPhase("", "") || !beamMatchesPhase("default:v1", "") {
		t.Fatal("stock image")
	}
	if beamMatchesPhase("swarm-researcher", "") {
		t.Fatal("prepared image is not stock")
	}
	if !beamMatchesPhase("swarm-researcher", "swarm-researcher") || !beamMatchesPhase("Swarm-Researcher:v2", "swarm-researcher") {
		t.Fatal("name match")
	}
	pin := "swarm-researcher@sha256:" + strings.Repeat("ab", 32)
	if beamMatchesPhase("swarm-researcher", pin) || !beamMatchesPhase(pin, pin) {
		t.Fatal("pin")
	}
	r := []string{researcherRole}
	live := []core.Beam{{Alias: "plain", Roles: r}, {Alias: "ready", Phase: "swarm-researcher", Roles: r}, {Alias: "stock", Phase: "default:v1", Roles: r}, {Alias: "owner-roles", Phase: "default:v1"}, {Alias: "wildcard", Roles: []string{"*"}}}
	got := beamsForPhase(live, "swarm-researcher")
	if len(got) != 1 || got[0].Alias != "ready" {
		t.Fatalf("%+v", got)
	}
	stock := beamsForPhase(live, "")
	if len(stock) != 2 || stock[0].Alias != "plain" || stock[1].Alias != "stock" {
		t.Fatalf("stock %+v", stock)
	}
	stamped := stampCreatedPhase(live, map[string]struct{}{"plain": {}}, "swarm-researcher")
	if stamped[0].Phase != "swarm-researcher" || live[0].Phase != "" {
		t.Fatalf("stamp %+v original %+v", stamped[0], live[0])
	}
}

func TestAddBeamUsesPhase(t *testing.T) {
	var got []string
	c := &Supervisor{
		Client: &Client{transport: func(_ context.Context, args []string, _ time.Duration) (Result, error) {
			got = append([]string{}, args...)
			return Result{Stdout: "{\"id\":\"ready\",\"uuid\":\"u\"}\n"}, nil
		}},
		State: &State{Phase: "swarm-researcher", Region: "eu-central-1"},
	}
	b, err := c.createBeam(context.Background(), &createGate{}, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(got, " ")
	if !strings.Contains(joined, "--phase=swarm-researcher") || !strings.Contains(joined, "--region=eu-central-1") {
		t.Fatalf("args %s", joined)
	}
	if b.Phase != "swarm-researcher" {
		t.Fatalf("phase %q", b.Phase)
	}
}

func TestPhaseForNewBeam(t *testing.T) {
	c := &Supervisor{State: &State{Phase: "swarm-researcher"}, Experiment: &Experiment{Phase: "app-work"}, Run: &RunContext{}}
	if c.phaseForNewBeam() != "app-work" {
		t.Fatalf("run %q", c.phaseForNewBeam())
	}
	c.Run = nil
	if c.phaseForNewBeam() != "swarm-researcher" {
		t.Fatalf("controller %q", c.phaseForNewBeam())
	}
}
