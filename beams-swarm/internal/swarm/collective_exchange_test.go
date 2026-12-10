package swarm

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/core"
)

func TestCollectiveExchangeModes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "experiment.yaml")
	body := `schema_version: 1
id: collective
goal: learn together
research:
  communication: board
  artifacts: shared
  memory: experiment
  memory_namespace: collective-lab
verifier:
  checks:
    - type: file
      path: /tmp/result
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	ch, err := LoadExperiment(path)
	if err != nil {
		t.Fatal(err)
	}
	if ch.artifactSharing() != ArtifactShared {
		t.Fatalf("artifacts %q", ch.artifactSharing())
	}
	if ch.memoryMode() != MemoryExperiment || ch.memoryNamespace() != "collective-lab" {
		t.Fatalf("memory mode=%q namespace=%q", ch.memoryMode(), ch.memoryNamespace())
	}
}

func TestCollectiveExchangeDefaultsOff(t *testing.T) {
	ch := Experiment{ID: "clean-run"}
	if ch.artifactSharing() != ArtifactOff || ch.memoryMode() != MemoryOff {
		t.Fatalf("collective exchange must be opt in")
	}
}

func TestCollectiveExchangeRejectsUnsafeNamespace(t *testing.T) {
	ch := Experiment{
		SchemaVersion: 1,
		ID:            "x",
		Goal:          "g",
		Research:      Research{Memory: MemoryExperiment, MemoryNamespace: "../other"},
		Verifier:      Verifier{Checks: []Check{{Type: "file", Path: "/tmp/result"}}},
	}
	if err := ch.validate(); err == nil || !strings.Contains(err.Error(), "memory_namespace") {
		t.Fatalf("expected unsafe namespace error, got %v", err)
	}
}

func TestResearcherPromptDescribesEnabledCollectiveContext(t *testing.T) {
	p := agentPromptFrom(ResearcherIdentity{
		Goal:            "g",
		Artifacts:       ArtifactShared,
		Memory:          MemoryExperiment,
		MemoryNamespace: "lab",
	})
	for _, want := range []string{guestSharedDir, guestArtifactsDir, guestMemoryDir, "namespace lab"} {
		if !strings.Contains(p, want) {
			t.Fatalf("prompt missing %q", want)
		}
	}
}

func TestParseRemoteArtifactStamp(t *testing.T) {
	if stamp, ok := parseRemoteArtifactStamp("EMPTY\n"); ok || stamp != "" {
		t.Fatalf("empty stamp=%q ok=%v", stamp, ok)
	}
	const hash = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	got, ok := parseRemoteArtifactStamp("  " + hash + "  \n")
	if !ok || got != hash {
		t.Fatalf("got %q ok=%v", got, ok)
	}
	if stamp, ok := parseRemoteArtifactStamp("short"); ok || stamp != "" {
		t.Fatalf("short stamp=%q ok=%v", stamp, ok)
	}
}

func TestSyncSkipsUnchangedRemoteStamp(t *testing.T) {
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	rc, err := BeginRun("artifacts")
	if err != nil {
		t.Fatal(err)
	}
	rc.Members = []Member{
		{Beam: core.Beam{Alias: "alpha"}},
		{Beam: core.Beam{Alias: "beta"}},
	}
	const hash = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	var mu sync.Mutex
	var artifactScp int
	c := &Supervisor{
		Run:        rc,
		Experiment: &Experiment{Research: Research{Artifacts: ArtifactShared}},
		State:      &State{Beams: rc.Members},
		Client: &Client{transport: func(_ context.Context, args []string, _ time.Duration) (Result, error) {
			joined := strings.Join(args, " ")
			if strings.Contains(joined, "swarm-artifact-stamp") {
				return Result{Stdout: hash + "\n"}, nil
			}
			if slices.Contains(args, "scp") && strings.Contains(joined, guestArtifactsDir) {
				mu.Lock()
				artifactScp++
				mu.Unlock()
			}
			return Result{}, nil
		}},
	}
	if err := c.syncCollectiveArtifacts(context.Background()); err != nil {
		t.Fatal(err)
	}
	first := artifactScp
	if first == 0 {
		t.Fatal("expected initial artifact pull")
	}
	if err := c.syncCollectiveArtifacts(context.Background()); err != nil {
		t.Fatal(err)
	}
	if artifactScp != first {
		t.Fatalf("unchanged stamp re-copied artifacts: first=%d second_total=%d", first, artifactScp)
	}
}

func TestSyncPublishesBundlesWithoutPeerFanout(t *testing.T) {
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	rc, err := BeginRun("artifacts-pull")
	if err != nil {
		t.Fatal(err)
	}
	rc.Members = []Member{
		{Beam: core.Beam{Alias: "alpha"}},
		{Beam: core.Beam{Alias: "beta"}},
	}
	const hash = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	var mu sync.Mutex
	var srcScp, dstScp int
	c := &Supervisor{
		Run:        rc,
		Experiment: &Experiment{Research: Research{Artifacts: ArtifactShared}},
		State:      &State{Beams: rc.Members},
		Client: &Client{transport: func(_ context.Context, args []string, _ time.Duration) (Result, error) {
			joined := strings.Join(args, " ")
			if strings.Contains(joined, "swarm-artifact-stamp") {
				return Result{Stdout: hash + "\n"}, nil
			}
			if slices.Contains(args, "scp") && strings.Contains(joined, guestArtifactsDir) {
				mu.Lock()
				srcScp++
				mu.Unlock()
				return Result{}, nil
			}
			if slices.Contains(args, "scp") && strings.Contains(joined, guestSharedDir) {
				mu.Lock()
				dstScp++
				mu.Unlock()
				return Result{Code: 1, Stderr: "peer fanout must not run"}, fmt.Errorf("unexpected peer scp")
			}
			return Result{}, nil
		}},
	}
	if err := c.syncCollectiveArtifacts(context.Background()); err != nil {
		t.Fatal(err)
	}
	if srcScp == 0 {
		t.Fatal("expected controller to pull changed artifact sets")
	}
	if dstScp != 0 {
		t.Fatalf("controller still fanned artifacts out to peers: %d copies", dstScp)
	}
	manifests := loadAgentArtifactManifests(rc)
	if len(manifests) != 2 {
		t.Fatalf("manifests %+v", manifests)
	}
	first := srcScp
	if err := c.syncCollectiveArtifacts(context.Background()); err != nil {
		t.Fatal(err)
	}
	if srcScp != first {
		t.Fatalf("unchanged artifacts were pulled again: first=%d total=%d", first, srcScp)
	}
}
