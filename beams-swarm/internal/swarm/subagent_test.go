package swarm

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSubagentPolicyDefaultsAndValidation(t *testing.T) {
	p := (SubagentPolicy{Enabled: true}).normalized()
	if p.MaxConcurrent != 3 || p.MaxTotal != 12 || p.MaxDepth != 1 || p.Timeout != "5m" {
		t.Fatalf("defaults %+v", p)
	}
	if err := validateSubagentPolicy(SubagentPolicy{Enabled: true, MaxConcurrent: 9}); err == nil {
		t.Fatal("expected max_concurrent validation")
	}
	if err := validateSubagentPolicy(SubagentPolicy{Enabled: true, MaxConcurrent: 3, MaxTotal: 2}); err == nil {
		t.Fatal("expected max_total validation")
	}
	if err := validateSubagentPolicy(SubagentPolicy{Enabled: true, Timeout: "bad"}); err == nil {
		t.Fatal("expected timeout validation")
	}
}

func TestResearcherPromptOnlyOffersDelegationWhenEnabled(t *testing.T) {
	plain := agentPromptFrom(ResearcherIdentity{Goal: "g"})
	if strings.Contains(plain, "swarm-guest delegate") {
		t.Fatal("delegation leaked into disabled prompt")
	}
	enabled := agentPromptFrom(ResearcherIdentity{Goal: "g", Subagents: SubagentPolicy{Enabled: true}})
	if !strings.Contains(enabled, "swarm-guest delegate --async") || !strings.Contains(enabled, "swarm-guest delegates") || !strings.Contains(enabled, "3 concurrent workers") {
		t.Fatalf("enabled prompt missing delegation instructions:\n%s", enabled)
	}
}

func TestStripAsyncDelegateArg(t *testing.T) {
	args, async := stripAsyncDelegateArg([]string{"--provider", "codex", "--async", "inspect", "candidate"})
	if !async {
		t.Fatal("async flag not detected")
	}
	if strings.Contains(strings.Join(args, " "), "--async") || strings.Join(args, " ") != "--provider codex inspect candidate" {
		t.Fatalf("args %q", args)
	}
}

func TestDelegateRunsIsolatedLocalWorkerAndHonorsTotalBudget(t *testing.T) {
	oldRun, oldWork := guestRunDir, guestWorkDir
	root := t.TempDir()
	guestRunDir = filepath.Join(root, "run")
	guestWorkDir = filepath.Join(root, "work")
	defer func() {
		guestRunDir = oldRun
		guestWorkDir = oldWork
	}()
	if err := os.MkdirAll(guestRunDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(guestWorkDir, 0o755); err != nil {
		t.Fatal(err)
	}

	script := filepath.Join(root, "worker.sh")
	body := "#!/bin/sh\nprintf 'delegated result\\n'\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := subagentConfig{
		RunID:   "run-test",
		Parent:  "alpha",
		Goal:    "global goal",
		Policy:  SubagentPolicy{Enabled: true, MaxConcurrent: 1, MaxTotal: 1, MaxDepth: 1, Timeout: "2s"},
		Runners: []ProviderSpec{{Argv: []string{script, "${PROMPT_FILE}"}}},
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(subagentConfigPath(), append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := guestDelegateCLI([]string{"inspect", "the", "fixture"}); err != nil {
		t.Fatal(err)
	}
	usage, count := subagentUsage("run-test")
	if count != 1 {
		t.Fatalf("count %d", count)
	}
	if usage.Attempts != 1 {
		t.Fatalf("usage %+v", usage)
	}
	if err := guestDelegateCLI([]string{"second", "task"}); err == nil || !strings.Contains(err.Error(), "budget exhausted") {
		t.Fatalf("second delegation err %v", err)
	}
	events, err := os.ReadFile(filepath.Join(guestWorkDir, "events.ndjson"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(events), "subagent_started") || !strings.Contains(string(events), "subagent_finished") {
		t.Fatalf("events %s", events)
	}
}

func TestLocalSubagentCannotUseGlobalPeerCommands(t *testing.T) {
	t.Setenv("BEAM_SWARM_SUBAGENT_DEPTH", "1")
	for _, cmd := range []string{"post", "peers", "inbox", "score", "work"} {
		if code := RunGuest([]string{cmd}); code == 0 {
			t.Fatalf("%s unexpectedly allowed", cmd)
		}
	}
}

func TestSubagentViewsTrackLifecycle(t *testing.T) {
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	rc, err := BeginRun("subagent-view")
	if err != nil {
		t.Fatal(err)
	}
	dir := rc.researcherDir("alpha")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "events.ndjson")
	for _, ev := range []RunnerEvent{
		{Type: "subagent_started", Text: "sub-1|codex|check candidate", Time: time.Now().UTC()},
		{Type: "subagent_finished", Text: "sub-1|codex|reproduced", Time: time.Now().UTC()},
		{Type: "subagent_started", Text: "sub-2|claude|challenge hypothesis", Time: time.Now().UTC()},
	} {
		appendEvent(path, ev)
	}
	got := subagentViews(readNDJSON[RunnerEvent](path))
	if len(got) != 2 {
		t.Fatalf("subagents %+v", got)
	}
	if got[0].State != "finished" || got[0].Result != "reproduced" {
		t.Fatalf("first %+v", got[0])
	}
	if got[1].State != "running" || got[1].Task != "challenge hypothesis" {
		t.Fatalf("second %+v", got[1])
	}
}

func TestResearcherPromptIncludesPeerConversationPrimitives(t *testing.T) {
	p := agentPromptFrom(ResearcherIdentity{Goal: "g", Communication: CommunicationBoard})
	for _, want := range []string{"post challenge --to", "post handoff --to", "Avoid the local minimum"} {
		if !strings.Contains(p, want) {
			t.Fatalf("prompt missing %q", want)
		}
	}
}
