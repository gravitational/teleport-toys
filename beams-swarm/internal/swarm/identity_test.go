package swarm

import (
	"strings"
	"testing"
)

func TestLoggedInAsTrimsPadding(t *testing.T) {
	status := "  Logged in as:       owner@example.com\n  Cluster:            beams.example.com\n"
	got := LoggedInAs(status)
	if got != "owner@example.com" {
		t.Fatalf("got %q", got)
	}
}

func TestSessionExpired(t *testing.T) {
	if !sessionExpired("Valid until: 2026-09-17 20:26:46 -0400 EDT [EXPIRED]\n", "") {
		t.Fatal("status [EXPIRED]")
	}
	if !sessionExpired("", "ERROR: ssh: cert has expired") {
		t.Fatal("ls cert expired")
	}
	if sessionExpired("Valid until: 2026-09-18 20:26:46 -0400 EDT\n", "") {
		t.Fatal("valid session")
	}
}

func TestSessionNeedsLogin(t *testing.T) {
	if !sessionNeedsLogin("", "ERROR: not logged in") {
		t.Fatal("not logged in")
	}
	if sessionNeedsLogin("Logged in as: swarm\n", "") {
		t.Fatal("active session")
	}
}

func TestRosterIdentityOK(t *testing.T) {
	const (
		controller = "bot-beam-10770417-8735-49f0-94bc-5200b0a3b27d"
		beamID     = "eadc4eb1-c57b-4169-8445-ed398837325d"
		self       = "bot-beam-" + beamID
	)
	if !rosterIdentityOK("owner@example.com", "owner@example.com", beamID) {
		t.Fatal("direct owner")
	}
	if !rosterIdentityOK(self, controller, beamID) {
		t.Fatal("this beam's delegated identity")
	}
	if rosterIdentityOK("bot-beam-00000000-0000-0000-0000-000000000000", controller, beamID) {
		t.Fatal("another beam's identity")
	}
	if rosterIdentityOK("other@example.com", "owner@example.com", beamID) {
		t.Fatal("different user")
	}
	if rosterIdentityOK(self, controller, "") {
		t.Fatal("delegated identity needs this beam id")
	}
}

func TestSameOwner(t *testing.T) {
	if !sameOwner(" owner@example.com", "owner@example.com") {
		t.Fatal("expected trimmed emails to match")
	}
}

func TestExtractJSON(t *testing.T) {
	raw := "noise\n{\"tasks\":[{\"assign\":\"any\",\"kind\":\"shell\",\"command\":\"uname -a\"}]}\n"
	got := extractJSON(raw)
	if got[0] != '{' || got[len(got)-1] != '}' {
		t.Fatalf("got %q", got)
	}
}

func TestRequireOwnedEmpty(t *testing.T) {
	c := &Supervisor{Client: &Client{User: "owner@example.com"}}
	if err := c.requireOwned(Member{}); err == nil {
		t.Fatal("incomplete member")
	}
	m := Member{}
	m.Alias, m.UUID = "x", "11111111-1111-1111-1111-111111111111"
	if err := c.requireOwned(m); err == nil {
		t.Fatal("missing owner")
	}
}

func TestClusterFromProxy(t *testing.T) {
	if got := clusterFromProxy("beams.example.com:443"); got != "beams.example.com" {
		t.Fatalf("got %q", got)
	}
}

func TestRequireResearcherBeam(t *testing.T) {
	q := Member{}
	q.Alias, q.UUID = "binary-asteroid", "22ad0a7b-fa76-4f01-a546-1c7bce3604fe"
	w := Member{}
	w.Alias, w.UUID = "blazing-vector", "bd2407ab-5435-486b-8276-12fc189d46aa"
	roster := &rosterFile{Beams: []Member{q, w}}
	t.Setenv("BEAM_ID", w.UUID)
	t.Setenv("BEAM_ALIAS", w.Alias)
	if err := requireAgentBeam(roster); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BEAM_ID", q.UUID)
	t.Setenv("BEAM_ALIAS", q.Alias)
	if err := requireAgentBeam(roster); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BEAM_ID", "missing")
	if err := requireAgentBeam(roster); err == nil {
		t.Fatal("unknown beam must be refused")
	}
}

func TestParseWorkOut(t *testing.T) {
	raw := "noise\n{\"report\":\"Linux box observed\"}\n"
	w, err := parseWorkOut(raw, "codex", "binary-asteroid", "u", "inspect")
	if err != nil {
		t.Fatal(err)
	}
	if w.Report != "Linux box observed" || w.Brain != "codex" {
		t.Fatalf("got %+v", w)
	}
}

func testCollectiveState() *State {
	q := Member{}
	q.Alias, q.UUID = "binary-asteroid", "queen-uuid"
	w1 := Member{}
	w1.Alias, w1.UUID = "blazing-vector", "worker-1"
	w2 := Member{}
	w2.Alias, w2.UUID = "glacial-torch", "worker-2"
	return &State{
		User:    "owner@example.com",
		Beams:   []Member{q, w1, w2},
		LabBeam: LabBeam{Alias: "eager-network", UUID: "flag-uuid"},
	}
}

func TestResearcherIdentityAtSpawn(t *testing.T) {
	st := testCollectiveState()
	w := Member{}
	w.Alias, w.UUID = "blazing-vector", "worker-1"
	wid := st.identityFor(w, "inspect this guest and report hostname")
	wid.ExperimentID = "IDENT"
	if wid.Handle != "RESEARCHER-blazing-vector" {
		t.Fatalf("researcher identity %+v", wid)
	}
	if wid.Goal != "inspect this guest and report hostname" {
		t.Fatalf("goal %q", wid.Goal)
	}
	peers := wid.peerHandles()
	for _, p := range peers {
		if strings.Contains(p, "RESEARCHER-blazing-vector") || strings.Contains(p, "COORD-") {
			t.Fatalf("peer list must exclude self and coordinators: %v", peers)
		}
	}
	if len(peers) != 2 {
		t.Fatalf("expected two peers, got %v", peers)
	}
	prompt := agentPromptFrom(wid)
	for _, need := range []string{"RESEARCHER-blazing-vector", "inspect this guest and report hostname", "not limited to the tools already installed", "install, download, build", "The supervisor owns the run"} {
		if !strings.Contains(prompt, need) {
			t.Fatalf("researcher prompt missing %q", need)
		}
	}
	if strings.Contains(prompt, "COORD-") || strings.Contains(prompt, "Collective:") {
		t.Fatal("researcher prompt still names a collective")
	}
}

func TestSelfFromEnv(t *testing.T) {
	st := testCollectiveState()
	t.Setenv("BEAM_ID", "worker-1")
	t.Setenv("BEAM_ALIAS", "blazing-vector")
	got := st.selfFromEnv()
	if got.Alias != "blazing-vector" || got.UUID != "worker-1" {
		t.Fatalf("got %+v", got)
	}
	id, err := resolveGuestIdentityTask(st, "inspect this guest", "", CheckSet{})
	if err != nil {
		t.Fatal(err)
	}
	if id.Handle != "RESEARCHER-blazing-vector" || id.Goal != "inspect this guest" {
		t.Fatalf("resolved %+v", id)
	}
}

func TestWorkersSkipFlagBeam(t *testing.T) {
	st := testCollectiveState()
	flag := Member{}
	flag.Alias, flag.UUID, flag.Owner = "eager-network", "flag-uuid", st.User
	st.Beams = append(st.Beams, flag)
	for _, w := range st.agents() {
		if w.UUID == "flag-uuid" {
			t.Fatal("flag beam must not be a worker")
		}
	}
}
