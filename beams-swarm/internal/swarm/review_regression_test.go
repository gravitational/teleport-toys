package swarm

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/core"
)

// Regressions from the runtime review. All use local files and fake processes.
func regressionRun(t *testing.T) *RunContext {
	t.Helper()
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	rc, err := BeginRun("local-review")
	if err != nil {
		t.Fatal(err)
	}
	if err := rc.SaveRecord(RunRecord{RunID: rc.ID, Started: time.Now().UTC().Format(time.RFC3339), Agents: 2}); err != nil {
		t.Fatal(err)
	}
	return rc
}

func TestRegressionFirstPassKeepsRunLive(t *testing.T) {
	rc := regressionRun(t)
	if err := rc.NoteFirstPass("alpha"); err != nil {
		t.Fatal(err)
	}
	store, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	if got := len(store.Live()); got != 1 {
		t.Fatalf("ongoing run vanished after first pass: live runs = %d, want 1", got)
	}
}

func TestRegressionBenchmarkUsesValidTrials(t *testing.T) {
	got := SummarizeTrials([]TrialResult{{Agents: 2, Success: true, Valid: true}, {Agents: 2, Success: false, Valid: false}})
	if summary := FormatBench(got); !strings.Contains(summary, "1/1 (100%)") {
		t.Fatalf("success rate must use valid trials: %s", summary)
	}
}

func TestRegressionTreeDigestTracksContents(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "notes.txt")
	when := time.Unix(1700000000, 0)
	if err := os.WriteFile(path, []byte("AAAA"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
	first, err := treeDigest(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("BBBB"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
	second, err := treeDigest(dir)
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("changed bytes with equal size and timestamp produced an unchanged tree digest")
	}
}

func TestRegressionCheckRejectsFailedExecution(t *testing.T) {
	if checkPassed(Check{Type: "exec", Contains: "ready"}, "ready", false, 0) {
		t.Fatal("failed execution accepted solely because output contained the expected text")
	}
}

func TestRegressionMissingFileIsNotNonempty(t *testing.T) {
	result := runChecks(context.Background(), "", CheckSet{Checks: []Check{{Type: "file", Path: filepath.Join(t.TempDir(), "missing.txt"), NonEmpty: true}}, Mode: "all"})
	if result.Reached {
		t.Fatal("missing file's error text was treated as nonempty evidence")
	}
}

func TestRegressionSoloSuiteIsSatisfiable(t *testing.T) {
	t.Chdir("../..")
	suite, err := LoadSuite("collaboration-ablation")
	if err != nil {
		t.Fatal(err)
	}
	trials, err := suite.Trials()
	if err != nil {
		t.Fatal(err)
	}
	for _, trial := range trials {
		if trial.Agents < trial.Experiment.Completion.need() {
			t.Fatalf("%s has %d agents but requires %d distinct confirmations", trial.TrialID, trial.Agents, trial.Experiment.Completion.need())
		}
	}
}

func TestRegressionTracePreservesPeerAuthor(t *testing.T) {
	rc := regressionRun(t)
	_, err := rc.Post(Message{Kind: KindAsk, From: "RESEARCHER-alpha", Text: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	path, err := BuildTrace(rc.ID)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var event TraceEvent
	if err := json.Unmarshal(data, &event); err != nil {
		t.Fatal(err)
	}
	if event.Researcher != "RESEARCHER-alpha" {
		t.Fatalf("peer author = %q, want RESEARCHER-alpha", event.Researcher)
	}
}

func TestRegressionTraceIsChronological(t *testing.T) {
	rc := regressionRun(t)
	later, _ := json.Marshal(JournalEvent{UTC: "2026-09-29T20:00:00Z", Kind: "start", Text: "later journal event", RunID: rc.ID})
	earlier, _ := json.Marshal(Message{UTC: "2026-09-29T19:00:00Z", Kind: KindAsk, From: "RESEARCHER-alpha", Text: "earlier board event", RunID: rc.ID})
	if err := os.WriteFile(rc.journalPath(), append(later, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rc.boardPath(), append(earlier, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	path, err := BuildTrace(rc.ID)
	if err != nil {
		t.Fatal(err)
	}
	events := readNDJSON[TraceEvent](path)
	if len(events) != 2 {
		t.Fatalf("events=%d", len(events))
	}
	if events[0].UTC > events[1].UTC {
		t.Fatal("trace puts later journal event before earlier board event")
	}
}

func TestRegressionBundleBytesChangeFingerprint(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "researcher"), 0700); err != nil {
		t.Fatal(err)
	}
	yaml := filepath.Join(dir, "experiment.yaml")
	if err := os.WriteFile(yaml, []byte("id: demo\ngoal: complete the local task\n"), 0600); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "researcher", "dataset.txt")
	if err := os.WriteFile(file, []byte("first dataset"), 0600); err != nil {
		t.Fatal(err)
	}
	ch, err := LoadExperiment(yaml)
	if err != nil {
		t.Fatal(err)
	}
	_, first, err := ch.canonical()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("second dataset"), 0600); err != nil {
		t.Fatal(err)
	}
	ch, err = LoadExperiment(yaml)
	if err != nil {
		t.Fatal(err)
	}
	_, second, err := ch.canonical()
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("different researcher bundle bytes have the same experiment fingerprint")
	}
}

func TestRegressionRunContextMembersConcurrent(t *testing.T) {
	rc := regressionRun(t)
	members := []Member{{Beam: core.Beam{Alias: "alpha", UUID: "u-alpha"}}}
	record := RunRecord{RunID: rc.ID, Members: members}
	if err := rc.SaveRecord(record); err != nil {
		t.Fatal(err)
	}
	rc, err := OpenRun(rc.ID)
	if err != nil {
		t.Fatal(err)
	}
	supervisor := &Supervisor{Run: rc}
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < 500; i++ {
			_ = rc.SaveRecord(record)
		}
	}()
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < 50000; i++ {
			_ = len(supervisor.agents())
		}
	}()
	close(start)
	wg.Wait()
}

