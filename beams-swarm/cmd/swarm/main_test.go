package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/swarm"
)

func TestNewExperimentPrintsResolvableName(t *testing.T) {
	t.Chdir(t.TempDir())
	cmd := experimentNewCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"local-eval"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "swarm run local-eval") || strings.Contains(out.String(), "swarm run experiment") {
		t.Fatalf("output %q", out.String())
	}
	if _, err := os.Stat(filepath.Join("experiments", "local-eval.yaml")); err != nil {
		t.Fatal(err)
	}
}

func TestResetNeedsYes(t *testing.T) {
	cmd := resetCmd(&flags{})
	cmd.SetArgs(nil)
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("reset ran without confirmation: %v", err)
	}
}

func TestBenchmarkStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cmd := benchmarkCmd(&flags{})
	cmd.SetArgs([]string{"no-such-experiment", "--agents", "1"})
	if err := cmd.ExecuteContext(ctx); err != context.Canceled {
		t.Fatalf("benchmark ignored ctrl-c: %v", err)
	}
}

func TestSuiteSummaryReadsEvidenceWithoutClusterConfig(t *testing.T) {
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	if _, err := swarm.SaveSuiteResult(swarm.SuiteResult{SuiteID: "local", Trials: []swarm.SuiteTrial{{VariantID: "solo", InvalidReason: "setup"}}}); err != nil {
		t.Fatal(err)
	}
	cmd := suiteCmd(&flags{})
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"summary", "local"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "unavailable") || !strings.Contains(out.String(), "setup") || !strings.Contains(out.String(), "in progress or interrupted. Recorded trials: 1.") {
		t.Fatalf("summary %q", out.String())
	}
}

func TestSuiteShowDisclosesOrderAndMemoryWithoutStartingWork(t *testing.T) {
	t.Chdir("../..")
	dir := t.TempDir()
	t.Setenv("BEAM_SWARM_DIR", dir)
	cmd := suiteCmd(&flags{})
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"show", "runtime-ablation"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "12 trials; order=interleaved; memory=off") {
		t.Fatalf("suite input policies missing: %s", out.String())
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("preview created run/memory evidence: %v %v", entries, err)
	}
}

func TestAnnotateBlockerAndResolution(t *testing.T) {
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	rc, err := swarm.BeginRun("local-test")
	if err != nil {
		t.Fatal(err)
	}
	if err := rc.SaveRecord(swarm.RunRecord{RunID: rc.ID, Verdict: "none"}); err != nil {
		t.Fatal(err)
	}
	cmd := annotateCmd()
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetArgs([]string{rc.ID, "--blocker", "missing_input", "--note", "dataset absent"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	observations, err := swarm.LoadAnnotations(rc.ID)
	if err != nil || len(observations) != 1 {
		t.Fatalf("observations %+v err %v", observations, err)
	}
	cmd = annotateCmd()
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetArgs([]string{rc.ID, "--resolve-blocker", observations[0].ID, "--note", "dataset supplied"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	observations, _ = swarm.LoadAnnotations(rc.ID)
	if len(observations) != 2 || observations[1].Resolves != observations[0].ID {
		t.Fatalf("resolution %+v", observations)
	}
}

func TestCloneFailureLeavesNoPartialBundle(t *testing.T) {
	t.Chdir(t.TempDir())
	cmd := experimentNewCmd()
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs([]string{"incomplete", "--from", "does-not-exist"})
	if err := cmd.Execute(); err == nil {
		t.Fatal("missing source unexpectedly cloned")
	}
	if _, err := os.Stat(filepath.Join("experiments", "incomplete")); !os.IsNotExist(err) {
		t.Fatalf("partial clone remains: %v", err)
	}
	if _, err := os.Stat(filepath.Join("experiments", "incomplete.yaml")); !os.IsNotExist(err) {
		t.Fatalf("partial clone yaml remains: %v", err)
	}
}
