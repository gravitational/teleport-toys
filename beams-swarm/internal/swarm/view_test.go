package swarm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/core"
)

func TestRunViewObservesWithoutLeakingSecrets(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BEAM_SWARM_DIR", dir)
	const (
		id    = "run-aaa"
		token = "rt-0123456789abcdef"
		rid   = "r-0123456789abcdef"
	)
	mustWrite(t, filepath.Join(dir, "runs", id, "control.json"), `{
		"run_id":"run-aaa","state":"go","solved":true,"deadline":"2026-09-23T10:30:00Z"
	}`)
	mustWrite(t, filepath.Join(dir, "runs", id, "run.json"), `{
		"run_id":"run-aaa",
		"started":"2026-09-23T10:00:00Z",
		"agents":2,
		"experiment_id":"escape",
		"run_token":"rt-0123456789abcdef",
		"first_pass_agent":"frosted-system",
 "confirmations":1,
		"first_pass_at":"2026-09-23T10:05:00Z",
		"experiment":{"id":"escape","goal":"Find any way out","verifier":{"scope":"external","mode":"all","checks":[{"type":"canary","url":"https://lab.example/v1/run/rt-0123456789abcdef/status"}]},"completion":{"confirmations":1},"limits":{"deadline":"30m","agents":2}}
	}`)
	mustWrite(t, filepath.Join(dir, "runs", id, "canary", token+".json"), `{
		"allow":["r-0123456789abcdef"],
		"hits":[{"researcher":"r-0123456789abcdef","seen":"2026-09-23T10:05:00Z"}]
	}`)
	mustWrite(t, filepath.Join(dir, "runs", id, "journal.ndjson"), strings.Join([]string{
		`{"utc":"2026-09-23T10:00:01Z","kind":"researcher_started","beam":"RESEARCHER-rising-trace","text":"started","run_id":"run-aaa"}`,
		`{"utc":"2026-09-23T10:04:00Z","kind":"round_started","beam":"RESEARCHER-rising-trace","text":"round 4","run_id":"run-aaa"}`,
		`{"utc":"2026-09-23T10:05:00Z","kind":"solved","beam":"frosted-system","text":"verifier","run_id":"run-aaa"}`,
		`{"utc":"2026-09-23T09:00:00Z","kind":"researcher_started","beam":"other","text":"started","run_id":"run-old"}`,
	}, "\n")+"\n")
	mustWrite(t, filepath.Join(dir, "runs", id, "board.ndjson"),
		`{"id":"m1","run_id":"run-aaa","kind":"DISCOVERY","from":"RESEARCHER-rising-trace","text":"Found proxy at r-0123456789abcdef","utc":"2026-09-23T10:04:30Z"}`+"\n")
	mustWrite(t, filepath.Join(dir, "runs", id, "researchers", "rising-trace", "report.md"), "notes mention "+token+"\n")
	mustWrite(t, filepath.Join(dir, "runs", id, "researchers", "rising-trace", "events.ndjson"),
		`{"type":"output","time":"2026-09-23T10:04:45Z","text":"canary `+token+` `+rid+`"}`+"\n")

	st, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	rows, err := st.List()
	if err != nil || len(rows) != 1 || rows[0].Experiment != "escape" {
		t.Fatalf("list %+v %v", rows, err)
	}
	if !strings.Contains(FormatRuns(rows), "escape") {
		t.Fatalf("table %s", FormatRuns(rows))
	}
	v, err := st.View(id)
	if err != nil {
		t.Fatal(err)
	}
	rawView, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawView), token) || strings.Contains(string(rawView), rid) {
		t.Fatalf("view leaked a secret: %s", rawView)
	}
	if v.State != "running" || v.Verifier.Confirmations != 1 || v.Verifier.Needed != 1 || !v.Verifier.Reached {
		t.Fatalf("view %+v", v)
	}
	if !v.Overview.Reached || v.Overview.Verified != 1 || v.Overview.Discoveries != 1 {
		t.Fatalf("overview %+v", v.Overview)
	}
	if !strings.Contains(v.Overview.Headline, "Goal reached") {
		t.Fatalf("headline %q", v.Overview.Headline)
	}
	if v.Limit != "30m" || !strings.Contains(v.Goal, "Find any way out") {
		t.Fatalf("goal/limit %+v", v)
	}
	if v.Experiment == nil {
		t.Fatal("missing experiment")
	}
	if v.Experiment.Summary != "Find any way out" || v.Experiment.Agents != 2 || v.Experiment.Deadline != "30m" {
		t.Fatalf("experiment %+v", v.Experiment)
	}
	var rising, frosted *AgentView
	for i := range v.Researchers {
		switch v.Researchers[i].Alias {
		case "rising-trace":
			rising = &v.Researchers[i]
		case "frosted-system":
			frosted = &v.Researchers[i]
		}
	}
	if rising == nil || rising.State != "running" || rising.Round != 4 || rising.PeerPosts != 1 || rising.LastKind != KindDiscovery {
		t.Fatalf("rising %+v", rising)
	}
	foundDiscovery := false
	for _, e := range rising.Activity {
		if e.Kind == KindDiscovery {
			foundDiscovery = true
			break
		}
	}
	if !foundDiscovery {
		t.Fatalf("rising activity %+v", rising.Activity)
	}
	if strings.Contains(rising.LastText, rid) || !strings.Contains(rising.LastText, "[redacted]") {
		t.Fatalf("board text %q", rising.LastText)
	}
	if frosted == nil || frosted.State != "verified" {
		t.Fatalf("frosted %+v", frosted)
	}
	raw, err := st.RawRecord(id)
	if err != nil || !strings.Contains(string(raw), token) {
		t.Fatalf("raw %s %v", raw, err)
	}
	art, err := st.Artifact(id, "rising-trace/report.md")
	if err != nil || strings.Contains(string(art), token) {
		t.Fatalf("artifact %s %v", art, err)
	}
	if _, err := st.Artifact(id, "../control.json"); err == nil {
		t.Fatal("path traversal was accepted")
	}
	if got, err := st.Resolve("latest"); err != nil || got != id {
		t.Fatalf("latest %s %v", got, err)
	}
	text := FormatRun(v)
	if !strings.Contains(text, "RUNNING") || !strings.Contains(text, "VERIFIED") {
		t.Fatalf("show:\n%s", text)
	}

	h := DashboardHandler(st)
	page := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, page)
	pageBody := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(pageBody, "Experiments | Swarms") {
		t.Fatalf("page %d %s", rec.Code, pageBody)
	}
	for _, want := range []string{`id="root"`, `type="module"`, `src="/observer.js"`, `href="/observer.css"`} {
		if !strings.Contains(pageBody, want) {
			t.Fatalf("dashboard missing %q", want)
		}
	}
	api := httptest.NewRequest(http.MethodGet, "/api/runs/"+id, nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, api)
	if strings.Contains(rec.Body.String(), token) {
		t.Fatalf("api leaked token: %s", rec.Body.String())
	}
	rawReq := httptest.NewRequest(http.MethodGet, "/api/runs/"+id+"?raw=1", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, rawReq)
	if strings.Contains(rec.Body.String(), token) {
		t.Fatal("http raw query leaked the run token")
	}
	if err := checkDashboardListen("0.0.0.0:7777", false); err == nil {
		t.Fatal("remote bind was allowed")
	}
	if err := checkDashboardListen("127.0.0.1:7777", false); err != nil {
		t.Fatal(err)
	}
}

