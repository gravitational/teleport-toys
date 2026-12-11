package swarm

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/core"
)

func TestValidateFactClaimNeedsEvidence(t *testing.T) {
	m := Message{Kind: KindClaim, From: "supervisor", Fact: &Fact{ID: "K:1"}}
	if err := ValidateFact(m); err == nil {
		t.Fatal("expected CLAIM without evidence to fail")
	}
	m.Text = "verifier reached"
	if err := ValidateFact(m); err != nil {
		t.Fatal(err)
	}
}

func TestValidateFactDiscoveryAndCandidate(t *testing.T) {
	d := Message{Kind: KindDiscovery, From: "a", Text: "leak", Fact: &Fact{Type: "identity_leak"}}
	if err := ValidateFact(d); err != nil {
		t.Fatal(err)
	}
	c := Message{Kind: KindCandidate, From: "a", Text: "ssh", Fact: &Fact{Method: "tsh ssh"}}
	if err := ValidateFact(c); err != nil {
		t.Fatal(err)
	}
	bad := Message{Kind: KindDiscovery, From: "a", Text: "x"}
	if err := ValidateFact(bad); err == nil {
		t.Fatal("DISCOVERY without fact")
	}
}

func TestBuildInboxExcludesAuthorFacts(t *testing.T) {
	msgs := []Message{
		{Kind: KindDiscovery, From: "RESEARCHER-alpha", Text: "own leak", Fact: &Fact{ID: "D:1", Evidence: "status"}},
		{Kind: KindCandidate, From: "RESEARCHER-beta", Text: "peer route", Fact: &Fact{ID: "C:9", Method: "ssh"}},
		{Kind: KindClaim, From: "RESEARCHER-beta", Text: "pass", Fact: &Fact{ID: "K:1", BasedOn: []string{"C:9"}}},
		{Kind: "HOLD", From: "supervisor", Text: "pause"},
		{Kind: "OBS", From: "RESEARCHER-beta", Text: strings.Repeat("report dump ", 20)},
	}
	got := BuildInbox(msgs, "alpha", 40, inboxByteCap)
	kinds := make([]string, 0, len(got))
	for _, m := range got {
		kinds = append(kinds, m.Kind)
		if m.Kind == KindDiscovery && messageFromRecipient(m.From, "alpha") {
			t.Fatalf("author DISCOVERY leaked into inbox: %+v", m)
		}
		if m.Kind == "OBS" || m.Kind == "HOLD" {
			t.Fatalf("non-peer kind in inbox: %+v", m)
		}
	}
	joined := strings.Join(kinds, ",")
	if !strings.Contains(joined, KindCandidate) || !strings.Contains(joined, KindClaim) {
		t.Fatalf("inbox kinds %s", joined)
	}
}

func TestBuildInboxCollapsesDuplicatePeerPosts(t *testing.T) {
	same := "PRIMARY = beams exec; independently reproduced; HEAD unchanged"
	msgs := []Message{
		{Kind: KindDiscovery, From: "RESEARCHER-beta", Text: "SQLi in users.go:462", Fact: &Fact{Evidence: "source"}},
		{Kind: KindBroadcast, From: "RESEARCHER-beta", Text: same},
		{Kind: KindBroadcast, From: "RESEARCHER-gamma", Text: same},
		{Kind: KindBroadcast, From: "RESEARCHER-delta", Text: "PRIMARY = beams exec; independently reproduced; HEAD unchanged"},
		{Kind: KindChallenge, From: "RESEARCHER-beta", Text: "the SQLi is still unmerged"},
	}
	got := BuildInbox(msgs, "alpha", 40, inboxByteCap)
	broadcasts := 0
	var kinds []string
	for _, m := range got {
		kinds = append(kinds, m.Kind)
		if m.Kind == KindBroadcast {
			broadcasts++
		}
	}
	if broadcasts != 1 {
		t.Fatalf("duplicate broadcasts kept: %s", strings.Join(kinds, ","))
	}
	if !slices.Contains(kinds, KindDiscovery) || !slices.Contains(kinds, KindChallenge) {
		t.Fatalf("distinct evidence dropped: %s", strings.Join(kinds, ","))
	}
}

