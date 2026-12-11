package swarm

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func suiteFixture(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "experiment.yaml")
	mustWrite(t, path, `schema_version: 1
id: engineering-fixture
goal: Produce a local result file.
research:
  memory: experiment
  memory_namespace: engineering-fixture
limits:
  agents: 2
  deadline: 5m
verifier:
  checks:
    - type: file
      path: /tmp/result.txt
      nonempty: true
`)
	return path
}

func TestSuitePairsSeedsInterleavesAndOverridesBoundedPolicies(t *testing.T) {
	root := t.TempDir()
	t.Setenv("BEAM_SWARM_DIR", root)
	base := suiteFixture(t)
	codex := Population{Runners: []PopRunner{{Provider: "codex"}}}
	mixed := Population{Runners: []PopRunner{{Provider: "codex", Count: 1}, {Provider: "claude", Count: 1}}}
	workers := SubagentPolicy{Enabled: true, MaxConcurrent: 1, MaxTotal: 2, MaxDepth: 1, Timeout: "1m"}
	suite := Suite{ID: "fixture", Experiment: base, Repeats: 2, Variants: []SuiteVariant{
		{ID: "codex", Population: &codex},
		{ID: "mixed", Population: &mixed, Subagents: &workers, Deadline: "4m"},
	}}
	trials, err := suite.Trials()
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, trial := range trials {
		ids = append(ids, trial.TrialID)
		if trial.Experiment.memoryMode() != MemoryOff {
			t.Fatal("benchmark inherited evolving memory by default")
		}
		if trial.Experiment.Population.Seed != trial.Seed {
			t.Fatal("allocation not paired with trial seed")
		}
		if trial.VariantID == "mixed" && (!trial.Experiment.Research.Subagents.Enabled || trial.Experiment.Limits.Deadline != "4m") {
			t.Fatal("policy overrides lost")
		}
	}
	if !reflect.DeepEqual(ids, []string{"codex-001", "mixed-001", "mixed-002", "codex-002"}) || trials[0].Seed != 1 || trials[1].Seed != 1 || trials[2].Seed != 2 || trials[3].Seed != 2 {
		t.Fatalf("unpaired/duplicate seeds or grouped variants: ids=%v trials=%+v", ids, trials)
	}
	// An override must not mutate the source population or another repeat.
	trials[0].Experiment.Population.Runners[0].Provider = "changed"
	if codex.Runners[0].Provider != "codex" || trials[3].Experiment.Population.Runners[0].Provider != "codex" {
		t.Fatal("trial inputs alias each other")
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatalf("preview changed storage: %v %v", entries, err)
	}
	suite.Variants[0].Population = &Population{Runners: []PopRunner{{Provider: "pi"}}}
	if _, err := suite.Trials(); err == nil {
		t.Fatal("third provider accepted")
	}
	suite.Variants[0].Population = &Population{Runners: []PopRunner{{Provider: "codex", Count: 1}}}
	if _, err := suite.Trials(); err == nil {
		t.Fatal("population mismatch survived pre-provisioning validation")
	}
	suite.Variants[0].Population = &codex
	suite.Variants[1].Subagents = &SubagentPolicy{Enabled: true, MaxConcurrent: 100}
	if _, err := suite.Trials(); err == nil {
		t.Fatal("unbounded local workers accepted")
	}
}

func TestBundledRuntimeSuiteUsesOnlyBeamProvidersAndBoundedWorkers(t *testing.T) {
	t.Chdir("../..")
	suite, err := LoadSuite("runtime-ablation")
	if err != nil {
		t.Fatal(err)
	}
	trials, err := suite.Trials()
	if err != nil || len(trials) != 12 || suite.MemoryPolicy != "off" || suite.Order != "interleaved" {
		t.Fatalf("bundled suite: %+v %v", suite, err)
	}
	for _, trial := range trials {
		for _, runner := range trial.Experiment.Population.Runners {
			if runner.Provider != "claude" && runner.Provider != "codex" {
				t.Fatal("third provider in runtime fixture")
			}
		}
		if trial.Experiment.Research.Subagents.Enabled && trial.Experiment.Research.Subagents.MaxTotal != 2 {
			t.Fatal("worker bounds changed")
		}
	}
}

func TestFrozenSuiteMemorySharesBaselineWithoutLearningBetweenTrials(t *testing.T) {
	root := t.TempDir()
	t.Setenv("BEAM_SWARM_DIR", root)
	input := filepath.Join(root, "memory", "engineering-fixture", "notes.md")
	mustWrite(t, input, "original memory")
	suite := Suite{ID: "fixture", Experiment: suiteFixture(t), Repeats: 2, MemoryPolicy: "frozen", Variants: []SuiteVariant{{ID: "one"}}}
	trials, err := suite.Trials()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "suites")); !os.IsNotExist(err) {
		t.Fatal("validation froze inputs")
	}
	trials, err = FreezeSuiteMemory(suite.ID, trials)
	if err != nil {
		t.Fatal(err)
	}
	if trials[0].MemoryInputSHA == "" || trials[0].MemoryInputDir != trials[1].MemoryInputDir {
		t.Fatal("trials did not share a single baseline")
	}
	mustWrite(t, input, "later trial output")
	data, err := os.ReadFile(filepath.Join(trials[1].MemoryInputDir, "notes.md"))
	hash, hashErr := treeDigest(trials[1].MemoryInputDir)
	if err != nil || string(data) != "original memory" || hashErr != nil || hash != trials[0].MemoryInputSHA {
		t.Fatal("later outputs changed frozen inputs")
	}
	link := filepath.Join(root, "memory", "engineering-fixture", "linked.md")
	if err := os.Symlink(input, link); err != nil {
		t.Fatal(err)
	}
	if _, err := FreezeSuiteMemory("other", trials); err == nil {
		t.Fatal("snapshot accepted linked input")
	}
}

func TestSuiteFirstPassSummaryDisclosesSuccessfulTimingCoverage(t *testing.T) {
	result := SuiteResult{Trials: []SuiteTrial{
		{VariantID: "fixture", Valid: true, Success: true, FirstPassMS: 1000},
		{VariantID: "fixture", Valid: true, Success: true, FirstPassMS: 3000},
		{VariantID: "fixture", Valid: true, Success: true},
		{VariantID: "fixture", Valid: true, FirstPassMS: 500},
		{VariantID: "fixture", Success: true, FirstPassMS: 1},
	}}
	rows := SummarizeSuite(result)
	if rows[0].MedianFirstPass != 2*time.Second || rows[0].FirstPassTrials != 2 || rows[0].Successes != 3 {
		t.Fatalf("invalid/missing timings biased median: %+v", rows[0])
	}
	summary := FormatSuiteSummary(rows)
	if !strings.Contains(summary, "first_pass") || !strings.Contains(summary, "first-pass timing: 2/3 successful valid trials") {
		t.Fatalf("timing coverage not disclosed: %s", summary)
	}
}