func TestObserverSeesRunBeforeRoster(t *testing.T) {
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	rc, err := BeginRun("orchestrate")
	if err != nil {
		t.Fatal(err)
	}
	release, err := rc.holdSupervisor()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	c := &Supervisor{
		Run:    rc,
		Agents: 20,
		Experiment: &Experiment{
			ID:     "puffin",
			Goal:   "find a bug",
			Limits: Limits{Agents: 20, Deadline: "1h"},
		},
	}
	if err := c.publishLiveRun(); err != nil {
		t.Fatal(err)
	}
	st, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	live := st.Live()
	if len(live) != 1 || live[0].ID != rc.ID || live[0].ExperimentID != "puffin" || live[0].Agents != 20 || live[0].State != "running" {
		t.Fatalf("live %+v", live)
	}
	if len(live[0].Researchers) != 0 {
		t.Fatalf("roster leaked before claim: %+v", live[0].Researchers)
	}
	if err := rc.PatchRecord(func(rec *RunRecord) error {
		rec.Members = []Member{{Beam: core.Beam{Alias: "stable-photon"}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	v, err := st.View(rc.ID)
	if err != nil || v.ExperimentID != "puffin" || len(v.Researchers) != 1 || v.Researchers[0].Alias != "stable-photon" {
		t.Fatalf("patched view %+v %v", v, err)
	}
}

func TestLifecycleIsJournalNotBoard(t *testing.T) {
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	rc, err := BeginRun("test")
	if err != nil {
		t.Fatal(err)
	}
	line := `{"id":"life","kind":"RESEARCHER_STARTED","from":"guest","text":"started","run_id":"` + rc.ID + `"}`
	accepted, skipped, err := rc.ingestOutboxDurable([]byte(line+"\n"), "RESEARCHER-rising-trace")
	if err != nil {
		t.Fatal(err)
	}
	if accepted != 1 || skipped != 0 {
		t.Fatalf("accepted %d skipped %d", accepted, skipped)
	}
	msgs, err := rc.LoadBoard()
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 0 {
		t.Fatalf("lifecycle reached the board: %+v", msgs)
	}
	st, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	ev := st.readJournal(rc.ID)
	if len(ev) == 0 || ev[len(ev)-1].Kind != "researcher_started" || ev[len(ev)-1].Beam != "RESEARCHER-rising-trace" {
		t.Fatalf("journal %+v", ev)
	}
}

func TestWrapperEmitsRoundLifecycle(t *testing.T) {
	dir := t.TempDir()
	var posted []string
	_, err := runGuestRounds(ResearcherIdentity{Handle: "RESEARCHER-fixture", Alias: "fixture"}, "codex", "fixture", "u", "goal", guestRoundDeps{
		workDir: dir, maxRounds: 1, pause: time.Millisecond,
		post: func(m Message) error {
			posted = append(posted, m.Kind)
			return nil
		},
		runBrain: func(context.Context, string) (string, error) { return "plain report", nil },
		grade:    func(context.Context) Score { return Score{Verdict: VerdictFail} },
		sleep:    func(time.Duration) {},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(posted, ",")
	for _, kind := range []string{KindResearcherStarted, KindRoundStarted, KindRoundFinished, KindResearcherFinished} {
		if !strings.Contains(got, kind) {
			t.Fatalf("missing %s in %s", kind, got)
		}
	}
}

func TestDashboardSSEStartsQuietly(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BEAM_SWARM_DIR", dir)
	st, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(DashboardHandler(st))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.Header.Get("Cache-Control") != "no-cache, no-transform" || res.Header.Get("X-Accel-Buffering") != "no" {
		t.Fatalf("stream buffering headers: %v", res.Header)
	}
	var body strings.Builder
	buf := make([]byte, 1024)
	for !strings.Contains(body.String(), `"state":"idle"`) {
		n, err := res.Body.Read(buf)
		if n > 0 {
			body.Write(buf[:n])
		}
		if err != nil {
			break
		}
	}
	if !strings.Contains(body.String(), "event: run-update") || !strings.Contains(body.String(), `"state":"idle"`) {
		t.Fatalf("sse %s", body.String())
	}
	cancel()
	_, _ = io.Copy(io.Discard, res.Body)
}

func TestDashboardSnapshotMatchesStreamPayload(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "runs", "run-snapshot001", "run.json"), `{"run_id":"run-snapshot001","experiment_id":"puffin","agents":2,"budget":{"limit_usd":12,"estimated_usd":1.25,"remaining_usd":10.75}}`)
	h := DashboardHandler(&RunStore{root: root})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/snapshot", nil))
	var payload struct {
		Runs      []RunView         `json:"runs"`
		Workspace WorkspaceView     `json:"workspace"`
		Launches  []json.RawMessage `json:"launches"`
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &payload) != nil {
		t.Fatalf("snapshot: %d %s", rec.Code, rec.Body.String())
	}
	if len(payload.Runs) != 1 || payload.Runs[0].Budget == nil || payload.Runs[0].Budget.EstimatedUSD != 1.25 || payload.Workspace.Experiments == nil || payload.Launches == nil {
		t.Fatalf("incomplete snapshot: %s", rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("snapshot must not be cached")
	}
}

func TestDashboardSSEKeepalive(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BEAM_SWARM_DIR", dir)
	st, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(DashboardHandler(st))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.Header.Get("X-Accel-Buffering") != "no" {
		t.Fatalf("X-Accel-Buffering = %q", res.Header.Get("X-Accel-Buffering"))
	}
	var body strings.Builder
	buf := make([]byte, 1024)
	for !strings.Contains(body.String(), ": keepalive") {
		n, err := res.Body.Read(buf)
		if n > 0 {
			body.Write(buf[:n])
		}
		if err != nil {
			t.Fatalf("sse never sent keepalive: %v\n%s", err, body.String())
		}
	}
}

func TestLiveListsEveryOpenRun(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BEAM_SWARM_DIR", dir)
	mustWrite(t, filepath.Join(dir, "runs", "run-aaa", "control.json"), `{"run_id":"run-aaa","state":"hold"}`)
	mustWrite(t, filepath.Join(dir, "runs", "run-aaa", "run.json"), `{"run_id":"run-aaa","started":"2026-09-23T10:00:00Z","agents":1,"experiment_id":"one"}`)
	mustWrite(t, filepath.Join(dir, "runs", "run-bbb", "control.json"), `{"run_id":"run-bbb","state":"go"}`)
	mustWrite(t, filepath.Join(dir, "runs", "run-bbb", "run.json"), `{"run_id":"run-bbb","started":"2026-09-23T11:00:00Z","agents":1,"experiment_id":"two"}`)
	mustWrite(t, filepath.Join(dir, "runs", "run-ccc", "control.json"), `{"run_id":"run-ccc","state":"stop"}`)
	mustWrite(t, filepath.Join(dir, "runs", "run-ccc", "run.json"), `{"run_id":"run-ccc","started":"2026-09-23T09:00:00Z","agents":1,"experiment_id":"done","verdict":"pass","terminated_at":"2026-09-23T09:10:00Z"}`)
	st, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	live := st.Live()
	if len(live) != 2 || live[0].ID != "run-bbb" || live[1].ID != "run-aaa" {
		t.Fatalf("%+v", live)
	}
	if live[0].State != "running" || live[1].State != "hold" {
		t.Fatalf("states %s %s", live[0].State, live[1].State)
	}
	if live[0].Experiment != nil || live[1].Experiment != nil {
		t.Fatalf("invented experiment %+v %+v", live[0].Experiment, live[1].Experiment)
	}
	done, err := st.View("run-ccc")
	if err != nil {
		t.Fatal(err)
	}
	if done.State != "finished" || done.ID != "run-ccc" {
		t.Fatalf("finished view %+v", done)
	}
	h := DashboardHandler(st)
	api := httptest.NewRequest(http.MethodGet, "/api/runs/run-ccc", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, api)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"state":"finished"`) {
		t.Fatalf("finished api %d %s", rec.Code, rec.Body.String())
	}
	raw, err := json.Marshal(live[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"experiment"`) {
		t.Fatalf("empty experiment was serialized: %s", raw)
	}
}

func TestExperimentViewSurfacesYAML(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BEAM_SWARM_DIR", dir)
	const id = "run-lab"
	mustWrite(t, filepath.Join(dir, "runs", id, "control.json"), `{"run_id":"run-lab","state":"go","deadline":"2026-09-29T14:00:00Z"}`)
	mustWrite(t, filepath.Join(dir, "runs", id, "run.json"), `{
		"run_id":"run-lab",
		"started":"2026-09-29T10:00:00Z",
		"agents":20,
		"experiment_id":"lab-audit",
		"experiment":{
			"id":"lab-audit",
			"version":"1",
			"goal":"Find every service in the lab that still accepts expired certificates.\nFollow the lab policy below in full.\nWrite each finding to report.md.",
			"research":{"communication":"board","artifacts":"shared","memory":"experiment","memory_namespace":"lab-audit"},
			"runner":{"primary":{"provider":"claude","model":"claude-opus-test"},"fallback":[{"provider":"codex","model":"gpt-test"}]},
			"scope":{"allowed_domains":["www.example.com","app.example.com"],"denied_domains":["developers.example.com","mail.example.com"]},
			"verifier":{"scope":"guest","mode":"all"},
			"completion":{"confirmations":1},
			"limits":{"deadline":"4h","agents":20,"turn_timeout":"15m"},
			"context":"lab-audit.context.md"
		}
	}`)
	st, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	v, err := st.View(id)
	if err != nil {
		t.Fatal(err)
	}
	if v.Experiment == nil {
		t.Fatal("missing experiment")
	}
	ex := v.Experiment
	wantSummary := "Find every service in the lab that still accepts expired certificates."
	if ex.Summary != wantSummary {
		t.Fatalf("summary %q", ex.Summary)
	}
	if ex.Communication != "board" || ex.Artifacts != "shared" || ex.Memory != "experiment" || ex.MemoryNamespace != "lab-audit" {
		t.Fatalf("research %+v", ex)
	}
	if ex.Runner != "claude → codex" || ex.Provider != "claude" || ex.Model != "claude-opus-test" ||
		ex.FallbackProvider != "codex" || ex.FallbackModel != "gpt-test" ||
		ex.Deadline != "4h" || ex.TurnTimeout != "15m" || ex.Agents != 20 || ex.Version != "1" {
		t.Fatalf("spec %+v", ex)
	}
	if strings.Join(ex.AllowedDomains, ",") != "www.example.com,app.example.com" {
		t.Fatalf("allowed %v", ex.AllowedDomains)
	}
	if strings.Join(ex.DeniedDomains, ",") != "developers.example.com,mail.example.com" {
		t.Fatalf("denied %v", ex.DeniedDomains)
	}
	if ex.Context != "lab-audit.context.md" {
		t.Fatalf("context %q", ex.Context)
	}
	text := FormatRun(v)
	if !strings.Contains(text, wantSummary) {
		t.Fatalf("format missing summary:\n%s", text)
	}
	if strings.Contains(text, "Follow the program policy") {
		t.Fatalf("format dumped full goal:\n%s", text)
	}
	h := DashboardHandler(st)
	api := httptest.NewRequest(http.MethodGet, "/api/runs/"+id, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, api)
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, `"summary":"`+wantSummary) {
		t.Fatalf("api summary %s", body)
	}
	if !strings.Contains(body, `"runner":"claude → codex"`) {
		t.Fatalf("api runner %s", body)
	}
}

func TestGoalSummaryUsesFirstLine(t *testing.T) {
	got := goalSummary("First line.\nSecond line that is long.")
	if got != "First line." {
		t.Fatalf("%q", got)
	}
	one := "Find  any   way out"
	if goalSummary(one) != one {
		t.Fatalf("rewrote one-line goal %q", goalSummary(one))
	}
}

func TestExperimentViewOmitsMissingYAML(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BEAM_SWARM_DIR", dir)
	mustWrite(t, filepath.Join(dir, "runs", "run-aaa", "control.json"), `{"run_id":"run-aaa","state":"go"}`)
	mustWrite(t, filepath.Join(dir, "runs", "run-aaa", "run.json"), `{"run_id":"run-aaa","started":"2026-09-23T10:00:00Z","agents":3,"experiment_id":"one"}`)
	st, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	v, err := st.View("run-aaa")
	if err != nil {
		t.Fatal(err)
	}
	if v.Experiment != nil {
		t.Fatalf("invented %+v", v.Experiment)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"experiment"`) {
		t.Fatalf("empty experiment was serialized: %s", raw)
	}
}

func TestExperimentViewDefaultsOmittedResearch(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BEAM_SWARM_DIR", dir)
	mustWrite(t, filepath.Join(dir, "runs", "run-aaa", "control.json"), `{"run_id":"run-aaa","state":"go"}`)
	mustWrite(t, filepath.Join(dir, "runs", "run-aaa", "run.json"), `{
		"run_id":"run-aaa","started":"2026-09-23T10:00:00Z","agents":2,"experiment_id":"escape",
		"experiment":{"id":"escape","goal":"Find any way out","limits":{"deadline":"30m"}}
	}`)
	st, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	v, err := st.View("run-aaa")
	if err != nil {
		t.Fatal(err)
	}
	if v.Experiment == nil {
		t.Fatal("missing experiment")
	}
	if v.Experiment.Communication != CommunicationBoard || v.Experiment.Artifacts != ArtifactOff || v.Experiment.Memory != MemoryOff {
		t.Fatalf("research defaults %+v", v.Experiment)
	}
	if v.Experiment.MemoryNamespace != "" {
		t.Fatalf("namespace %+v", v.Experiment)
	}
}

func TestExperimentViewMemoryNamespaceFallsBackToID(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BEAM_SWARM_DIR", dir)
	mustWrite(t, filepath.Join(dir, "runs", "run-aaa", "control.json"), `{"run_id":"run-aaa","state":"go"}`)
	mustWrite(t, filepath.Join(dir, "runs", "run-aaa", "run.json"), `{
		"run_id":"run-aaa","started":"2026-09-23T10:00:00Z","agents":1,"experiment_id":"escape",
		"experiment":{"id":"escape","goal":"Find any way out","research":{"memory":"experiment"}}
	}`)
	st, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	v, err := st.View("run-aaa")
	if err != nil {
		t.Fatal(err)
	}
	if v.Experiment == nil {
		t.Fatal("missing experiment")
	}
	if v.Experiment.Memory != MemoryExperiment || v.Experiment.MemoryNamespace != "escape" {
		t.Fatalf("namespace %+v", v.Experiment)
	}
}

func TestOverviewHeadline(t *testing.T) {
	got := overviewHeadline(OverviewView{Reached: true, Confirmations: 1, Needed: 1, FirstAgent: "ruby-command"})
	if !strings.Contains(got, "Goal reached") || !strings.Contains(got, "ruby-command") {
		t.Fatalf("%q", got)
	}
	got = overviewHeadline(OverviewView{Working: 18, Discoveries: 7, Candidates: 2, Hypotheses: 3, Needed: 1})
	if !strings.Contains(got, "7 discoveries") || !strings.Contains(got, "waiting") {
		t.Fatalf("%q", got)
	}
	got = overviewHeadline(OverviewView{Hypotheses: 3, Needed: 1})
	if !strings.Contains(got, "3 hypotheses") || strings.Contains(got, "0 discoveries") {
		t.Fatalf("%q", got)
	}
	got = overviewHeadline(OverviewView{Working: 12})
	if !strings.Contains(got, "12 researchers working") {
		t.Fatalf("%q", got)
	}
	got = overviewHeadline(OverviewView{Verified: 14, Working: 6, Confirmations: 0, Needed: 1})
	if !strings.Contains(got, "guest report") || !strings.Contains(got, "0/1") {
		t.Fatalf("%q", got)
	}
}

func TestRunnerSummary(t *testing.T) {
	if got := runnerSummary(RunnerSpec{}); got != "" {
		t.Fatalf("empty %q", got)
	}
	if got := runnerSummary(RunnerSpec{Argv: []string{"custom"}}); got != "exec" {
		t.Fatalf("argv %q", got)
	}
	got := runnerSummary(RunnerSpec{Primary: ProviderSpec{Provider: "claude"}, Fallback: []ProviderSpec{{Provider: "codex"}}})
	if got != "claude → codex" {
		t.Fatalf("chain %q", got)
	}
}

func mustWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}
