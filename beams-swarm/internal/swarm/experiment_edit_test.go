package swarm

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func editPtr[T any](value T) *T { return &value }

func puffinEditFixture(t *testing.T) (string, []byte) {
	t.Helper()
	root := t.TempDir()
	pricing, err := os.ReadFile(filepath.Join("..", "..", "budget-estimate.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(root, "budget-estimate.yaml"), string(pricing))
	data, err := os.ReadFile(filepath.Join("..", "..", "experiments", "puffin.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(root, "experiments"), data
}

func TestEditPuffinPreservesPricingAndUneditedConfiguration(t *testing.T) {
	root, data := puffinEditFixture(t)
	data = append(data, []byte("\n# Custom extension\ncustom_note: keep this\nsetup:\n  - type: file\n    path: /home/beams/swarm/work/hint.txt\n    template: secret fixture\n")...)
	data = []byte(strings.Replace(string(data), "  primary:\n", "  primary:\n    effort: high\n", 1))
	path := filepath.Join(root, "puffin.yaml")
	mustWrite(t, path, string(data))
	before, err := LoadExperiment(path)
	if err != nil {
		t.Fatal(err)
	}
	goal := "Find a puffin photo.\nrunner:\n  primary: injected"
	err = updateExperiment(root, "puffin", ExperimentUpdate{
		Revision: experimentRevision(data), Goal: &goal, Agents: editPtr(20), Deadline: editPtr("4m"), MaxRounds: editPtr(0),
		Primary: &RunnerUpdate{Provider: "codex", Model: "gpt-5.4"},
		Budget:  &BudgetPolicyView{AgentBudgetUSD: 6},
	})
	if err != nil {
		t.Fatal(err)
	}
	after, err := LoadExperiment(path)
	if err != nil {
		t.Fatal(err)
	}
	if after.Goal != goal || after.Limits.Deadline != "4m" || after.Limits.MaxRounds != 0 || after.Research.Budget.AgentBudgetUSD != 6 || after.Runner.Primary.Effort != "high" {
		t.Fatalf("edited configuration: %+v", after)
	}
	if !reflect.DeepEqual(before.Research.Budget.Models, after.Research.Budget.Models) || !reflect.DeepEqual(before.Setup, after.Setup) || !reflect.DeepEqual(before.Runner.Fallback, after.Runner.Fallback) || !reflect.DeepEqual(before.Verifier, after.Verifier) || before.Research.Summary != after.Research.Summary {
		t.Fatal("an unrelated experiment setting was changed")
	}
	updated, _ := os.ReadFile(path)
	for _, fragment := range []string{"# Custom extension", "custom_note: keep this", "pricing_file: ../budget-estimate.yaml", "# One research pass"} {
		if !strings.Contains(string(updated), fragment) {
			t.Fatalf("lost comment/extension: %s", fragment)
		}
	}
	if strings.Contains(string(updated), "input_usd_per_million:") {
		t.Fatal("UI save expanded the pricing reference into inline rates")
	}
}

func TestEditExperimentRejectsStaleOrInvalidChangesWithoutWriting(t *testing.T) {
	root, data := puffinEditFixture(t)
	path := filepath.Join(root, "puffin.yaml")
	mustWrite(t, path, string(data))
	for _, patch := range []ExperimentUpdate{
		{Revision: "stale", Goal: editPtr("new")},
		{Goal: editPtr("new")},
		{Revision: experimentRevision(data), Goal: editPtr(" ")},
		{Revision: experimentRevision(data), Agents: editPtr(33)},
		{Revision: experimentRevision(data), Deadline: editPtr("0m")},
		{Revision: experimentRevision(data), MaxRounds: editPtr(-1)},
		{Revision: experimentRevision(data), Primary: &RunnerUpdate{Provider: "invalid", Model: "new"}},
		{Revision: experimentRevision(data), Primary: &RunnerUpdate{Provider: "codex", Model: "unpriced-model"}},
		{Revision: experimentRevision(data), Budget: &BudgetPolicyView{AgentBudgetUSD: 0}},
	} {
		if err := updateExperiment(root, "puffin", patch); err == nil {
			t.Fatalf("accepted invalid patch: %+v", patch)
		}
		after, _ := os.ReadFile(path)
		if string(after) != string(data) {
			t.Fatal("rejected patch changed the file")
		}
	}
	if err := updateExperiment(root, "../puffin", ExperimentUpdate{}); !errors.Is(err, errNoExperiment) {
		t.Fatalf("path traversal: %v", err)
	}
}

func TestEditExperimentCanDisableAndReenableBudgetWithoutDisablingSummary(t *testing.T) {
	root, data := puffinEditFixture(t)
	path := filepath.Join(root, "puffin.yaml")
	mustWrite(t, path, string(data))
	pricingPath := filepath.Join(filepath.Dir(root), budgetEstimateFile)
	pricing, _ := os.ReadFile(pricingPath)
	if err := os.Remove(pricingPath); err != nil {
		t.Fatal(err)
	}
	if err := updateExperiment(root, "puffin", ExperimentUpdate{Revision: experimentRevision(data), BudgetEnabled: editPtr(false)}); err != nil {
		t.Fatal(err)
	}
	unbudgeted, err := LoadExperiment(path)
	if err != nil || unbudgeted.Research.Budget != nil || !unbudgeted.Research.Summary.Enabled {
		t.Fatalf("unbudgeted summary configuration: %+v %v", unbudgeted.Research, err)
	}
	updated, _ := os.ReadFile(path)
	if strings.Contains(string(updated), "budget:") || strings.Contains(string(updated), "pricing_file:") {
		t.Fatal("disabled budget left a pricing dependency")
	}
	mustWrite(t, pricingPath, string(pricing))
	if err := updateExperiment(root, "puffin", ExperimentUpdate{Revision: experimentRevision(updated), BudgetEnabled: editPtr(true), Budget: &BudgetPolicyView{AgentBudgetUSD: 7}}); err != nil {
		t.Fatal(err)
	}
	reenabled, err := LoadExperiment(path)
	if err != nil || reenabled.Research.Budget == nil || reenabled.Research.Budget.AgentBudgetUSD != 7 || len(reenabled.Research.Budget.Models) == 0 || !reenabled.Research.Summary.Enabled {
		t.Fatalf("reenabled budget: %+v %v", reenabled.Research, err)
	}
}

func TestEditExperimentBundlesAndLinks(t *testing.T) {
	root := t.TempDir()
	body := strings.ReplaceAll(experimentTemplate, "__EXPERIMENT_ID__", "bundle")
	path := filepath.Join(root, "bundle", "experiment.yaml")
	mustWrite(t, path, body)
	mustWrite(t, filepath.Join(root, "bundle", "researcher", "instructions.txt"), "keep me")
	if err := updateExperiment(root, "bundle", ExperimentUpdate{Revision: experimentRevision([]byte(body)), Goal: editPtr("updated goal")}); err != nil {
		t.Fatal(err)
	}
	asset, _ := os.ReadFile(filepath.Join(root, "bundle", "researcher", "instructions.txt"))
	if string(asset) != "keep me" {
		t.Fatal("bundle contents changed")
	}
	out := filepath.Join(t.TempDir(), "outside.yaml")
	mustWrite(t, out, body)
	if err := os.Symlink(out, filepath.Join(root, "linked.yaml")); err != nil {
		t.Fatal(err)
	}
	if err := updateExperiment(root, "linked", ExperimentUpdate{Revision: experimentRevision([]byte(body)), Goal: editPtr("overwrite")}); err == nil {
		t.Fatal("edited catalog link")
	}
	outside, _ := os.ReadFile(out)
	if string(outside) != body {
		t.Fatal("changed outside file")
	}
}

func TestDashboardEditExperimentUsesSameOriginAndRevisionChecks(t *testing.T) {
	isolateLiveStore(t)
	path, err := CreateExperimentDraft(ExperimentDraft{ID: "web", Goal: "original", Primary: "codex", Model: "chosen-model", Fallback: "claude", FallbackModel: "fallback-model"})
	if err != nil {
		t.Fatal(err)
	}
	ch, err := LoadExperiment(path)
	if err != nil || ch.Runner.Primary.Model != "chosen-model" || ch.Runner.Fallback[0].Model != "fallback-model" {
		t.Fatalf("models not saved: %+v %v", ch.Runner, err)
	}
	detail, err := experimentDetail(experimentsDir, "web")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(ExperimentUpdate{Revision: detail.Revision, Goal: editPtr("edited")})
	h := DashboardHandler(&RunStore{root: t.TempDir()})
	patch := func(body string, modify func(*http.Request)) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPatch, "http://127.0.0.1:7777/api/experiments/web", strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:50000"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "http://127.0.0.1:7777")
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		if modify != nil {
			modify(r)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	for _, modify := range []func(*http.Request){
		func(r *http.Request) { r.Header.Set("Origin", "https://attacker.example") },
		func(r *http.Request) { r.RemoteAddr = "203.0.113.2:50000" },
		func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") },
	} {
		w := patch(string(body), modify)
		if w.Code != 403 && w.Code != 415 {
			t.Fatalf("unsafe edit: %d %s", w.Code, w.Body)
		}
	}
	if w := patch(`{"revision":"unused","argv":["unsafe"]}`, nil); w.Code != 400 {
		t.Fatalf("unknown field: %d", w.Code)
	}
	if w := patch(string(body), nil); w.Code != 200 || !strings.Contains(w.Body.String(), `"goal":"edited"`) {
		t.Fatalf("edit: %d %s", w.Code, w.Body)
	}
	if w := patch(string(body), nil); w.Code != 409 {
		t.Fatalf("stale overwrite: %d %s", w.Code, w.Body)
	}
}
