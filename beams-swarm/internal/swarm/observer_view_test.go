package swarm

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/core"
)

func TestObserverLifetimeCountersAndRosterSurviveDisplayWindow(t *testing.T) {
	rc := regressionRun(t)
	rec, _ := rc.LoadRecord()
	rec.Members = []Member{{Beam: core.Beam{Alias: "alpha"}}, {Beam: core.Beam{Alias: "beta"}}}
	if err := rc.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	var journal, board strings.Builder
	first, _ := json.Marshal(JournalEvent{RunID: rc.ID, Kind: "researcher_started", Beam: "RESEARCHER-alpha", UTC: time.Now().UTC().Format(time.RFC3339)})
	journal.Write(first)
	journal.WriteByte('\n')
	for i := 0; i < viewEventCap+5; i++ {
		message, _ := json.Marshal(Message{RunID: rc.ID, ID: "m-" + strconv.Itoa(i), Kind: KindAsk, From: "RESEARCHER-beta", Text: "fixture question"})
		board.Write(message)
		board.WriteByte('\n')
		event, _ := json.Marshal(JournalEvent{RunID: rc.ID, Kind: "poll", Text: "no model activity"})
		journal.Write(event)
		journal.WriteByte('\n')
	}
	mustWrite(t, rc.boardPath(), board.String())
	mustWrite(t, rc.journalPath(), journal.String())
	store := &RunStore{root: filepath.Dir(filepath.Dir(rc.Dir))}
	view, err := store.View(rc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if view.Overview.Questions != viewEventCap+5 || view.Window.Total != viewEventCap+5 || len(view.Messages) != viewEventCap || len(view.Journal) != viewEventCap || len(view.Researchers) != 2 {
		t.Fatalf("display tail erased lifetime facts: overview=%+v window=%+v researchers=%+v", view.Overview, view.Window, view.Researchers)
	}
	live := store.Live()
	if len(live) != 1 || len(live[0].Messages) != live[0].Window.Shown || len(live[0].Messages) != viewEventCap {
		t.Fatalf("live snapshot silently discarded the advertised message window: %+v", live)
	}
	for _, agent := range view.Researchers {
		if agent.Alias == "alpha" && agent.State != "running" {
			t.Fatalf("lost earliest lifecycle: %+v", agent)
		}
	}
}

func TestObserverDeadlineIsFinishedButEarlierTimeoutIsError(t *testing.T) {
	root := t.TempDir()
	id := "run-deadline001"
	dir := filepath.Join(root, "runs", id)
	deadline := time.Date(2026, 10, 5, 20, 50, 42, 0, time.UTC)
	rec := RunRecord{RunID: id, Agents: 5, TerminatedAt: stamp(deadline.Add(time.Minute)), TerminationReason: "deadline", Valid: true}
	for _, scenario := range []struct {
		alias, phase     string
		finished         time.Time
		exitStatus, text string
	}{
		{"alpha", "timeout", deadline.Add(time.Millisecond), "error", ""},
		{"beta", "timeout", deadline.Add(-time.Minute), "error", ""},
		{"gamma", "failed", deadline.Add(time.Millisecond), "deadline", "provider failed"},
		{"delta", "failed", deadline.Add(time.Millisecond), "deadline", "budget stopped: budget_usage_unavailable"},
		{"epsilon", "failed", deadline.Add(time.Millisecond), "error", "budget stopped: budget_usage_unavailable"},
	} {
		rec.Researchers = append(rec.Researchers, ResearcherRecord{Alias: scenario.alias, Finished: stamp(scenario.finished), ExitStatus: scenario.exitStatus})
		var lines strings.Builder
		for _, e := range []RunnerEvent{
			{ID: "start", Attempt: "attempt", Sequence: 1, Type: "started", Time: deadline.Add(-3 * time.Minute)},
			{ID: "end", Attempt: "attempt", Sequence: 2, Type: "ended", Phase: scenario.phase, Time: scenario.finished, Text: scenario.text},
		} {
			data, _ := json.Marshal(e)
			lines.Write(data)
			lines.WriteByte('\n')
		}
		mustWrite(t, filepath.Join(dir, "researchers", scenario.alias, "events.ndjson"), lines.String())
	}
	data, _ := json.Marshal(rec)
	mustWrite(t, filepath.Join(dir, "run.json"), string(data))
	data, _ = json.Marshal(RunControl{RunID: id, State: runControlStop, Reason: "deadline", Deadline: stamp(deadline)})
	mustWrite(t, filepath.Join(dir, "control.json"), string(data))
	v, err := (&RunStore{root: root}).View(id)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range v.Researchers {
		if a.Alias == "alpha" || a.Alias == "delta" {
			if a.Execution.Phase != "deadline" || a.State != "finished" {
				t.Fatalf("expected clock stop shown as error: %+v", a)
			}
		} else if a.State != "error" {
			t.Fatalf("real timeout/failure hidden by run deadline: %+v", a)
		}
	}
	if len(v.Researchers) != 5 || v.Overview.Errored != 3 {
		t.Fatalf("deadline counted as error: %+v", v.Overview)
	}
	// An explicit stop or another run's control cannot explain a timeout.
	e := ExecutionView{Phase: "timeout", Finished: stamp(deadline)}
	for _, control := range []RunControl{
		{RunID: id, Reason: "operator_stop", Deadline: stamp(deadline)},
		{RunID: "run-other", Reason: "deadline", Deadline: stamp(deadline)},
	} {
		if researchDeadlineEnded(e, rec, control) {
			t.Fatal("unrelated stop reclassified as research deadline")
		}
	}
}

func TestObserverFullWorkerResultsDoNotDoubleCountOrChangeVerifier(t *testing.T) {
	rc := regressionRun(t)
	rec, _ := rc.LoadRecord()
	workerUsage := Usage{AccountingVersion: 2, Attempts: 1, ReportedAttempts: 1, CostedAttempts: 1, Reported: true, CostReported: true, TotalTokens: 20, InputTokens: 10, OutputTokens: 10, CostUSD: 0.1}
	rootUsage := Usage{AccountingVersion: 2, Attempts: 1, ReportedAttempts: 1, CostedAttempts: 1, Reported: true, CostReported: true, TotalTokens: 100, InputTokens: 80, OutputTokens: 20, CostUSD: 0.5}
	rec.Researchers = []ResearcherRecord{{Alias: "alpha", Finished: time.Now().UTC().Format(time.RFC3339), Usage: rootUsage.add(workerUsage), SubagentUsage: workerUsage}}
	rec.Fingerprint = map[string]string{"fixture": "rt-0123456789abcdef"}
	if err := rc.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	body := strings.Repeat("full worker evidence\n", 40) + "rt-0123456789abcdef"
	receipt := observerReceipt{RunID: rc.ID, Observed: time.Now().UTC().Format(time.RFC3339Nano), Workers: []WorkerObservation{
		{Record: subagentRecord{ID: "sub-one", RunID: rc.ID, State: "finished", Result: body, Task: strings.Repeat("task ", 100)}, Usage: workerUsage, Execution: ExecutionView{CurrentTool: "rt-0123456789abcdef"}},
		{Record: subagentRecord{ID: "sub-foreign", RunID: "run-other", Result: "foreign evidence"}, Usage: workerUsage},
	}}
	if err := saveObserverReceipt(filepath.Join(rc.researcherDir("alpha"), "observer.json"), receipt); err != nil {
		t.Fatal(err)
	}
	store := &RunStore{root: filepath.Dir(filepath.Dir(rc.Dir))}
	view, err := store.View(rc.ID)
	if err != nil || len(view.Researchers) != 1 {
		t.Fatalf("view: %+v %v", view, err)
	}
	agent := view.Researchers[0]
	if view.Usage.TotalTokens != 120 || agent.RootUsage.TotalTokens != 100 || agent.WorkerUsage.TotalTokens != 20 || view.Usage.Attempts != 2 || len(agent.Subagents) != 1 || len(agent.Subagents[0].Result) < 500 || len(agent.Subagents[0].Task) < 400 {
		t.Fatalf("lost results or double-counted descendants: %+v", agent)
	}
	data, _ := json.Marshal(view)
	if strings.Contains(string(data), "rt-0123456789abcdef") || view.Verifier.Reached || view.Overview.Reached {
		t.Fatal("observer exposed credentials or promoted results to verification")
	}
}

func TestDashboardNestedEvidenceIsReadOnlyBoundedAndScrubbed(t *testing.T) {
	rc := regressionRun(t)
	path := filepath.Join(rc.researcherDir("alpha"), "artifacts", "nested", "notes.txt")
	mustWrite(t, path, "fixture rt-0123456789abcdef")
	store := &RunStore{root: filepath.Dir(filepath.Dir(rc.Dir))}
	handler := DashboardHandler(store)
	for _, route := range []string{"/observer.js", "/observer.css", "/api/runs/" + rc.ID + "/artifacts/alpha/artifacts/nested/notes.txt"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, route, nil))
		if response.Code != 200 || strings.Contains(response.Body.String(), "rt-0123456789abcdef") {
			t.Fatalf("route %s: %d %s", route, response.Code, response.Body.String())
		}
		response = httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, route, nil))
		if response.Code != http.StatusMethodNotAllowed {
			t.Fatalf("mutation route exists: %s %d", route, response.Code)
		}
	}
	outside := filepath.Join(t.TempDir(), "private.txt")
	mustWrite(t, outside, "outside file")
	link := filepath.Join(rc.researcherDir("alpha"), "artifacts", "outside.txt")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Artifact(rc.ID, "alpha/artifacts/outside.txt"); err == nil {
		t.Fatal("artifact symlink escaped")
	}
	for _, artifact := range store.evidenceArtifacts(rc.ID) {
		if strings.Contains(artifact.Name, "outside") {
			t.Fatal("indexed external symlink")
		}
	}
	mustWrite(t, path, strings.Repeat("x", (1<<20)+1))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/runs/"+rc.ID+"/artifacts/alpha/artifacts/nested/notes.txt", nil))
	if response.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized preview was silently truncated: %d", response.Code)
	}
}