func TestRegressionUsageAccumulatesAcrossRounds(t *testing.T) {
	dir := t.TempDir()
	tool := filepath.Join(dir, "claude")
	script := "#!/bin/sh\nprintf '%s\\n' '{\"type\":\"result\",\"result\":\"completed local task\",\"usage\":{\"input_tokens\":10,\"output_tokens\":1},\"total_cost_usd\":0.12}'\n"
	if err := os.WriteFile(tool, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	graded := 0
	out, err := runGuestRounds(ResearcherIdentity{Handle: "RESEARCHER-alpha", Alias: "alpha", Goal: "local task"}, "claude", "alpha", "u-alpha", "local task", guestRoundDeps{
		workDir: filepath.Join(dir, "work"), maxRounds: 2, turnTimeout: time.Second,
		runners: []ProviderSpec{{Provider: "claude"}},
		post:    func(Message) error { return nil }, sleep: func(time.Duration) {},
		grade: func(context.Context) Score {
			graded++
			verdict := VerdictFail
			if graded == 2 {
				verdict = VerdictPass
			}
			return Score{Verdict: verdict}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.Usage.TotalTokens != 22 {
		t.Fatalf("stored tokens = %d, want 22 for two 11-token rounds", out.Usage.TotalTokens)
	}
}

func TestRegressionCloneKeepsLegacyContext(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.MkdirAll("experiments", 0700); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join("experiments", "legacy.yaml")
	body := strings.ReplaceAll(experimentTemplate, "__EXPERIMENT_ID__", "legacy")
	if err := os.WriteFile(source, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join("experiments", "legacy.context.md"), []byte("reference dataset notes\n"), 0600); err != nil {
		t.Fatal(err)
	}
	path, err := CreateExperiment("clone", source)
	if err != nil {
		t.Fatal(err)
	}
	clone, err := LoadExperiment(path)
	if err != nil {
		t.Fatal(err)
	}
	if clone.contextLocal != "" || clone.Context != "" {
		t.Fatal("clone invented a context sidecar from a sibling file")
	}
}

func TestRegressionHeldRunCanResolveImplicitControl(t *testing.T) {
	rc := regressionRun(t)
	if _, err := rc.SaveControl(runControlHold, "operator_hold"); err != nil {
		t.Fatal(err)
	}
	found, err := resolveControlRun("")
	if err != nil {
		t.Fatalf("sole held run cannot be selected by resume without an id: %v", err)
	}
	if found.ID != rc.ID {
		t.Fatalf("selected %s, want %s", found.ID, rc.ID)
	}
}

func TestRegressionAnyScopeUsesPassingConfirmation(t *testing.T) {
	supervisor := &Supervisor{Experiment: &Experiment{Verifier: Verifier{Mode: "any", Checks: []Check{{Type: "file", Scope: "guest", Path: "/tmp/local-result"}, {Type: "file", Scope: "supervisor", Path: "/tmp/local-result"}}}}}
	if !supervisor.experimentSatisfied(true, false) {
		t.Fatal("fixture should satisfy any")
	}
	if got := supervisor.confirmationCount(1, 0); got != 1 {
		t.Fatalf("any-mode passing guest yields %d confirmations, want 1", got)
	}
}
