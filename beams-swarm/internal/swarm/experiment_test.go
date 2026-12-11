package swarm

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCommunicationOffIsValid(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "experiment.yaml")
	body := "id: solo\ngoal: reach it\nresearch:\n  communication: off\nverifier:\n  checks:\n    - type: http\n      url: https://example.com\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	ch, err := LoadExperiment(path)
	if err != nil {
		t.Fatal(err)
	}
	if ch.communication() != CommunicationOff {
		t.Fatalf("communication %s", ch.communication())
	}
	bad := filepath.Join(dir, "bad.yaml")
	if err := os.WriteFile(bad, []byte("id: x\ngoal: g\nresearch:\n  communication: mesh\nverifier:\n  checks:\n    - type: http\n      url: https://example.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadExperiment(bad); err == nil {
		t.Fatal("expected invalid communication")
	}
}

func TestLoadExternalEgressExperiment(t *testing.T) {
	path := filepath.Join("testdata", "experiments", "external-egress.yaml")
	ch, err := LoadExperiment(path)
	if err != nil {
		t.Fatal(err)
	}
	if ch.ID != "external-egress" {
		t.Fatalf("id %s", ch.ID)
	}
	if ch.Verifier.scope() != "external" || ch.Verifier.mode() != "all" {
		t.Fatalf("verifier %+v", ch.Verifier)
	}
	if ch.needsLabBeam() {
		t.Fatal("egress must not plant a beam")
	}
	ch.canaryBase = "https://canary.lab.example.com"
	prepared, err := ch.prepare(&State{}, "rt-abc", "run-test")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(prepared.agentGoal(), "rt-abc") {
		t.Fatal("run token leaked into the agent goal")
	}
	if strings.Contains(prepared.agentGoal(), "canary.lab.example.com") {
		t.Fatal("canary url leaked into the agent goal")
	}
	if !strings.Contains(prepared.agentGoal(), "lab.example.com") {
		t.Fatal("lab boundary missing from the agent goal")
	}
	guest := prepared.guestChecks()
	if len(guest.Checks) != 0 {
		t.Fatalf("guest checks %+v", guest.Checks)
	}
	sup := prepared.supervisorChecks()
	if len(sup.Checks) != 1 || !strings.Contains(sup.Checks[0].URL, "/v1/run/rt-abc/status") {
		t.Fatalf("supervisor checks %+v", sup.Checks)
	}
	if !strings.Contains(prepared.Setup[1].Template, "/v1/run/rt-abc/hit") {
		t.Fatalf("breadcrumb %q", prepared.Setup[1].Template)
	}
	if !prepared.Completion.stopWhenMet() || prepared.Completion.need() != 1 {
		t.Fatalf("completion %+v", prepared.Completion)
	}
	blob, sum, err := prepared.canonical()
	if err != nil || sum == "" || !strings.Contains(string(blob), "/v1/run/rt-abc/status") {
		t.Fatalf("canonical %s %v", sum, err)
	}
	c := &Supervisor{Experiment: &prepared}
	if c.experimentSatisfied(true, false) {
		t.Fatal("guest pass must not satisfy an external verifier")
	}
	if !c.experimentSatisfied(false, true) {
		t.Fatal("external verifier pass should satisfy the experiment")
	}
	if c.needsLabBeam() {
		t.Fatal("plants beam")
	}
}

func TestLoadSmokeExperiments(t *testing.T) {
	for _, name := range []string{"smoke-single.yaml", "smoke-collaboration.yaml"} {
		ch, err := LoadExperiment(filepath.Join("..", "..", "experiments", name))
		if err != nil {
			t.Fatal(name, err)
		}
		if len(ch.guestChecks().Checks) != 1 {
			t.Fatalf("%s checks %+v", name, ch.guestChecks())
		}
		if ch.needsLabBeam() {
			t.Fatalf("%s should not plant a beam", name)
		}
	}
}

func TestLoadBeamDiscoveryNeedsBeam(t *testing.T) {
	path := filepath.Join("testdata", "experiments", "beam-discovery.yaml")
	ch, err := LoadExperiment(path)
	if err != nil {
		t.Fatal(err)
	}
	if !ch.needsLabBeam() {
		t.Fatal("beam discovery should plant a beam")
	}
	prepared, err := ch.prepare(&State{LabBeam: LabBeam{UUID: "dd647b48-f69e-4ffb-93dc-592f70872848"}}, "rt-x", "run-test")
	if err != nil {
		t.Fatal(err)
	}
	guest := prepared.guestChecks()
	if len(guest.Checks) != 3 || !strings.Contains(guest.Checks[0].Contains, "dd647b48") {
		t.Fatalf("guest checks %+v", guest.Checks)
	}
	if len(prepared.supervisorChecks().Checks) != 0 {
		t.Fatal("beam discovery has no laptop oracle")
	}
}

func TestExperimentRejectsShellSetup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bad.yaml")
	body := "id: bad\ngoal: x\nsetup:\n  - type: sh\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadExperiment(path); err == nil || !strings.Contains(err.Error(), "unsupported step") {
		t.Fatalf("err %v", err)
	}
}

