package swarm

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDashboardYAMLCreateAndUpdatePreservesSource(t *testing.T) {
	isolateLiveStore(t)

	source := "# operator note\nid: yaml-study\ngoal: |\n  Inspect the release evidence.\nlimits:\n  agents: 2\n  deadline: 20m\nreview:\n  required: true\n"
	name, err := createExperimentYAML(source)
	if err != nil {
		t.Fatal(err)
	}
	if name != "yaml-study" {
		t.Fatalf("name %q", name)
	}
	view, err := readExperimentYAML(experimentsDir, name)
	if err != nil {
		t.Fatal(err)
	}
	if view.YAML != source || !strings.Contains(view.YAML, "# operator note") {
		t.Fatalf("source was rewritten:\n%s", view.YAML)
	}

	next := strings.Replace(source, "agents: 2", "agents: 4", 1)
	if err := updateExperimentYAML(experimentsDir, name, view.Revision, next); err != nil {
		t.Fatal(err)
	}
	after, err := readExperimentYAML(experimentsDir, name)
	if err != nil {
		t.Fatal(err)
	}
	if after.YAML != next || after.Revision == view.Revision {
		t.Fatalf("update did not preserve raw YAML")
	}
	ch, err := LoadExperiment(filepath.Join(experimentsDir, "yaml-study.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if ch.Limits.Agents != 4 {
		t.Fatalf("agents=%d", ch.Limits.Agents)
	}
}

func TestDashboardYAMLRejectsStaleRevisionAndRename(t *testing.T) {
	isolateLiveStore(t)

	source := "id: yaml-study\ngoal: inspect evidence\nlimits:\n  agents: 2\n  deadline: 20m\nreview:\n  required: true\n"
	if _, err := createExperimentYAML(source); err != nil {
		t.Fatal(err)
	}
	view, err := readExperimentYAML(experimentsDir, "yaml-study")
	if err != nil {
		t.Fatal(err)
	}
	if err := updateExperimentYAML(experimentsDir, "yaml-study", "stale", source); !errors.Is(err, errExperimentChanged) {
		t.Fatalf("stale revision err=%v", err)
	}
	rename := strings.Replace(source, "id: yaml-study", "id: renamed", 1)
	if err := updateExperimentYAML(experimentsDir, "yaml-study", view.Revision, rename); err == nil || !strings.Contains(err.Error(), "cannot be changed") {
		t.Fatalf("rename err=%v", err)
	}
}

func TestDashboardYAMLCreateValidatesAndDoesNotLeaveInvalidFiles(t *testing.T) {
	isolateLiveStore(t)

	bad := "id: broken\ngoal: test\nlimits:\n  agents: 999\n"
	if _, err := createExperimentYAML(bad); err == nil {
		t.Fatal("invalid experiment accepted")
	}
	if _, err := os.Stat(filepath.Join(experimentsDir, "broken.yaml")); !os.IsNotExist(err) {
		t.Fatalf("invalid file left behind: %v", err)
	}
}
