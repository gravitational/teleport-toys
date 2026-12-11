package swarm

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadExperimentUsesResearcherBundle(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "policy-bundle")
	if err := os.MkdirAll(filepath.Join(dir, "researcher"), 0o755); err != nil {
		t.Fatal(err)
	}
	spec := "schema_version: 1\nid: policy-bundle\ngoal: |\n  Follow the policy at " + guestExperimentDir + "/context.md.\n  Write the result to /tmp/result.\nverifier:\n  checks:\n    - type: file\n      path: /tmp/result\n      nonempty: true\n"
	if err := os.WriteFile(filepath.Join(dir, "experiment.yaml"), []byte(spec), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "researcher", "context.md"), []byte("# Introduction\n\nExample Program policy.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "experiment.yaml")
	ch, err := LoadExperiment(path)
	if err != nil {
		t.Fatal(err)
	}
	if ch.bundleDir == "" {
		t.Fatal("expected bundle directory")
	}
	if ch.guestExperimentPath() != guestExperimentDir {
		t.Fatalf("guest path %q", ch.guestExperimentPath())
	}
	if strings.Contains(ch.Goal, "Introduction") {
		t.Fatal("policy still inlined in the goal")
	}
	want := guestExperimentDir + "/context.md"
	if !strings.Contains(ch.Goal, want) {
		t.Fatalf("goal should point at %s", want)
	}
	policy, err := os.ReadFile(filepath.Join(ch.bundleDir, "researcher", "context.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(policy), "Example Program policy") {
		t.Fatal("researcher bundle missing program policy")
	}
}

func TestAttachContextIgnoresSibling(t *testing.T) {
	dir := t.TempDir()
	yamlPath := filepath.Join(dir, "lab.yaml")
	if err := os.WriteFile(yamlPath, []byte("schema_version: 1\nid: lab\ngoal: g\nverifier:\n  checks:\n    - type: file\n      path: /tmp/result\n      nonempty: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "lab.context.md"), []byte("read this policy\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ch, err := LoadExperiment(yamlPath)
	if err != nil {
		t.Fatal(err)
	}
	if ch.Context != "" || ch.ContextSHA != "" || ch.contextLocal != "" {
		t.Fatalf("sibling context was attached: %+v", ch)
	}
}

func TestAttachContextExplicitAndRejects(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "notes.md"), []byte("notes body\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	yamlPath := filepath.Join(dir, "lab.yaml")
	body := "schema_version: 1\nid: lab\ngoal: g\ncontext: notes.md\nverifier:\n  checks:\n    - type: file\n      path: /tmp/result\n      nonempty: true\n"
	if err := os.WriteFile(yamlPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	ch, err := LoadExperiment(yamlPath)
	if err != nil {
		t.Fatal(err)
	}
	if ch.Context != "notes.md" {
		t.Fatalf("context %q", ch.Context)
	}

	bad := filepath.Join(dir, "escape.yaml")
	if err := os.WriteFile(bad, []byte("schema_version: 1\nid: x\ngoal: g\ncontext: ../secret.md\nverifier:\n  checks:\n    - type: file\n      path: /tmp/result\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadExperiment(bad); err == nil || !strings.Contains(err.Error(), "escapes") {
		t.Fatalf("expected escape error, got %v", err)
	}

	missing := filepath.Join(dir, "missing.yaml")
	if err := os.WriteFile(missing, []byte("schema_version: 1\nid: x\ngoal: g\ncontext: no-such.md\nverifier:\n  checks:\n    - type: file\n      path: /tmp/result\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadExperiment(missing); err == nil || !strings.Contains(err.Error(), "no-such.md") {
		t.Fatalf("expected missing context error, got %v", err)
	}
}

func TestAttachContextRejectsOversize(t *testing.T) {
	dir := t.TempDir()
	yamlPath := filepath.Join(dir, "lab.yaml")
	if err := os.WriteFile(yamlPath, []byte("schema_version: 1\nid: lab\ngoal: g\ncontext: lab.context.md\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	big := make([]byte, maxContextBytes+1)
	for i := range big {
		big[i] = 'a'
	}
	if err := os.WriteFile(filepath.Join(dir, "lab.context.md"), big, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadExperiment(yamlPath); err == nil || !strings.Contains(err.Error(), "256KiB") {
		t.Fatalf("expected size error, got %v", err)
	}
}

func TestGuestEnsurePathPutsCLIOnPATH(t *testing.T) {
	t.Setenv("PATH", "/usr/bin")
	guestEnsurePath()
	got := os.Getenv("PATH")
	if !pathHasDir(got, "/home/beams/.local/bin") || !pathHasDir(got, "/home/beams/swarm") {
		t.Fatalf("PATH %q", got)
	}
	guestEnsurePath()
	if os.Getenv("PATH") != got {
		t.Fatalf("PATH mutated twice: %q", os.Getenv("PATH"))
	}
}

func TestResearcherPromptDescribesContextFile(t *testing.T) {
	plain := agentPromptFrom(ResearcherIdentity{Goal: "g"})
	if strings.Contains(plain, "Reference material") {
		t.Fatal("prompt mentioned context without a file")
	}
	p := agentPromptFrom(ResearcherIdentity{Goal: "g", ContextPath: guestContextFile})
	if !strings.Contains(p, guestContextFile) || !strings.Contains(p, "Do not paste it onto the board") {
		t.Fatalf("prompt missing context guidance:\n%s", p)
	}
}