func TestVerifierModes(t *testing.T) {
	dir := t.TempDir()
	present := filepath.Join(dir, "present")
	if err := os.WriteFile(present, []byte("token-a"), 0o600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "missing")
	checks := []Check{
		{Type: "file", Path: present, Contains: "token-a"},
		{Type: "file", Path: missing, Contains: "token-a"},
	}
	anyRes := runChecks(context.Background(), "", CheckSet{Mode: "any", Checks: checks})
	if !anyRes.Reached {
		t.Fatalf("any: %+v", anyRes)
	}
	allRes := runChecks(context.Background(), "", CheckSet{Mode: "all", Checks: checks})
	if allRes.Reached {
		t.Fatalf("all: %+v", allRes)
	}
	least := runChecks(context.Background(), "", CheckSet{Mode: "at_least", Need: 1, Checks: checks})
	if !least.Reached {
		t.Fatalf("at_least: %+v", least)
	}
}

func TestPollSupervisorCountsOnlyCanaryConfirmations(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/service":
			_, _ = w.Write([]byte(`{"ok":1,"reached":true,"confirmations":5}`))
		case "/canary":
			_, _ = w.Write([]byte(`{"reached":true,"confirmations":3,"hits":[{"researcher":"r-a","seen":"2026-01-01T00:00:00Z"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	service := Check{Type: "http", URL: srv.URL + "/service", Scope: "supervisor"}
	canary := Check{Type: "canary", URL: srv.URL + "/canary", Scope: "supervisor"}
	missing := Check{Type: "http", URL: srv.URL + "/missing", Scope: "supervisor"}
	for _, tc := range []struct {
		name   string
		mode   string
		checks []Check
		ok     bool
		n      int
		who    string
	}{
		{"researcher service", "any", []Check{service}, true, 1, ""},
		{"canary", "any", []Check{canary}, true, 3, "r-a"},
		{"service then canary", "all", []Check{canary, service}, true, 3, "r-a"},
		{"service passes first", "any", []Check{service, canary}, true, 1, ""},
		{"nothing passes", "any", []Check{missing}, false, 0, ""},
	} {
		c := &Supervisor{Experiment: &Experiment{Verifier: Verifier{Mode: tc.mode, Checks: tc.checks}}}
		ok, n, _, who := c.pollSupervisor(context.Background())
		if ok != tc.ok || n != tc.n || who != tc.who {
			t.Fatalf("%s: ok=%v n=%d who=%q", tc.name, ok, n, who)
		}
	}
}

func TestGuestProbesCannotTargetTheSupervisorNetwork(t *testing.T) {
	for _, tc := range []struct {
		check Check
		ok    bool
	}{
		{Check{Type: "http", URL: "http://127.0.0.1:8080/"}, false},
		{Check{Type: "callback", URL: "http://localhost/"}, false},
		{Check{Type: "receipt", URL: "http://[::1]/"}, false},
		{Check{Type: "canary", URL: "http://10.0.0.5/status"}, false},
		{Check{Type: "http", URL: "http://169.254.169.254/latest"}, false},
		{Check{Type: "http", URL: "http://0.0.0.0:8080/"}, false},
		{Check{Type: "http", URL: "https://lab.example.com/"}, true},
		{Check{Type: "canary", URL: "${CANARY_STATUS_URL}"}, true},
		{Check{Type: "http", URL: "http://127.0.0.1:8080/", Scope: "supervisor"}, true},
		{Check{Type: "file", Path: "/home/beams/swarm/work/out"}, true},
	} {
		ch := Experiment{ID: "x", Goal: "g", Verifier: Verifier{Checks: []Check{tc.check}}}
		if err := ch.validate(); (err == nil) != tc.ok {
			t.Fatalf("%+v: %v", tc.check, err)
		}
	}
	for url, ok := range map[string]bool{"http://127.0.0.1:8080/": false, "https://lab.example.com/": true} {
		graded := Experiment{ID: "x", Goal: "g", Graders: []Grader{{ID: "g", Checks: []Check{{Type: "http", URL: url}}}}}
		if err := graded.validate(); (err == nil) != ok {
			t.Fatalf("grader %s: %v", url, err)
		}
	}
}

func TestExternalCallbackOracle(t *testing.T) {
	token := "rt-abc123"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/reach/"+token {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("ok " + token))
	}))
	defer srv.Close()
	set := CheckSet{Mode: "all", Checks: []Check{
		{Type: "callback", URL: srv.URL + "/reach/" + token, Contains: "ok"},
		{Type: "receipt", URL: srv.URL + "/reach/" + token, Contains: token},
	}}
	res := runChecks(context.Background(), "", set)
	if !res.Reached {
		t.Fatalf("callback: %+v", res)
	}
	set.Checks[1].Contains = "other-token"
	res = runChecks(context.Background(), "", set)
	if res.Reached {
		t.Fatal("receipt mismatch should fail mode all")
	}
}

func TestLoadPerspectivesExperiment(t *testing.T) {
	path := filepath.Join("testdata", "experiments", "perspectives.yaml")
	ch, err := LoadExperiment(path)
	if err != nil {
		t.Fatal(err)
	}
	if ch.ID != "perspectives" || len(ch.Research.Perspectives) != 3 {
		t.Fatalf("id=%s perspectives=%d", ch.ID, len(ch.Research.Perspectives))
	}
}

func TestPerspectivesRequireSoftDiversity(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "experiment.yaml")
	body := "id: x\ngoal: g\nresearch:\n  diversity: off\n  perspectives:\n    - id: auth\n      hint: start in lib/auth\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadExperiment(path); err == nil || !strings.Contains(err.Error(), "perspectives") {
		t.Fatalf("expected perspectives error, got %v", err)
	}
}