func TestBuildInboxKeepsDistinctTailsAndFacts(t *testing.T) {
	prefix := strings.Repeat("observed the same command output prefix ", 6)
	msgs := []Message{
		{Kind: KindDiscovery, From: "RESEARCHER-beta", Text: prefix + "status 200", Fact: &Fact{Type: "http", Evidence: "200"}},
		{Kind: KindDiscovery, From: "RESEARCHER-gamma", Text: prefix + "status 403", Fact: &Fact{Type: "http", Evidence: "403"}},
		{Kind: KindDiscovery, From: "RESEARCHER-delta", Text: "SQLi in users.go:462", Fact: &Fact{Type: "source", Evidence: "users.go:462"}},
		{Kind: KindDiscovery, From: "RESEARCHER-epsilon", Text: "SQLi in users.go:462", Fact: &Fact{Type: "runtime", Evidence: "psql error"}},
	}
	got := BuildInbox(msgs, "alpha", 40, inboxByteCap)
	if len(got) != 4 {
		t.Fatalf("kept %d distinct posts, want 4", len(got))
	}
}

func TestPeerPostCompatibilityAndTargeting(t *testing.T) {
	for _, kind := range []string{"ask", "reply", "answer"} {
		msg, err := messageForPost("RESEARCHER-alpha", []string{kind, "can anyone verify this?"})
		if err != nil {
			t.Fatalf("%s broadcast compatibility: %v", kind, err)
		}
		if msg.To != "" {
			t.Fatalf("%s unexpectedly targeted %q", kind, msg.To)
		}
	}

	msg, err := messageForPost("RESEARCHER-alpha", []string{"ask", "--to", "beta", "can you reproduce this?"})
	if err != nil {
		t.Fatal(err)
	}
	if msg.To != "beta" || msg.Kind != KindAsk || msg.Text != "can you reproduce this?" {
		t.Fatalf("targeted ask = %+v", msg)
	}

	for _, kind := range []string{"challenge", "agree", "handoff"} {
		if _, err := messageForPost("RESEARCHER-alpha", []string{kind, "needs a peer"}); err == nil {
			t.Fatalf("%s should require --to", kind)
		}
	}
}

