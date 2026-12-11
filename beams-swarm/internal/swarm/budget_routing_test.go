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
)

// Run this opt-in test on a Beam with its actual Claude installation. All model
// traffic goes to a fake upstream; no provider inference is performed.
func TestNativeClaudeBudgetGatewayIntegration(t *testing.T) {
	if os.Getenv("SWARM_TEST_NATIVE_CLAUDE") != "1" {
		t.Skip("requires the native Beam Claude CLI")
	}
	for _, selector := range []string{"claude-sonnet-4-6", "claude-sonnet-5", "claude-opus-5[1m]", "claude-opus-4-6[1m]"} {
		t.Run(selector, func(t *testing.T) {
			apiModel := strings.TrimSuffix(selector, "[1m]")
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/messages" {
					t.Errorf("unexpected upstream route: %s", r.URL.Path)
					http.Error(w, "unexpected mock route", 404)
					return
				}
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				if body["model"] != apiModel {
					t.Errorf("unexpected model: %v", body["model"])
				}
				if _, ok := body["context_management"]; ok {
					t.Error("Claude sent context_management, which the Beams inference endpoint can reject")
				}
				if strings.Contains(r.Header.Get("Anthropic-Beta"), "context-management") {
					t.Error("unsupported context-management beta sent")
				}
				w.Header().Set("Content-Type", "text/event-stream")
				for _, frame := range []string{
					`{"type":"message_start","message":{"id":"msg_mock","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":15,"output_tokens":0}}}`,
					`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
					`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"OK"}}`,
					`{"type":"content_block_stop","index":0}`,
					`{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":5}}`,
					`{"type":"message_stop"}`,
				} {
					frame = strings.ReplaceAll(frame, "claude-sonnet-4-6", apiModel)
					var event struct {
						Type string `json:"type"`
					}
					_ = json.Unmarshal([]byte(frame), &event)
					_, _ = io.WriteString(w, "event: "+event.Type+"\ndata: "+frame+"\n\n")
				}
			}))
			defer upstream.Close()
			for key := range claudeBudgetEnv("") {
				t.Setenv(key, os.Getenv(key))
			}
			for _, key := range []string{"OPENAI_BASE_URL", "BEAM_SWARM_BUDGET_URL", "BEAM_SWARM_BUDGET_LEDGER", "BEAM_SWARM_BUDGET_RUN_ID"} {
				t.Setenv(key, os.Getenv(key))
			}
			// Avoid depending on a local OAuth login; credentials only reach the mock.
			t.Setenv("ANTHROPIC_API_KEY", "mock-budget-key")
			t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
			t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
			t.Setenv("ANTHROPIC_BASE_URL", upstream.URL)
			cfg := testBudgetConfig(1)
			cfg.Policy.Models["claude/"+apiModel] = cfg.Policy.Models["claude/test-model"]
			g, err := startBudgetGateway(&cfg, filepath.Join(t.TempDir(), "budget.json"))
			if err != nil {
				t.Fatal(err)
			}
			defer g.close()
			ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
			defer cancel()
			text, _, events, err := finishProviderSpec(ctx, AgentSpec{RunID: cfg.RunID, Provider: ProviderSpec{Provider: "claude", Model: selector}, Prompt: "Say OK.", WorkDir: t.TempDir()}, nil)
			snap, snapErr := readBudgetSnapshot(g.ledger.path, cfg.RunID)
			if err != nil || snapErr != nil || text != "OK" || snap.Requests != 1 || snap.StopReason != "" || microUSD(snap.EstimatedUSD) != 80 {
				t.Fatalf("native Claude gateway integration: ledger=%+v provider_error=%v read_error=%v events=%+v", snap, err, snapErr, events)
			}
		})
	}
}

