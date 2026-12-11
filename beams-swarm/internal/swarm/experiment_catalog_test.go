package swarm

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveExperimentUsesControllerStoreFromOtherCwd(t *testing.T) {
	root := t.TempDir()
	t.Setenv("BEAM_SWARM_DIR", root)
	catalog := filepath.Join(root, experimentsDir)
	if err := os.MkdirAll(catalog, 0o700); err != nil {
		t.Fatal(err)
	}
	body := "id: stored-study\ngoal: g\n"
	if err := os.WriteFile(filepath.Join(catalog, "stored-study.yaml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	got, err := ResolveExperiment("stored-study")
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(catalog, "stored-study.yaml")
	if got != want {
		t.Fatalf("resolve %s, want %s", got, want)
	}
}

func TestDashboardCreateWritesControllerStore(t *testing.T) {
	root := t.TempDir()
	t.Setenv("BEAM_SWARM_DIR", root)
	t.Chdir(t.TempDir())
	path, err := CreateExperimentDraft(ExperimentDraft{ID: "controller-study", Goal: "Count to three."})
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(root, experimentsDir, "controller-study.yaml")
	if path != want {
		t.Fatalf("created %s, want %s", path, want)
	}
	if _, err := os.Stat(filepath.Join("experiments", "controller-study.yaml")); !os.IsNotExist(err) {
		t.Fatal("dashboard create wrote the process working directory")
	}
}
