package swarm

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/core"
)

func TestAgentExchangeBindsTeleportOwnerCapabilityAndAlias(t *testing.T) {
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	rc, err := BeginRun("transport-test")
	if err != nil {
		t.Fatal(err)
	}
	member := Member{Beam: core.Beam{Alias: "alpha", UUID: "beam-alpha", Owner: "swarm"}}
	rc.Members = []Member{member}
	if err := rc.SaveRecord(RunRecord{RunID: rc.ID, Members: rc.Members}); err != nil {
		t.Fatal(err)
	}
	token, err := newAgentCapability()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeAgentTransportRecord(rc, agentTransportRecord{
		RunID: rc.ID, Alias: member.Alias, BeamUUID: member.UUID,
		TokenSHA256: capabilitySHA256(token),
		Expires:     time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatal(err)
	}

	cluster := newTestCluster(t)
	h := dashboardHandler(&RunStore{root: t.TempDir()}, cluster.auth)
	jwt := beamToken(cluster, member.UUID, member.UUID)

	exchange := func(alias, capability string) *httptest.ResponseRecorder {
		body, err := json.Marshal(agentExchangeRequest{
			RunID: rc.ID, Alias: alias, BeamUUID: member.UUID,
			Outbox:   []Message{{ID: "m-1", RunID: rc.ID, Kind: KindAsk, Text: "question"}},
			Observer: &ObserverSnapshot{RunID: rc.ID, Budget: &BudgetSnapshot{RunID: rc.ID, LimitUSD: 5, EstimatedUSD: 1.25, RemainingUSD: 3.75}},
		})
		if err != nil {
			t.Fatal(err)
		}
		req := published(http.MethodPost, agentTransportPath, jwt, string(body))
		req.Header.Set(agentTransportHeader, capability)
		return serve(h, req)
	}

	if w := exchange("alpha", "wrong"); w.Code != http.StatusForbidden {
		t.Fatalf("wrong capability: %d %s", w.Code, w.Body)
	}
	if w := exchange("beta", token); w.Code != http.StatusForbidden {
		t.Fatalf("wrong alias: %d %s", w.Code, w.Body)
	}
	flood, _ := json.Marshal(agentExchangeRequest{RunID: rc.ID, Alias: "alpha", BeamUUID: member.UUID, Outbox: make([]Message, agentTransportMaxOutbox+1)})
	req := published(http.MethodPost, agentTransportPath, jwt, string(flood))
	req.Header.Set(agentTransportHeader, token)
	if w := serve(h, req); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized outbox: %d %s", w.Code, w.Body)
	}
	w := exchange("alpha", token)
	if w.Code != http.StatusOK {
		t.Fatalf("exchange: %d %s", w.Code, w.Body)
	}
	var reply agentExchangeResponse
	if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
		t.Fatal(err)
	}
	if !reply.Ack || reply.RunID != rc.ID || reply.Alias != "alpha" || reply.Control.State != runControlGo {
		t.Fatalf("bad reply: %+v", reply)
	}
	receipt := readObserverReceipt(filepath.Join(rc.researcherDir("alpha"), "observer.json"), rc.ID)
	if receipt.Budget == nil || receipt.Budget.EstimatedUSD != 1.25 {
		t.Fatalf("live transport lost inference spend: %+v", receipt.Budget)
	}
	board, err := rc.LoadBoard()
	if err != nil {
		t.Fatal(err)
	}
	if len(board) != 1 || board[0].ID != "m-1" || board[0].From != researcherHandle("alpha") {
		t.Fatalf("canonical board: %+v", board)
	}
	rec, err := readAgentTransportRecord(rc, "alpha")
	if err != nil || rec.LastSeen == "" {
		t.Fatalf("transport heartbeat: %+v %v", rec, err)
	}
}

func TestAgentExchangeRejectsDifferentTeleportOwner(t *testing.T) {
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	rc, err := BeginRun("transport-owner-test")
	if err != nil {
		t.Fatal(err)
	}
	token, _ := newAgentCapability()
	if err := writeAgentTransportRecord(rc, agentTransportRecord{
		RunID: rc.ID, Alias: "alpha", BeamUUID: "beam-alpha", TokenSHA256: capabilitySHA256(token),
		Expires: time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatal(err)
	}
	cluster := newTestCluster(t)
	h := dashboardHandler(&RunStore{root: t.TempDir()}, cluster.auth)
	body, _ := json.Marshal(agentExchangeRequest{RunID: rc.ID, Alias: "alpha", BeamUUID: "beam-alpha"})
	for name, jwt := range map[string]string{
		"another user":  cluster.sign("ES256", "ec", cluster.claims("mallory", "researcher")),
		"another Beam":  beamToken(cluster, "beam-other", "beam-alpha"),
		"wrong trait":   beamToken(cluster, "beam-alpha", "beam-other"),
		"no Beam trait": cluster.sign("ES256", "ec", cluster.claims("bot-beam-beam-alpha", "swarm-researcher")),
	} {
		req := published(http.MethodPost, agentTransportPath, jwt, string(body))
		req.Header.Set(agentTransportHeader, token)
		if w := serve(h, req); w.Code != http.StatusForbidden {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body)
		}
	}
}