func TestBudgetGatewayOverridesBeamMantleRouting(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			t.Errorf("unexpected inference route: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"type":"message","usage":{"input_tokens":15,"output_tokens":5}}`)
	}))
	defer upstream.Close()
	for key := range claudeBudgetEnv("") {
		t.Setenv(key, "inherited")
	}
	for _, key := range []string{"OPENAI_BASE_URL", "BEAM_SWARM_BUDGET_URL", "BEAM_SWARM_BUDGET_LEDGER", "BEAM_SWARM_BUDGET_RUN_ID"} {
		t.Setenv(key, os.Getenv(key))
	}
	t.Setenv("CLAUDE_CODE_USE_MANTLE", "1")
	t.Setenv("ANTHROPIC_BASE_URL", upstream.URL)
	cfg := testBudgetConfig(1)
	g, err := startBudgetGateway(&cfg, filepath.Join(t.TempDir(), "budget.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer g.close()
	for key, value := range claudeBudgetEnv(g.url) {
		if os.Getenv(key) != value {
			t.Errorf("inherited backend escaped override: %s", key)
		}
	}
	res, err := http.Post(os.Getenv("ANTHROPIC_BASE_URL")+"/v1/messages", "application/json", strings.NewReader(`{"model":"test-model","max_tokens":5,"messages":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, res.Body)
	_ = res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("inference HTTP %d", res.StatusCode)
	}
	s, err := readBudgetSnapshot(g.ledger.path, cfg.RunID)
	if err != nil || s.Requests != 1 || microUSD(s.EstimatedUSD) != 80 || s.UntrackedInvocations != 0 {
		t.Fatalf("Claude inference did not reach accounting: %+v %v", s, err)
	}
}

func TestHoldAllowsInflightClaudeUsageToBeRecorded(t *testing.T) {
	control := filepath.Join(t.TempDir(), "control.json")
	mustWrite(t, control, `{"state":"go","run_id":"run-budget001"}`)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: "+`{"type":"message_start","message":{"usage":{"input_tokens":15,"output_tokens":0}}}`+"\n\n")
		w.(http.Flusher).Flush()
		if err := atomicObserverWrite(control, []byte(`{"state":"hold","run_id":"run-budget001"}`)); err != nil {
			t.Error(err)
			return
		}
		// Keep the request active across multiple control polls. Hold must let
		// its usage footer arrive, even if Resume has not been pressed yet.
		time.Sleep(500 * time.Millisecond)
		_, _ = io.WriteString(w, "data: "+`{"type":"message_delta","usage":{"output_tokens":5}}`+"\n\ndata: "+`{"type":"message_stop"}`+"\n\n")
	}))
	defer upstream.Close()
	g, server := testGateway(t, testBudgetConfig(1), upstream)
	defer server.Close()
	work := t.TempDir()
	out, err := runGuestRounds(ResearcherIdentity{Alias: "fixture", Handle: "RESEARCHER-fixture"}, "claude", "fixture", "u", "goal", guestRoundDeps{
		runID: "run-budget001", workDir: work, controlPath: control, maxRounds: 1,
		post: func(Message) error { return nil },
		runBrain: func(ctx context.Context, _ string) (string, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/anthropic/v1/messages", strings.NewReader(`{"model":"test-model","stream":true}`))
			if err != nil {
				return "", err
			}
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				return "", err
			}
			defer res.Body.Close()
			if _, err := io.Copy(io.Discard, res.Body); err != nil {
				return "", err
			}
			return "Saved puffin findings", nil
		},
	})
	s, readErr := readBudgetSnapshot(g.ledger.path, "run-budget001")
	if err != nil || readErr != nil || out == nil || out.Report != "Saved puffin findings" || s == nil || s.Requests != 1 || s.StopReason != "" || s.UnmeasuredRequests != 0 || microUSD(s.EstimatedUSD) != 80 {
		t.Fatalf("hold lost findings or usage: out=%+v budget=%+v error=%v read_error=%v", out, s, err, readErr)
	}
	if next := resumeStart("run-budget001", 1, work); next != 2 {
		t.Fatalf("hold did not persist the completed round: next=%d", next)
	}
}

func TestClaudeStartupProbeIsLocalAndUncharged(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("startup probe forwarded upstream") }))
	defer upstream.Close()
	g, server := testGateway(t, testBudgetConfig(1), upstream)
	defer server.Close()
	req, _ := http.NewRequest(http.MethodHead, server.URL+"/anthropic/api/hello", nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	s, err := readBudgetSnapshot(g.ledger.path, "run-budget001")
	if err != nil || res.StatusCode != http.StatusNoContent || s.Requests != 0 || s.Denied != 0 || s.StopReason != "" {
		t.Fatalf("startup stopped or charged inference: HTTP %d %+v %v", res.StatusCode, s, err)
	}
	// A different, potentially paid route must still fail, and diagnostics
	// retain only method/path, never query strings, headers, or request bodies.
	res, err = http.Post(server.URL+"/anthropic/v1/messages/unsupported?api_key=secret", "application/json", strings.NewReader(`{"prompt":"secret"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	s, _ = readBudgetSnapshot(g.ledger.path, "run-budget001")
	if s.StopReason != "budget_unsupported_endpoint" || s.DeniedEndpoint != "POST /anthropic/v1/messages/unsupported" || strings.Contains(s.DeniedEndpoint, "secret") {
		t.Fatalf("unsupported generation permitted or unsafe diagnostics: %+v", s)
	}
	out := &workOut{Report: "round finished without a report", Budget: s}
	if err := finalizeBudgetReport(t.TempDir(), out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Report, "Rejected endpoint: POST /anthropic/v1/messages/unsupported") || strings.Contains(out.Report, "round finished without a report") {
		t.Fatal("final report hides the endpoint failure")
	}
}

func TestBudgetProviderRejectionRetainsStatusAndSummaryReceipt(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"message":"context_management: Extra inputs are not permitted; private prompt"}}`)
	}))
	defer upstream.Close()
	g, server := testGateway(t, testBudgetConfig(1), upstream)
	defer server.Close()
	res, err := http.Post(server.URL+"/anthropic/v1/messages", "application/json", strings.NewReader(`{"model":"test-model"}`))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, res.Body)
	_ = res.Body.Close()
	s, err := readBudgetSnapshot(g.ledger.path, "run-budget001")
	if err != nil || res.StatusCode != 400 || s.UpstreamStatus != 400 || s.StopReason != "" || s.Requests != 1 || s.UnmeasuredRequests != 0 || s.EstimatedUSD != 0 {
		t.Fatalf("provider error misreported: HTTP %d %+v %v", res.StatusCode, s, err)
	}
	data, _ := os.ReadFile(g.ledger.path)
	if strings.Contains(string(data), "private prompt") {
		t.Fatal("provider response body persisted in budget ledger")
	}
	// Failed summaries can return a valid accounting receipt and no prose.
	data, _ = json.Marshal(workOut{Budget: s, Usage: Usage{Attempts: 1}})
	out, err := parseWorkOut(string(data), "", "master", "u", "summarize")
	if err != nil || out.Budget == nil || out.Budget.Requests != 1 || out.Report != "" || out.Usage.Attempts != 1 {
		t.Fatalf("empty summary lost its accounting receipt: %+v %v", out, err)
	}
	out.Budget.StopReason = "budget_exhausted" // A later stop still reports the provider status.
	if err := finalizeBudgetReport(t.TempDir(), out); err != nil || !strings.Contains(out.Report, "Inference provider last returned HTTP 400; that reply was booked at $0.") {
		t.Fatalf("provider status missing from report: %+v %v", out, err)
	}
}

func TestBudgetDetectsUntrackedInvocationWithoutInventingSpend(t *testing.T) {
	for _, scenario := range []string{"untracked", "metered", "denied"} {
		t.Run(scenario, func(t *testing.T) {
			cfg := testBudgetConfig(1)
			l, err := openBudgetLedger(filepath.Join(t.TempDir(), "budget.json"), cfg)
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "metered" {
				id, err := l.admit(0)
				if err != nil {
					t.Fatal(err)
				}
				cost := int64(100)
				l.settle(id, &cost)
			} else if scenario == "denied" {
				l.stop("budget_unknown_model")
			}
			l.noteInvocation(1)
			l.noteInvocation(1)
			s, err := readBudgetSnapshot(l.path, cfg.RunID)
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "untracked" {
				if s.UntrackedInvocations != 1 || s.StopReason != "budget_gateway_untracked" || s.EstimatedUSD != 0 || s.Requests != 0 {
					t.Fatalf("lost or invented accounting: %+v", s)
				}
				if _, err := l.admit(0); err == nil {
					t.Fatal("untracked inference allowed another request")
				}
			} else if s.UntrackedInvocations != 0 {
				t.Fatalf("tracked/denied call misclassified: %+v", s)
			}
		})
	}
}

func TestLegacyZeroLedgersAreUnknownInDashboardAndHistory(t *testing.T) {
	root := t.TempDir()
	id := "run-budgetlegacy"
	b := &BudgetSnapshot{RunID: id, LimitUSD: 5, RemainingUSD: 5}
	r := RunRecord{RunID: id, Agents: 1, TerminatedAt: "2026-10-05T19:44:52Z", TerminationReason: "deadline", Budget: &BudgetSnapshot{RunID: id, LimitUSD: 20, RemainingUSD: 20}, Researchers: []ResearcherRecord{{Alias: "alpha", Finished: "2026-10-05T19:43:49Z", Budget: b, Usage: Usage{Attempts: 1, CostReported: true, CostUSD: 0.74}}}, Summary: &SummaryRecord{Master: "alpha", Status: "completed", Report: "Original summary", Budget: b, Usage: Usage{Attempts: 1}}}
	data, _ := json.Marshal(r)
	mustWrite(t, filepath.Join(root, "runs", id, "run.json"), string(data))
	s := &RunStore{root: root}
	v, err := s.View(id)
	if err != nil {
		t.Fatal(err)
	}
	if v.Budget.UntrackedInvocations != 2 || v.Researchers[0].Budget.UntrackedInvocations != 1 || v.Summary.Budget.UntrackedInvocations != 1 || v.Researchers[0].Usage.CostUSD != 0.74 {
		t.Fatalf("legacy gap hidden or native cost changed: %+v", v.Budget)
	}
	rows, err := s.List()
	if err != nil || len(rows) != 1 || rows[0].Budget.UntrackedInvocations != 2 {
		t.Fatalf("history gap hidden: %+v %v", rows, err)
	}
	if b.UntrackedInvocations != 0 {
		t.Fatal("read-only annotation mutated original ledger")
	}
}