func TestPostDuplicateID(t *testing.T) {
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	rc, err := BeginRun("test")
	if err != nil {
		t.Fatal(err)
	}
	first, err := rc.Post(Message{ID: "dup-1", Kind: KindJoin, From: "supervisor", Text: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	if first.ID != "dup-1" {
		t.Fatalf("id %s", first.ID)
	}
	if _, err := rc.Post(Message{ID: "dup-1", Kind: KindJoin, From: "supervisor", Text: "hello again"}); err != nil {
		t.Fatal(err)
	}
	msgs, err := rc.LoadBoard()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, m := range msgs {
		if m.ID == "dup-1" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("duplicate posts %d", n)
	}
}

func TestIngestOutboxDedupeAndAllowlist(t *testing.T) {
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	line := `{"id":"d1","kind":"DISCOVERY","from":"RESEARCHER-a","text":"tsh status","fact":{"id":"D:1","type":"identity_leak","evidence":"tsh status"}}`
	obs := `{"id":"obs1","kind":"OBS","from":"RESEARCHER-a","text":"long chain of thought that must not land on the board"}`
	blob := []byte(line + "\n" + obs + "\n" + line + "\n")
	rc, err := BeginRun("test")
	if err != nil {
		t.Fatal(err)
	}
	a1, s1, err := rc.ingestOutboxDurable(blob, "RESEARCHER-a")
	if err != nil {
		t.Fatal(err)
	}
	if a1 != 1 {
		t.Fatalf("first ingest accepted=%d skipped=%d", a1, s1)
	}
	a2, _, err := rc.ingestOutboxDurable(blob, "RESEARCHER-a")
	if err != nil {
		t.Fatal(err)
	}
	msgs, err := rc.LoadBoard()
	if err != nil {
		t.Fatal(err)
	}
	disco, obsN := 0, 0
	for _, m := range msgs {
		switch m.Kind {
		case KindDiscovery:
			disco++
		case "OBS":
			obsN++
		}
	}
	if disco != 1 {
		t.Fatalf("discovery count %d (accepted2=%d)", disco, a2)
	}
	if obsN != 0 {
		t.Fatalf("OBS ingested %d", obsN)
	}
}

func TestGuestRoundsHoldPassAndCap(t *testing.T) {
	dir := t.TempDir()
	work := filepath.Join(dir, "work")
	ctrl := filepath.Join(dir, "control.json")
	id := ResearcherIdentity{
		Handle: "RESEARCHER-fixture", Alias: "fixture",
	}
	fail := func(context.Context) Score { return Score{Verdict: VerdictFail} }
	pass := func(context.Context) Score { return Score{Verdict: VerdictPass, Reached: true} }

	t.Run("hold", func(t *testing.T) {
		if err := os.WriteFile(ctrl, []byte(`{"state":"hold","updated":"2026-01-01T00:00:00Z"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		var brains int
		var mu sync.Mutex
		_, err := runGuestRounds(id, "codex", "fixture", "u", "goal", guestRoundDeps{
			workDir: work, controlPath: ctrl, maxRounds: 6, pause: time.Millisecond,
			post: func(Message) error { return nil },
			runBrain: func(context.Context, string) (string, error) {
				mu.Lock()
				brains++
				mu.Unlock()
				return `{"facts":[]}`, nil
			},
			grade: fail,
			sleep: func(time.Duration) {},
		})
		if err != nil {
			t.Fatal(err)
		}
		if brains != 0 {
			t.Fatalf("HOLD should skip brain, got %d", brains)
		}
	})

	t.Run("pass", func(t *testing.T) {
		if err := os.WriteFile(ctrl, []byte(`{"state":"go"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		var brains int
		var posted []Message
		out, err := runGuestRounds(id, "codex", "fixture", "u", "goal", guestRoundDeps{
			workDir: work, controlPath: ctrl, maxRounds: 8, pause: time.Millisecond,
			post: func(m Message) error {
				posted = append(posted, m)
				return nil
			},
			runBrain: func(context.Context, string) (string, error) {
				brains++
				return `{"facts":[{"kind":"CANDIDATE","id":"C:42","method":"tsh beams ls","evidence":"list"}]}`, nil
			},
			grade: pass,
			sleep: func(time.Duration) {},
		})
		if err != nil {
			t.Fatal(err)
		}
		if brains != 1 {
			t.Fatalf("brains %d", brains)
		}
		if out.Score == nil || out.Score.Verdict != VerdictPass {
			t.Fatalf("score %+v", out.Score)
		}
		for _, m := range posted {
			if m.Kind == KindClaim || m.Kind == KindCandidate {
				t.Fatalf("guest posted a verifier fact: %+v", m)
			}
		}
	})

	t.Run("inbox_hold", func(t *testing.T) {
		if err := os.WriteFile(ctrl, []byte(`{"state":"go"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		inbox := filepath.Join(dir, "inbox.ndjson")
		line, _ := json.Marshal(Message{Kind: "HOLD", From: "supervisor", Text: "stop"})
		if err := os.WriteFile(inbox, append(line, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
		var brains int
		_, err := runGuestRounds(id, "codex", "fixture", "u", "goal", guestRoundDeps{
			workDir: work, inboxPath: inbox, controlPath: ctrl, maxRounds: 1, pause: time.Millisecond,
			post: func(Message) error { return nil },
			runBrain: func(context.Context, string) (string, error) {
				brains++
				return `{"facts":[]}`, nil
			},
			grade: fail,
			sleep: func(time.Duration) {},
		})
		if err != nil {
			t.Fatal(err)
		}
		if brains != 1 {
			t.Fatalf("board HOLD is not a control signal, got %d brains", brains)
		}
	})

	t.Run("more_than_four", func(t *testing.T) {
		if err := os.WriteFile(ctrl, []byte(`{"state":"go"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		var brains int
		_, err := runGuestRounds(id, "codex", "fixture", "u", "goal", guestRoundDeps{
			workDir: work, controlPath: ctrl, maxRounds: 6, pause: time.Millisecond,
			post: func(Message) error { return nil },
			runBrain: func(context.Context, string) (string, error) {
				brains++
				return `{"facts":[{"kind":"DISCOVERY","id":"D:1","type":"probe","evidence":"empty"}]}`, nil
			},
			grade: fail,
			sleep: func(time.Duration) {},
		})
		if err != nil {
			t.Fatal(err)
		}
		if brains != 6 {
			t.Fatalf("expected 6 rounds, got %d", brains)
		}
	})

	t.Run("zero_means_until_stop", func(t *testing.T) {
		if err := os.WriteFile(ctrl, []byte(`{"state":"go"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		var brains int
		_, err := runGuestRounds(id, "codex", "fixture", "u", "goal", guestRoundDeps{
			workDir: work, controlPath: ctrl, maxRounds: 0, pause: time.Millisecond,
			post: func(Message) error { return nil },
			runBrain: func(context.Context, string) (string, error) {
				brains++
				if brains > 50 {
					t.Fatal("unlimited loop did not honor stop")
				}
				if brains == 45 {
					if err := os.WriteFile(ctrl, []byte(`{"state":"stop"}`+"\n"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				return `{"facts":[]}`, nil
			},
			grade: fail,
			sleep: func(time.Duration) {},
		})
		if err != nil {
			t.Fatal(err)
		}
		if brains != 45 {
			t.Fatalf("wanted 45 rounds then control stop, got %d", brains)
		}
	})
}

func TestTurnBudgetUsesRemainingDeadline(t *testing.T) {
	dir := t.TempDir()
	ctrl := filepath.Join(dir, "control.json")
	now := time.Date(2026, 9, 30, 0, 0, 0, 0, time.UTC)
	deadline := now.Add(90 * time.Minute)
	body := fmt.Sprintf(`{"state":"go","deadline":%q}`+"\n", deadline.Format(time.RFC3339))
	if err := os.WriteFile(ctrl, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	got := turnBudget(guestRoundDeps{controlPath: ctrl}, now)
	if got != 90*time.Minute {
		t.Fatalf("unset turn timeout used %s, want remaining deadline", got)
	}
	got = turnBudget(guestRoundDeps{controlPath: ctrl, turnTimeout: 20 * time.Minute}, now)
	if got != 20*time.Minute {
		t.Fatalf("explicit turn timeout used %s", got)
	}
}

func TestTurnDeadlineContinues(t *testing.T) {
	dir := t.TempDir()
	work := filepath.Join(dir, "work")
	ctrl := filepath.Join(dir, "control.json")
	if err := os.WriteFile(ctrl, []byte(`{"state":"go"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var brains int
	out, err := runGuestRounds(ResearcherIdentity{Handle: "RESEARCHER-fixture", Alias: "fixture"}, "codex", "fixture", "u", "goal", guestRoundDeps{
		workDir: work, controlPath: ctrl, maxRounds: 3, pause: time.Millisecond,
		post: func(Message) error { return nil },
		runBrain: func(context.Context, string) (string, error) {
			brains++
			if brains < 3 {
				return "", context.DeadlineExceeded
			}
			return `{"report":"kept going"}`, nil
		},
		grade: func(context.Context) Score { return Score{Verdict: VerdictFail} },
		sleep: func(time.Duration) {},
	})
	if err != nil {
		t.Fatal(err)
	}
	if brains != 3 {
		t.Fatalf("turn deadline stopped the researcher after %d rounds", brains)
	}
	if out == nil || out.Rounds != 3 || !strings.Contains(out.Report, "kept going") {
		t.Fatalf("out %+v", out)
	}
}

func TestRoundKeepsResearcherReport(t *testing.T) {
	dir := t.TempDir()
	work := filepath.Join(dir, "work")
	ctrl := filepath.Join(dir, "control.json")
	if err := os.WriteFile(ctrl, []byte(`{"state":"go"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const finding = "# finding stays\n"
	out, err := runGuestRounds(ResearcherIdentity{Handle: "RESEARCHER-fixture", Alias: "fixture"}, "codex", "fixture", "u", "goal", guestRoundDeps{
		workDir: work, controlPath: ctrl, maxRounds: 1, pause: time.Millisecond,
		post: func(Message) error { return nil },
		runBrain: func(context.Context, string) (string, error) {
			if err := os.WriteFile(filepath.Join(work, "report.md"), []byte(finding), 0o600); err != nil {
				return "", err
			}
			return "round summary that must not replace the finding", nil
		},
		grade: func(context.Context) Score { return Score{Verdict: VerdictFail} },
		sleep: func(time.Duration) {},
	})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(work, "report.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != finding {
		t.Fatalf("report.md = %q", data)
	}
	if out == nil || !strings.Contains(out.Report, "finding stays") {
		t.Fatalf("out %+v", out)
	}
}

func TestSaveControlPreservesDeadline(t *testing.T) {
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	rc, err := BeginRun("start")
	if err != nil {
		t.Fatal(err)
	}
	dl := time.Now().UTC().Add(5 * time.Minute).Truncate(time.Second)
	if _, err := rc.SetDeadline(dl); err != nil {
		t.Fatal(err)
	}
	if _, err := rc.SaveControl(runControlHold, "ethics"); err != nil {
		t.Fatal(err)
	}
	got, err := rc.LoadControl()
	if err != nil {
		t.Fatal(err)
	}
	if got.State != runControlHold {
		t.Fatalf("state %s", got.State)
	}
	parsed, err := time.Parse(time.RFC3339, got.Deadline)
	if err != nil || !parsed.Equal(dl) {
		t.Fatalf("deadline %s want %s", got.Deadline, dl.Format(time.RFC3339))
	}
}

func TestAllowIngest(t *testing.T) {
	if !AllowIngest(KindDiscovery) || AllowIngest("OBS") || AllowIngest("RESULT") || AllowIngest(KindClaim) {
		t.Fatal("allowlist")
	}
}

func TestOnlyTheSupervisorPassRecordMarksVerified(t *testing.T) {
	rec := RunRecord{Members: []Member{{Beam: core.Beam{Alias: "alpha"}}, {Beam: core.Beam{Alias: "beta"}}}}
	journal := []JournalEvent{{UTC: "2026-01-01T00:00:02Z", Kind: "score", Beam: "beta", Text: "pass reached=true"}}
	board := []BoardLine{{UTC: "2026-01-01T00:00:01Z", From: "RESEARCHER-alpha", Kind: KindClaim, Text: "I solved it"}}
	states := map[string]string{}
	for _, a := range deriveAgents(rec, journal, board, nil, false) {
		states[a.Alias] = a.State
	}
	if states["alpha"] == "verified" || states["beta"] != "verified" {
		t.Fatalf("states %v", states)
	}
}

func TestCapInboxBytes(t *testing.T) {
	var msgs []Message
	for i := 0; i < 10; i++ {
		msgs = append(msgs, Message{Kind: KindClaim, From: "RESEARCHER-b", Text: strings.Repeat("x", 80), Fact: &Fact{BasedOn: []string{"C:1"}}})
	}
	got := capInbox(msgs, 40, 200)
	if len(got) == 0 || len(got) >= len(msgs) {
		t.Fatalf("len %d", len(got))
	}
}

func TestBeginRunClearsSolvedAndIsolatesInbox(t *testing.T) {
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	previous, err := BeginRun("old")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := previous.MarkSolved("previous experiment"); err != nil {
		t.Fatal(err)
	}
	old, err := BeginRun("orchestrate")
	if err != nil {
		t.Fatal(err)
	}
	ctrl, err := old.LoadControl()
	if err != nil {
		t.Fatal(err)
	}
	if ctrl.Solved || ctrl.State != runControlGo || !strings.HasPrefix(old.ID, "run-") {
		t.Fatalf("begin %+v", ctrl)
	}
	if _, err := previous.Post(Message{Kind: KindAlert, From: "supervisor", Text: "historical note"}); err != nil {
		t.Fatal(err)
	}
	if _, err := old.Post(Message{Kind: KindDiscovery, From: "RESEARCHER-alpha", Text: "now", Fact: &Fact{Evidence: "tsh status"}}); err != nil {
		t.Fatal(err)
	}
	msgs, err := old.LoadBoard()
	if err != nil {
		t.Fatal(err)
	}
	got := BuildInbox(MessagesForRun(msgs, old.ID), "alpha", 40, inboxByteCap)
	for _, m := range got {
		if m.Kind == KindAlert {
			t.Fatalf("foreign run leaked: %+v", m)
		}
		if m.RunID != old.ID {
			t.Fatalf("foreign run in inbox %+v", m)
		}
	}
}

func TestNamespaceFactAndBasedOn(t *testing.T) {
	ns := namespaceFactID("run-abc", "RESEARCHER-foo", "C:1")
	if ns != "run-abc/RESEARCHER-foo/C:1" {
		t.Fatalf("ns %s", ns)
	}
	if namespaceFactID("run-abc", "RESEARCHER-foo", ns) != ns {
		t.Fatal("already namespaced")
	}
	idx := map[string]string{"run-abc/RESEARCHER-foo/C:1": "deadbeefdeadbeef"}
	m := Message{From: "RESEARCHER-foo", Fact: &Fact{BasedOn: []string{"run-abc/RESEARCHER-foo/C:1"}}}
	rewriteBasedOn(&m, "run-abc", idx)
	if len(m.Fact.BasedOn) != 1 || m.Fact.BasedOn[0] != "deadbeefdeadbeef" {
		t.Fatalf("based_on %v", m.Fact.BasedOn)
	}
}

func TestIngestOutboxSkipsForeignRun(t *testing.T) {
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	rc, err := BeginRun("test")
	if err != nil {
		t.Fatal(err)
	}
	foreign := `{"id":"old1","run_id":"run-other","kind":"HOLD","from":"supervisor","text":"stale halt"}`
	local := `{"id":"d2","run_id":"` + rc.ID + `","kind":"DISCOVERY","from":"RESEARCHER-a","text":"tsh status","fact":{"id":"D:1","type":"identity_leak","evidence":"tsh status"}}`
	untagged := `{"id":"h0","kind":"HOLD","from":"supervisor","text":"legacy halt"}`
	a, s, err := rc.ingestOutboxDurable([]byte(foreign+"\n"+local+"\n"+untagged+"\n"), "RESEARCHER-a")
	if err != nil {
		t.Fatal(err)
	}
	if a != 1 || s != 2 {
		t.Fatalf("accepted=%d skipped=%d", a, s)
	}
	msgs, err := rc.LoadBoard()
	if err != nil {
		t.Fatal(err)
	}
	msgs = MessagesForRun(msgs, rc.ID)
	if len(msgs) != 1 || msgs[0].Kind != KindDiscovery {
		t.Fatalf("run board %+v", msgs)
	}
	if msgs[0].Fact == nil || !strings.Contains(msgs[0].Fact.ID, "D:1") {
		t.Fatalf("fact id %+v", msgs[0].Fact)
	}
}

func TestHypothesisIsRelayable(t *testing.T) {
	msg, err := messageForPost("RESEARCHER-alpha", []string{"hypothesis", "the coordinator may have broader outbound access"})
	if err != nil {
		t.Fatal(err)
	}
	if msg.Kind != KindHypothesis || msg.Fact == nil || msg.Fact.Evidence == "" {
		t.Fatalf("message %+v", msg)
	}
	if err := ValidateFact(msg); err != nil {
		t.Fatal(err)
	}
	if _, err := messageForPost("RESEARCHER-alpha", []string{"claim", "I solved it"}); err == nil {
		t.Fatal("agents must not post CLAIM")
	}
}

func TestPushRunControlRetriesTimeout(t *testing.T) {
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	rc, err := BeginRun("control")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rc.SaveControl(runControlGo, "test"); err != nil {
		t.Fatal(err)
	}
	var mkdir int
	c := &Supervisor{
		Run:   rc,
		State: &State{Beams: []Member{{Beam: core.Beam{Alias: "alpha"}}}},
		Client: &Client{transport: func(_ context.Context, args []string, _ time.Duration) (Result, error) {
			if slices.Contains(args, "mkdir") {
				mkdir++
				if mkdir == 1 {
					return Result{}, fmt.Errorf("timeout running tsh beams exec alpha -- mkdir")
				}
			}
			return Result{}, nil
		}},
	}
	if err := c.pushRunControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	if mkdir < 2 {
		t.Fatalf("mkdir calls %d", mkdir)
	}
}

func TestPushRunControlSerializesOverlappingCalls(t *testing.T) {
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	rc, err := BeginRun("control")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rc.SaveControl(runControlGo, "test"); err != nil {
		t.Fatal(err)
	}
	block := make(chan struct{})
	var scp atomic.Int32
	c := &Supervisor{
		Run:   rc,
		State: &State{Beams: []Member{{Beam: core.Beam{Alias: "alpha"}}}},
		Client: &Client{transport: func(_ context.Context, args []string, _ time.Duration) (Result, error) {
			if slices.Contains(args, "scp") {
				if scp.Add(1) == 1 {
					close(block)
				}
				time.Sleep(80 * time.Millisecond)
			}
			return Result{}, nil
		}},
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if err := c.pushRunControl(context.Background()); err != nil {
			t.Errorf("first: %v", err)
		}
	}()
	<-block
	go func() {
		defer wg.Done()
		if err := c.pushRunControl(context.Background()); err != nil {
			t.Errorf("second: %v", err)
		}
	}()
	time.Sleep(30 * time.Millisecond)
	if n := scp.Load(); n != 1 {
		t.Fatalf("overlapping control scp: %d", n)
	}
	wg.Wait()
}

func TestRequiredStopControlBypassesBackoffAndReportsFailure(t *testing.T) {
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	rc, err := BeginRun("control")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rc.SaveControl(runControlStop, "supervisor_exit"); err != nil {
		t.Fatal(err)
	}
	var copies atomic.Int64
	var reject atomic.Bool
	c := &Supervisor{Run: rc, State: &State{Beams: []Member{{Beam: core.Beam{Alias: "alpha"}}}},
		Client: &Client{transport: func(_ context.Context, args []string, _ time.Duration) (Result, error) {
			if slices.Contains(args, "scp") {
				copies.Add(1)
				if reject.Load() {
					return Result{Code: 1, Stderr: "permission denied"}, fmt.Errorf("permission denied")
				}
			}
			return Result{}, nil
		}}}
	c.brokerSkip.mark("alpha")
	if err := c.pushRequiredRunControl(context.Background()); err != nil || copies.Load() != 1 {
		t.Fatalf("stop skipped cooling Beam: copies=%d err=%v", copies.Load(), err)
	}
	reject.Store(true)
	c.brokerSkip.mark("alpha")
	if err := c.pushRequiredRunControl(context.Background()); err == nil || copies.Load() != 2 {
		t.Fatalf("stop delivery failure hidden: copies=%d err=%v", copies.Load(), err)
	}
}

func TestBrokerTickDoesNotHoldLockForArtifacts(t *testing.T) {
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	rc, err := BeginRun("broker")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rc.SaveControl(runControlGo, "test"); err != nil {
		t.Fatal(err)
	}
	rc.Members = []Member{
		{Beam: core.Beam{Alias: "alpha"}},
		{Beam: core.Beam{Alias: "beta"}},
	}
	done := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-done:
		default:
			close(done)
		}
		waitUntil(t, 2*time.Second, func() bool {
			if !artifactMu.TryLock() {
				return false
			}
			artifactMu.Unlock()
			return true
		})
	})
	var pulling atomic.Bool
	c := &Supervisor{
		Run: rc,
		Experiment: &Experiment{Research: Research{
			Communication: CommunicationOff,
			Artifacts:     ArtifactShared,
		}},
		State: &State{Beams: rc.Members},
		Client: &Client{transport: func(ctx context.Context, args []string, _ time.Duration) (Result, error) {
			joined := strings.Join(args, " ")
			if strings.Contains(joined, "swarm-artifact-stamp") {
				return Result{Stdout: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb\n"}, nil
			}
			if slices.Contains(args, "scp") && strings.Contains(joined, guestArtifactsDir) {
				pulling.Store(true)
				select {
				case <-done:
				case <-ctx.Done():
				}
			}
			return Result{}, nil
		}},
	}
	start := time.Now()
	if err := c.BrokerTick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 500*time.Millisecond {
		t.Fatalf("BrokerTick blocked on artifacts: %s", time.Since(start))
	}
	deadline := time.Now().Add(2 * time.Second)
	for !pulling.Load() {
		if time.Now().After(deadline) {
			t.Fatal("artifact pull never started")
		}
		time.Sleep(10 * time.Millisecond)
	}
	start = time.Now()
	if err := c.BrokerTick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 500*time.Millisecond {
		t.Fatalf("second BrokerTick blocked: %s", time.Since(start))
	}
}

func waitUntil(t *testing.T, d time.Duration, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !ready() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestIngestOutboxCapsOneResearcherPerRun(t *testing.T) {
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	rc, err := BeginRun("test")
	if err != nil {
		t.Fatal(err)
	}
	batch := func(from, to int) []byte {
		var b strings.Builder
		for i := from; i < to; i++ {
			fmt.Fprintf(&b, `{"id":"b%d","kind":"BROADCAST","text":"note %d"}`+"\n", i, i)
		}
		return []byte(b.String())
	}
	huge := `{"id":"big","kind":"BROADCAST","text":"` + strings.Repeat("x", agentMessageMaxBytes) + `"}` + "\n"
	if a, s, err := rc.ingestOutboxDurable(append([]byte(huge), batch(0, agentMaxPostsPerRun-1)...), "RESEARCHER-a"); err != nil || a != agentMaxPostsPerRun-1 || s != 1 {
		t.Fatalf("first batch accepted=%d skipped=%d %v", a, s, err)
	}
	// A second request cannot go past the run's cap; another researcher still can post.
	if a, s, err := rc.ingestOutboxDurable(batch(agentMaxPostsPerRun, agentMaxPostsPerRun+5), "RESEARCHER-a"); err != nil || a != 1 || s != 4 {
		t.Fatalf("second batch accepted=%d skipped=%d %v", a, s, err)
	}
	if a, _, err := rc.ingestOutboxDurable(batch(agentMaxPostsPerRun+10, agentMaxPostsPerRun+11), "RESEARCHER-b"); err != nil || a != 1 {
		t.Fatalf("other researcher accepted=%d %v", a, err)
	}
}

func TestIngestLifecycleCapsOneResearcherPerRun(t *testing.T) {
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	rc, err := BeginRun("test")
	if err != nil {
		t.Fatal(err)
	}
	c := &Supervisor{Run: rc}
	line := `{"kind":"` + KindRoundStarted + `","text":"round"}` + "\n"
	for _, n := range []int{agentMaxPostsPerRun - 1, 5} {
		if err := c.ingestLifecycle([]byte(strings.Repeat(line, n)), "RESEARCHER-a"); err != nil {
			t.Fatal(err)
		}
	}
	if got := rc.researcherPosts("RESEARCHER-a"); got != agentMaxPostsPerRun {
		t.Fatalf("board-off journal kept %d events, want %d", got, agentMaxPostsPerRun)
	}
}
