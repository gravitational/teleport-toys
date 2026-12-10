package swarm

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAssignRunnersIsRepeatable(t *testing.T) {
	aliases := []string{"zeta", "alpha", "mu"}
	pop := Population{Seed: 42, Runners: []PopRunner{{Provider: "codex"}, {Provider: "claude"}}}
	a, err := assignRunners(aliases, pop)
	if err != nil {
		t.Fatal(err)
	}
	b, err := assignRunners(aliases, pop)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"alpha", "mu", "zeta"} {
		if a[name].Provider != b[name].Provider {
			t.Fatalf("%s %s vs %s", name, a[name].Provider, b[name].Provider)
		}
	}
	counts := Population{Runners: []PopRunner{{Provider: "codex", Count: 2}, {Provider: "claude", Count: 1}}}
	got, err := assignRunners(aliases, counts)
	if err != nil {
		t.Fatal(err)
	}
	n := map[string]int{}
	for _, spec := range got {
		n[spec.Provider]++
	}
	if n["codex"] != 2 || n["claude"] != 1 {
		t.Fatalf("counts %+v", n)
	}
	if _, err := assignRunners(aliases, Population{Runners: []PopRunner{{Provider: "codex", Count: 1}}}); err == nil {
		t.Fatal("expected count mismatch")
	}
}

func TestClaudeStreamSkipsThinking(t *testing.T) {
	p := ProviderSpec{Provider: "claude", Model: "opus"}
	ev, ok := parseClaudeStream(`{"type":"assistant","message":{"content":[{"type":"thinking","thinking":"secret"},{"type":"tool_use","name":"Bash"}]}}`, p)
	if !ok || ev.Type != "tool" || ev.Text != "Bash" {
		t.Fatalf("tool %+v ok=%v", ev, ok)
	}
	if strings.Contains(ev.Text, "secret") {
		t.Fatal("thinking leaked")
	}
	ev, ok = parseClaudeStream(`{"type":"result","result":"done","usage":{"input_tokens":3,"output_tokens":4},"total_cost_usd":1.5}`, p)
	if !ok || ev.Text != "done" || ev.Usage == nil || ev.Usage.InputTokens != 3 || ev.Usage.CostUSD != 1.5 {
		t.Fatalf("result %+v", ev)
	}
}

func TestProviderFailureIsInfrastructure(t *testing.T) {
	if providerUnavailable(nil, "I looked around and found nothing") {
		t.Fatal("a finished report is not a provider failure")
	}
	if !providerUnavailable(nil, "  ") {
		t.Fatal("empty output should fail over")
	}
	if providerUnavailable(context.DeadlineExceeded, "partial") {
		t.Fatal("turn deadline must not fail over")
	}
	if providerUnavailable(errExit("exit status 1"), "I found nothing useful") {
		t.Fatal("an answer with a non-zero exit is still an answer")
	}
}

type errExit string

func (e errExit) Error() string { return string(e) }

func TestProviderHealthQuorum(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "provider-health.json")
	noteProviderReport(path, "claude", "local", "beam-a")
	if providerDown(path, "claude") {
		t.Fatal("one beam-local failure opened the run circuit")
	}
	noteProviderReport(path, "claude", "provider unavailable", "beam-a")
	noteProviderReport(path, "claude", "provider unavailable", "beam-b")
	if providerDown(path, "claude") {
		t.Fatal("two beams opened the run circuit")
	}
	noteProviderReport(path, "claude", "provider unavailable", "beam-c")
	if !providerDown(path, "claude") {
		t.Fatal("three beams should open the run circuit")
	}
	wide := filepath.Join(dir, "wide.json")
	noteProviderReport(wide, "claude", "rate_limit", "beam-a")
	if !providerDown(wide, "claude") {
		t.Fatal("rate limit should open the run circuit immediately")
	}
	local := filepath.Join(dir, "local-only.json")
	noteProviderDown(local, "claude", "local")
	if !providerDown(local, "claude") {
		t.Fatal("the beam that failed should skip that provider")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
}

func TestRunnerChainDefaultsToBeamCLIs(t *testing.T) {
	c := &Supervisor{Experiment: &Experiment{}}
	chain := c.runnerChain("beam-a", "")
	if len(chain) != 2 || chain[0].Provider != "claude" || chain[1].Provider != "codex" {
		t.Fatalf("beam default chain %+v", chain)
	}
}

func TestRunnerChainKeepsExplicitFallback(t *testing.T) {
	c := &Supervisor{Experiment: &Experiment{Runner: RunnerSpec{
		Primary:  ProviderSpec{Provider: "claude"},
		Fallback: []ProviderSpec{{Provider: "codex"}},
	}}}
	chain := c.runnerChain("beam-a", "")
	if len(chain) != 2 || chain[0].Provider != "claude" || chain[1].Provider != "codex" {
		t.Fatalf("explicit chain %+v", chain)
	}
}

func TestIngestFailoverUsesQuorum(t *testing.T) {
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	rc, err := BeginRun("failover-quorum")
	if err != nil {
		t.Fatal(err)
	}
	health := rc.healthPath()
	line := func(id, from string) string {
		return `{"id":"` + id + `","kind":"RUNNER_FAILOVER","from":"` + from + `","text":"provider=codex model= next=claude reason=provider"}` + "\n"
	}
	if _, _, err := rc.ingestOutboxDurable([]byte(line("f1", "RESEARCHER-a")), "RESEARCHER-a"); err != nil {
		t.Fatal(err)
	}
	if providerDown(health, "codex") {
		t.Fatal("one failover opened the run circuit")
	}
	if _, _, err := rc.ingestOutboxDurable([]byte(line("f2", "RESEARCHER-b")), "RESEARCHER-b"); err != nil {
		t.Fatal(err)
	}
	if providerDown(health, "codex") {
		t.Fatal("two failovers opened the run circuit")
	}
	if _, _, err := rc.ingestOutboxDurable([]byte(line("f3", "RESEARCHER-c")), "RESEARCHER-c"); err != nil {
		t.Fatal(err)
	}
	if !providerDown(health, "codex") {
		t.Fatal("three failovers should open the run circuit")
	}
}