func TestAgentExchangeRejectsExpiredAndTerminatedCapabilities(t *testing.T) {
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	rc, err := BeginRun("transport-expiry-test")
	if err != nil {
		t.Fatal(err)
	}
	member := Member{Beam: core.Beam{Alias: "alpha", UUID: "beam-alpha", Owner: "swarm"}}
	rc.Members = []Member{member}
	if err := rc.SaveRecord(RunRecord{RunID: rc.ID, Members: rc.Members}); err != nil {
		t.Fatal(err)
	}
	cluster := newTestCluster(t)
	h := dashboardHandler(&RunStore{root: t.TempDir()}, cluster.auth)
	jwt := beamToken(cluster, member.UUID, member.UUID)
	token, _ := newAgentCapability()
	write := func(expires time.Time) {
		t.Helper()
		if err := writeAgentTransportRecord(rc, agentTransportRecord{
			RunID: rc.ID, Alias: member.Alias, BeamUUID: member.UUID,
			TokenSHA256: capabilitySHA256(token), Expires: expires.UTC().Format(time.RFC3339Nano),
		}); err != nil {
			t.Fatal(err)
		}
	}
	request := func() *httptest.ResponseRecorder {
		body, _ := json.Marshal(agentExchangeRequest{RunID: rc.ID, Alias: member.Alias, BeamUUID: member.UUID})
		req := published(http.MethodPost, agentTransportPath, jwt, string(body))
		req.Header.Set(agentTransportHeader, token)
		return serve(h, req)
	}
	write(time.Now().Add(-time.Minute))
	if w := request(); w.Code != http.StatusForbidden {
		t.Fatalf("expired capability: %d %s", w.Code, w.Body)
	}
	write(time.Now().Add(time.Hour))
	if err := rc.PatchRecord(func(rec *RunRecord) error {
		rec.TerminatedAt = time.Now().UTC().Format(time.RFC3339Nano)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if w := request(); w.Code != http.StatusGone {
		t.Fatalf("terminated run: %d %s", w.Code, w.Body)
	}
}

func TestCapSubagentWorkersKeepsKnownAndBoundsNew(t *testing.T) {
	dir := t.TempDir()
	for _, id := range []string{"sub-a", "sub-b"} {
		if err := os.MkdirAll(filepath.Join(dir, "subagents", id), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	worker := func(id string) WorkerObservation { return WorkerObservation{Record: subagentRecord{ID: id}} }
	reported := []WorkerObservation{worker("sub-a"), worker("sub-x"), worker("sub-a"), worker("sub-y"), worker("sub-b")}
	c := &Supervisor{Experiment: &Experiment{Research: Research{Subagents: SubagentPolicy{Enabled: true, MaxConcurrent: 1, MaxTotal: 3}}}}
	var ids []string
	for _, w := range c.capSubagentWorkers(dir, reported) {
		ids = append(ids, w.Record.ID)
	}
	if strings.Join(ids, ",") != "sub-a,sub-x,sub-b" {
		t.Fatalf("kept %v", ids)
	}
	if got := (&Supervisor{}).capSubagentWorkers(dir, []WorkerObservation{worker("sub-z")}); len(got) != 0 {
		t.Fatalf("subagents off kept %+v", got)
	}
}

func TestConcurrentSnapshotsAdmitAtMostMaxTotalSubagents(t *testing.T) {
	rc := regressionRun(t)
	dest := filepath.Join(rc.researcherDir("alpha"), "events.ndjson")
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		t.Fatal(err)
	}
	c := &Supervisor{Run: rc, Experiment: &Experiment{Research: Research{Subagents: SubagentPolicy{Enabled: true, MaxConcurrent: 1, MaxTotal: 2}}}}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			var workers []WorkerObservation
			for j := 0; j < 2; j++ {
				workers = append(workers, WorkerObservation{Record: subagentRecord{ID: fmt.Sprintf("sub-%d-%d", i, j), RunID: rc.ID, Result: "done"}})
			}
			_ = c.persistObserverSnapshot("alpha", dest, ObserverSnapshot{RunID: rc.ID, Workers: workers})
		}(i)
	}
	wg.Wait()
	if entries, _ := os.ReadDir(filepath.Join(filepath.Dir(dest), "subagents")); len(entries) != 2 {
		t.Fatalf("recorded %d subagents with max_total 2", len(entries))
	}
}

// beamToken is the app JWT a researcher Beam sends: its bot user and its
// signed Beam ID trait.
func beamToken(c *testCluster, beamID, trait string) string {
	claims := c.claims("bot-beam-"+beamID, "swarm-researcher")
	claims["traits"] = map[string][]string{beamIDTrait: {trait}}
	return c.sign("ES256", "ec", claims)
}

func TestAgentStateTokenChangesWithControlAndBoard(t *testing.T) {
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	rc, err := BeginRun("transport-state-test")
	if err != nil {
		t.Fatal(err)
	}
	first := agentStateToken(rc)
	if _, err := rc.Post(Message{Kind: KindBroadcast, From: "supervisor", Text: "hello"}); err != nil {
		t.Fatal(err)
	}
	second := agentStateToken(rc)
	if first == second {
		t.Fatal("board update did not change transport state")
	}
	if _, err := rc.SaveControl(runControlHold, "test"); err != nil {
		t.Fatal(err)
	}
	third := agentStateToken(rc)
	if second == third {
		t.Fatal("control update did not change transport state")
	}
}
