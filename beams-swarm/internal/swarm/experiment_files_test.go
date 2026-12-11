package swarm

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCreateAndResolveExperiment(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	path, err := CreateExperiment("my-test", "")
	if err != nil {
		t.Fatal(err)
	}
	if path != filepath.Join("experiments", "my-test.yaml") {
		t.Fatalf("path %s", path)
	}
	ch, err := LoadExperiment(path)
	if err != nil {
		t.Fatal(err)
	}
	if ch.ID != "my-test" || ch.Limits.Agents != 2 || ch.Context != "" || len(ch.Verifier.Checks) != 0 {
		t.Fatalf("%+v", ch)
	}
	if !ch.Research.Subagents.Enabled || ch.Research.Subagents.MaxConcurrent != 3 {
		t.Fatalf("subagents %+v", ch.Research.Subagents)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	for _, want := range []string{
		"One file. Put the whole brief in goal.",
		"Omit verifier unless you have a machine grade",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("template missing %q", want)
		}
	}
	if strings.Contains(body, "context:") {
		t.Fatal("new experiment must not declare a context sidecar")
	}
	got, err := ResolveExperiment("my-test")
	if err != nil || got != path {
		t.Fatalf("resolve %s %v", got, err)
	}
	if _, err := CreateExperiment("my-test", ""); err == nil {
		t.Fatal("expected existing file to be left alone")
	}
	if err := os.MkdirAll(filepath.Join("experiments", "bundle", "researcher"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join("experiments", "bundle", "experiment.yaml"), []byte("id: bundle\ngoal: g\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join("experiments", "bundle", "researcher", "policy.md"), []byte("policy\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	clone, err := CreateExperiment("copied", "my-test")
	if err != nil {
		t.Fatal(err)
	}
	if clone != filepath.Join("experiments", "copied.yaml") {
		t.Fatalf("flat clone path %s", clone)
	}
	cloned, err := LoadExperiment(clone)
	if err != nil || cloned.ID != "copied" {
		t.Fatalf("%+v %v", cloned, err)
	}
	bundleClone, err := CreateExperiment("from-bundle", "bundle")
	if err != nil {
		t.Fatal(err)
	}
	if bundleClone != filepath.Join("experiments", "from-bundle", "experiment.yaml") {
		t.Fatalf("bundle clone path %s", bundleClone)
	}
	if _, err := os.Stat(filepath.Join("experiments", "from-bundle", "researcher", "policy.md")); err != nil {
		t.Fatalf("clone missing researcher material: %v", err)
	}
	ids, err := ListExperiments()
	if err != nil || len(ids) != 4 {
		t.Fatalf("%v %v", ids, err)
	}
	if _, err := CreateExperiment("experiment", ""); err == nil {
		t.Fatal("expected reserved name to be rejected")
	}
	if _, err := CreateExperiment("../escape", ""); err == nil {
		t.Fatal("expected path name to be rejected")
	}
	if _, err := os.Stat(filepath.Join(dir, "escape")); !os.IsNotExist(err) {
		t.Fatal("rejected name wrote a file")
	}
}

func TestCreateExperimentWithOptionalBudget(t *testing.T) {
	root, _ := puffinEditFixture(t)
	t.Setenv("BEAM_SWARM_DIR", filepath.Dir(root))
	t.Setenv("BEAM_ALIAS", "")
	t.Setenv("BEAM_ID", "")
	t.Setenv("SWARM_CONTROLLER_BEAM", "")
	t.Chdir(filepath.Dir(root))
	for _, enabled := range []bool{false, true} {
		name := "direct"
		var budget *BudgetPolicyView
		if enabled {
			name, budget = "budgeted", &BudgetPolicyView{AgentBudgetUSD: 6}
		}
		path, err := CreateExperimentDraft(ExperimentDraft{ID: name, Goal: "Research puffins", Primary: "codex", PrimaryModel: "gpt-5.4", Budget: budget})
		if err != nil {
			t.Fatal(err)
		}
		ch, err := LoadExperiment(path)
		if err != nil || (ch.Research.Budget != nil) != enabled {
			t.Fatalf("optional budget: %+v %v", ch.Research.Budget, err)
		}
		if enabled && (ch.Research.Budget.AgentBudgetUSD != 6 || ch.Research.Budget.PricingFile != "../"+budgetEstimateFile || len(ch.Research.Budget.Models) == 0) {
			t.Fatalf("shared pricing not loaded: %+v", ch.Research.Budget)
		}
	}
}

func TestCreateExperimentDraftKeepsGoalInsideItsBlock(t *testing.T) {
	isolateLiveStore(t)
	goal := "  Find the token.\nid: injected\nlimits:\n  agents: 32\n# not a comment"
	path, err := CreateExperimentDraft(ExperimentDraft{ID: "draft", Goal: goal, Agents: 4, Deadline: "45m"})
	if err != nil {
		t.Fatal(err)
	}
	ch, err := LoadExperiment(path)
	if err != nil {
		t.Fatal(err)
	}
	if ch.ID != "draft" || ch.Limits.Agents != 4 || ch.Limits.Deadline != "45m" || !strings.Contains(ch.Goal, "id: injected") || !strings.Contains(ch.Goal, "# not a comment") {
		t.Fatalf("%+v", ch)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(raw), "id: injected") != strings.Count(ch.Goal, "id: injected") {
		t.Fatalf("injected keys escaped the goal:\n%s", raw)
	}
	if ch.Research.Subagents.Enabled {
		t.Fatal("dashboard drafts leave local workers off")
	}
	if !ch.Review.Required {
		t.Fatal("dashboard drafts default to human review")
	}
	if _, err := CreateExperimentDraft(ExperimentDraft{ID: "draft", Goal: "again"}); !errors.Is(err, errExperimentExists) {
		t.Fatalf("duplicate: %v", err)
	}
	if after, _ := os.ReadFile(path); string(after) != string(raw) {
		t.Fatal("duplicate create changed the existing file")
	}
	for _, bad := range []ExperimentDraft{
		{ID: "blank", Goal: "  "},
		{ID: "crowd", Goal: "g", Agents: 99},
		{ID: "late", Goal: "g", Deadline: "soon"},
		{ID: "../up", Goal: "g"},
	} {
		if _, err := CreateExperimentDraft(bad); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
	if ids, _ := ListExperiments(); len(ids) != 1 {
		t.Fatalf("rejected drafts wrote files: %v", ids)
	}
}

func TestCreateExperimentDraftOptionalFields(t *testing.T) {
	isolateLiveStore(t)
	path, err := CreateExperimentDraft(ExperimentDraft{
		ID: "checked", Goal: "Find it.", Judging: "automatic",
		Check:      &DraftCheck{Type: "file", Path: "/home/beams/swarm/work/result.txt", NonEmpty: true},
		StopOnPass: true, Confirmations: 2,
		Workers:       &DraftWorkers{MaxConcurrent: 2, MaxTotal: 4, MaxDepth: 1, Timeout: "3m"},
		Primary:       "claude",
		PrimaryModel:  "claude-opus-test",
		Fallback:      "codex",
		FallbackModel: "gpt-test",
		SetupFile:     &DraftSetupFile{Path: "/home/beams/lab/hint.txt", Contents: "look here\n"},
	})
	if err != nil {
		t.Fatal(err)
	}
	ch, err := LoadExperiment(path)
	if err != nil {
		t.Fatal(err)
	}
	if ch.Review.Required || len(ch.Verifier.Checks) != 1 || ch.Verifier.Checks[0].Path != "/home/beams/swarm/work/result.txt" {
		t.Fatalf("check %+v", ch.Verifier)
	}
	if !ch.Completion.stopWhenMet() || ch.Completion.need() != 2 {
		t.Fatalf("completion %+v", ch.Completion)
	}
	if !ch.Research.Subagents.Enabled || ch.Research.Subagents.MaxConcurrent != 2 {
		t.Fatalf("workers %+v", ch.Research.Subagents)
	}
	if ch.Runner.Primary.Provider != "claude" || ch.Runner.Primary.Model != "claude-opus-test" ||
		len(ch.Runner.Fallback) != 1 || ch.Runner.Fallback[0].Provider != "codex" || ch.Runner.Fallback[0].Model != "gpt-test" {
		t.Fatalf("runner %+v", ch.Runner)
	}
	if len(ch.Setup) != 1 || ch.Setup[0].Path != "/home/beams/lab/hint.txt" {
		t.Fatalf("setup %+v", ch.Setup)
	}
	if _, err := CreateExperimentDraft(ExperimentDraft{ID: "bad-judge", Goal: "g", Judging: "maybe"}); err == nil {
		t.Fatal("accepted unknown judging")
	}
}

func TestDashboardCreateExperimentIsLocalSameOriginOnly(t *testing.T) {
	isolateLiveStore(t)
	handler := DashboardHandler(&RunStore{root: t.TempDir()})
	post := func(body string, edit func(*http.Request)) int {
		r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7777/api/experiments", strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:50000"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "http://127.0.0.1:7777")
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		if edit != nil {
			edit(r)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w.Code
	}
	ok := `{"id":"web","goal":"Find it."}`
	for name, edit := range map[string]func(*http.Request){
		"remote client": func(r *http.Request) { r.RemoteAddr = "203.0.113.9:50000" },
		"rebound host":  func(r *http.Request) { r.Host = "attacker.example:7777" },
		"cross origin":  func(r *http.Request) { r.Header.Set("Origin", "https://attacker.example") },
		"cross site":    func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
		"form post":     func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") },
	} {
		if code := post(ok, edit); code != http.StatusForbidden && code != http.StatusUnsupportedMediaType {
			t.Fatalf("%s: %d", name, code)
		}
	}
	if ids, _ := ListExperiments(); len(ids) != 0 {
		t.Fatalf("rejected requests wrote %v", ids)
	}
	if code := post(`{"id":"web","goal":"g","verifier":{}}`, nil); code != http.StatusBadRequest {
		t.Fatalf("unknown field: %d", code)
	}
	if code := post(ok, nil); code != http.StatusCreated {
		t.Fatalf("create: %d", code)
	}
	if code := post(ok, nil); code != http.StatusConflict {
		t.Fatalf("duplicate: %d", code)
	}
}

func TestRepoExperimentsLoad(t *testing.T) {
	t.Chdir(filepath.Join("..", ".."))
	ids, err := ListExperiments()
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) == 0 {
		t.Fatal("no experiments in experiments/")
	}
	seen := map[string]string{}
	for _, id := range ids {
		path, err := ResolveExperiment(id)
		if err != nil {
			t.Fatal(err)
		}
		ch, err := LoadExperiment(path)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if ch.ID != id {
			t.Fatalf("%s catalog name %q != id %q", path, id, ch.ID)
		}
		if prev, ok := seen[ch.ID]; ok && prev != path {
			t.Fatalf("duplicate experiment id %q: %s and %s", ch.ID, prev, path)
		}
		seen[ch.ID] = path
	}
}

func TestResolveExperimentKeepsExplicitPath(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	path := filepath.Join(dir, "custom.yaml")
	body := strings.ReplaceAll(experimentTemplate, "__EXPERIMENT_ID__", "custom")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := ResolveExperiment(path)
	if err != nil || got != path {
		t.Fatalf("resolve %s %v", got, err)
	}
}

func TestOmittedMaxRoundsIsUnlimited(t *testing.T) {
	if (Experiment{Limits: Limits{Deadline: "14h"}}).maxRounds() != 0 {
		t.Fatal("omitted max_rounds must not become the old 40-round default")
	}
	if (Experiment{Limits: Limits{MaxRounds: 3}}).maxRounds() != 3 {
		t.Fatal("explicit max_rounds must stay")
	}
}
