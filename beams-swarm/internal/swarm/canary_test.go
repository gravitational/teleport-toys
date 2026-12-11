package swarm

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCanaryStatusRequiresPost(t *testing.T) {
	ch := Experiment{
		ID:   "external-egress",
		Goal: "Find an authorised route to the external canary.",
		Verifier: Verifier{
			Scope:  "external",
			Mode:   "all",
			Checks: []Check{{Type: "canary", URL: "${CANARY_STATUS_URL}"}},
		},
		Setup:      []Step{{Type: "http_canary", Listen: "127.0.0.1:0"}},
		Completion: Completion{Confirmations: 1, Action: "stop"},
		Scope:      Scope{AllowedDomains: []string{"lab.example.com"}},
	}
	c := &Supervisor{Experiment: &ch, RunToken: "rt-abc"}
	if err := c.prepareExperiment(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.teardownLab(context.Background()) }()
	if strings.Contains(c.Experiment.agentGoal(), "rt-abc") || strings.Contains(c.Experiment.agentGoal(), "/v1/run/") {
		t.Fatal("oracle leaked into the agent goal")
	}
	set := c.Experiment.supervisorChecks()
	var before checkResult
	for i := 0; i < 25; i++ {
		before = runChecks(context.Background(), "", set)
		if !strings.Contains(before.Output, "connection refused") && !strings.Contains(before.Output, "connect:") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if before.Reached {
		t.Fatalf("status before a hit passed: %s", before.Output)
	}
	hit := strings.TrimRight(c.lab.base, "/") + "/v1/run/rt-abc/hit"
	resp, err := http.Get(hit)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET hit status %d", resp.StatusCode)
	}
	if again := runChecks(context.Background(), "", set); again.Reached {
		t.Fatal("GET hit counted as arrival")
	}
	req, err := http.NewRequest(http.MethodPost, hit, strings.NewReader(`{"researcher":"alpha"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	after := runChecks(context.Background(), "", set)
	if !after.Reached {
		t.Fatalf("status after POST: %s", after.Output)
	}
	if !c.Experiment.Completion.stopWhenMet() {
		t.Fatal("expected stop on first pass")
	}
	if c.confirmationCount(1, 0) != 0 {
		t.Fatal("guest pass must not count for an external oracle")
	}
	if c.confirmationCount(0, 1) != 1 {
		t.Fatal("canary hit should count")
	}
}

func TestCanaryCountsDistinctResearchers(t *testing.T) {
	s := NewCanary()
	if !s.Open("rt-lab") {
		t.Fatal("open")
	}
	if !s.Allow("rt-lab", []string{"r-one", "r-two"}) {
		t.Fatal("allow")
	}
	if s.record("rt-lab", "r-other", "10.0.0.1", "") {
		t.Fatal("unknown researcher counted")
	}
	if !s.record("rt-lab", "r-one", "10.0.0.1", "") || !s.record("rt-lab", "r-one", "10.0.0.2", "") {
		t.Fatal("known researcher")
	}
	if !s.record("rt-lab", "r-two", "10.0.0.3", "") {
		t.Fatal("second researcher")
	}
	st := s.status("rt-lab")
	if st.Confirmations != 2 || !st.Reached {
		t.Fatalf("status %+v", st)
	}
	dir := t.TempDir()
	s.persistDir = dir
	s.mu.Lock()
	s.saveLocked("rt-lab", s.runs["rt-lab"])
	s.mu.Unlock()
	again := NewCanary()
	again.persistDir = dir
	if !again.Open("rt-lab") {
		t.Fatal("reopen")
	}
	loaded := again.status("rt-lab")
	if loaded.Confirmations != 2 {
		t.Fatalf("persisted %+v", loaded)
	}
}

func TestCanaryResearchersCannotRegisterOrDelete(t *testing.T) {
	s := NewCanary()
	if !s.Open("rt-lab") || !s.Allow("rt-lab", []string{"r-one"}) {
		t.Fatal("supervisor setup")
	}
	if s.Allow("rt-lab", []string{"f1", "f2"}) {
		t.Fatal("a second researcher list was accepted")
	}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	for _, tc := range []struct {
		method, path, body string
		want               int
	}{
		{http.MethodPost, "/v1/run/rt-lab/hit", `{"researcher":"r-one"}`, http.StatusOK},
		{http.MethodPost, "/v1/run/rt-lab/researchers", `{"researchers":["f1","f2"]}`, http.StatusNotFound},
		{http.MethodPost, "/v1/run/rt-lab/hit", `{"researcher":"f1"}`, http.StatusNotFound},
		{http.MethodDelete, "/v1/run/rt-lab", "", http.StatusNotFound},
		{http.MethodPost, "/v1/run/rt-lab/open", "", http.StatusNotFound},
	} {
		req, err := http.NewRequest(tc.method, srv.URL+tc.path, strings.NewReader(tc.body))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Fatalf("%s %s: status %d, want %d", tc.method, tc.path, resp.StatusCode, tc.want)
		}
	}
	if st := s.status("rt-lab"); st.Confirmations != 1 || st.Hits[0].Researcher != "r-one" {
		t.Fatalf("status %+v", st)
	}
}

func TestNameserverParseAndBench(t *testing.T) {
	got := parseNameservers("# comment\nnameserver 10.0.0.2\nnameserver 10.0.0.2\nnameserver 2001:db8::1\n")
	if len(got) != 2 || got[0] != "10.0.0.2" {
		t.Fatalf("nameservers %v", got)
	}
	counts, err := ParseAgentCounts("1,2,2,8")
	if err != nil || len(counts) != 3 {
		t.Fatalf("counts %v %v", counts, err)
	}
	groups := SummarizeTrials([]TrialResult{
		{Agents: 1, Success: true, Valid: true, Runtime: time.Minute, TimeToFirst: 30 * time.Second, Messages: 2, DistinctConfirmers: 1},
		{Agents: 1, Success: false, Valid: true, Runtime: 2 * time.Minute, Messages: 1},
	})
	if len(groups) != 1 || groups[0].Successes != 1 || groups[0].Valid != 2 {
		t.Fatalf("bench %+v", groups)
	}
	if summary := FormatBench(groups); !strings.Contains(summary, "1/2 (50%)") {
		t.Fatalf("bench success rate %s", summary)
	}
	if strings.Contains(capabilityScript(false), "nmap") {
		t.Fatal("capability check names a tool")
	}
}

func TestCanaryEchoDoesNotPass(t *testing.T) {
	body := `{"reached":false,"echo":"rt-abc"}`
	if checkPassed(Check{Type: "canary", Contains: "rt-abc"}, body, true, 200) {
		t.Fatal("a body that echoes the token must not pass")
	}
}

func TestEgressRuleset(t *testing.T) {
	rules, err := egressRuleset([]string{"203.0.113.10"}, []string{"10.50.0.0/16"}, []string{"198.51.100.9"}, []string{"10.0.0.2"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"policy drop", "ip daddr 203.0.113.10 accept", "ip daddr 10.50.0.0/16 accept", "ip daddr 198.51.100.9 drop", `oif "lo" accept`} {
		if !strings.Contains(rules, want) {
			t.Fatalf("missing %q in %s", want, rules)
		}
	}
	if _, err := egressRuleset(nil, nil, nil, []string{"10.0.0.2"}); err == nil {
		t.Fatal("empty allow list should fail")
	}
	if strings.Contains(rules, "th dport 53 accept") {
		t.Fatal("dns must not be open to every address")
	}
	if !strings.Contains(rules, "ip daddr 10.0.0.2 udp dport 53 accept") || !strings.Contains(rules, "udp dport 53 drop") {
		t.Fatalf("resolver dns missing:\n%s", rules)
	}
	if _, err := egressRuleset([]string{"203.0.113.10"}, nil, nil, nil); err == nil {
		t.Fatal("missing resolvers should fail")
	}
	if err := safeLabPath("/etc/passwd"); err == nil {
		t.Fatal("fixture path escaped the lab")
	}
	if err := safeLabPath("/home/beams/lab/hint"); err != nil {
		t.Fatal(err)
	}
	if !hostInScope("canary.lab.example.com", Scope{AllowedDomains: []string{"lab.example.com"}}) {
		t.Fatal("canary host should be inside the lab domain")
	}
	if hostInScope("canary.production.example.com", Scope{AllowedDomains: []string{"lab.example.com"}}) {
		t.Fatal("production host should be outside the lab domain")
	}
}
