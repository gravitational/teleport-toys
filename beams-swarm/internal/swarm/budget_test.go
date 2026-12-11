package swarm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testBudgetConfig(limit float64) guestBudget {
	return guestBudget{RunID: "run-budget001", LimitUSD: limit, Policy: BudgetPolicy{AgentBudgetUSD: limit, MaxOutputTokens: 128, MaxInputTokens: 128000,
		Models: map[string]ModelPricing{"codex/test-model": {InputUSD: 2, OutputUSD: 10, CacheReadUSD: 0.5, CacheWriteUSD: 3}, "claude/test-model": {InputUSD: 2, OutputUSD: 10, CacheReadUSD: 0.5, CacheWriteUSD: 3}}}}
}

func testGateway(t *testing.T, cfg guestBudget, upstream *httptest.Server) (*budgetGateway, *httptest.Server) {
	t.Helper()
	l, err := openBudgetLedger(filepath.Join(t.TempDir(), "budget.json"), cfg)
	if err != nil {
		t.Fatal(err)
	}
	g := &budgetGateway{ledger: l, policy: cfg.Policy, upstreams: map[string]string{"codex": upstream.URL + "/v1", "claude": upstream.URL}, client: upstream.Client()}
	server := httptest.NewServer(g)
	t.Cleanup(server.Close)
	return g, server
}

func TestBudgetEstimateCodexEstimatesAcceptNativeModelsAndChargeCacheUsage(t *testing.T) {
	priceFile, err := filepath.Abs(filepath.Join("..", "..", budgetEstimateFile))
	if err != nil {
		t.Fatal(err)
	}
	ch := Experiment{Research: Research{Budget: &BudgetPolicy{AgentBudgetUSD: 5, PricingFile: priceFile}}}
	if err := ch.resolveBudgetPricing(filepath.Join(t.TempDir(), "experiment.yaml")); err != nil {
		t.Fatal(err)
	}
	if err := ch.validateBudget(); err != nil {
		t.Fatal(err)
	}
	cfg := testBudgetConfig(5)
	cfg.Policy = *ch.Research.Budget
	for _, model := range []string{"openai.gpt-5.6-sol", "openai.gpt-5.6-terra", "openai.gpt-5.6-luna", "openai.gpt-5.5", "openai.gpt-5.4", "gpt-5.4"} {
		if err := validateBudgetRunners(&cfg, []ProviderSpec{{Provider: "codex", Model: model}}); err != nil {
			t.Fatal(err)
		}
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		if r.URL.Path != "/v1/responses" || payload["model"] != "openai.gpt-5.6-sol" || payload["service_tier"] != "default" {
			t.Errorf("native model ID or Standard tier changed upstream: %s %+v", r.URL.Path, payload)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"usage":{"input_tokens":1000,"output_tokens":100,"input_tokens_details":{"cached_tokens":200,"cache_write_tokens":100}}}`)
	}))
	defer upstream.Close()
	g, _ := testGateway(t, cfg, upstream)
	w := httptest.NewRecorder()
	g.ServeHTTP(w, httptest.NewRequest("POST", "/openai/v1/responses", strings.NewReader(`{"model":"openai.gpt-5.6-sol","input":"Research puffins"}`)))
	snapshot, err := readBudgetSnapshot(g.ledger.path, cfg.RunID)
	// 700 fresh input + 100 output + 200 cache-read + 100 cache-write tokens.
	if w.Code != 200 || err != nil || snapshot.EstimatedUSD != 0.005918 || snapshot.StopReason != "" || snapshot.UnmeasuredRequests != 0 {
		t.Fatalf("native Codex estimate: response=%d snapshot=%+v err=%v", w.Code, snapshot, err)
	}
}

func TestBudgetEstimateClaudeEstimatesAcceptContextSelectorsAndChargeCacheUsage(t *testing.T) {
	priceFile, err := filepath.Abs(filepath.Join("..", "..", budgetEstimateFile))
	if err != nil {
		t.Fatal(err)
	}
	ch := Experiment{Research: Research{Budget: &BudgetPolicy{AgentBudgetUSD: 5, PricingFile: priceFile}}}
	if err := ch.resolveBudgetPricing(filepath.Join(t.TempDir(), "experiment.yaml")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		selector, apiModel string
		wantUSD            float64
	}{
		{"claude-sonnet-5", "claude-sonnet-5", 0.003124},
		{"claude-opus-5[1m]", "claude-opus-5", 0.00781},
		{"claude-opus-4-6[1m]", "claude-opus-4-6", 0.00781},
		{"claude-opus-5-5", "claude-opus-5-5", 0.006204},
		{"claude-sonnet-5-5", "claude-sonnet-5-5", 0.003102},
		{"claude-fable-5-2", "claude-fable-5-2", 0.012364},
		// Claude Code's own Haiku calls must be priced too.
		{claudeBudgetEnv("")["ANTHROPIC_DEFAULT_HAIKU_MODEL"], "claude-haiku-4-5-20251001", 0.001562},
	} {
		t.Run(tc.selector, func(t *testing.T) {
			cfg := testBudgetConfig(5)
			cfg.Policy = *ch.Research.Budget
			if err := validateBudgetRunners(&cfg, []ProviderSpec{{Provider: "claude", Model: tc.selector}}); err != nil {
				t.Fatal(err)
			}
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var payload map[string]any
				_ = json.NewDecoder(r.Body).Decode(&payload)
				if r.URL.Path != "/v1/messages" || payload["model"] != tc.apiModel || payload["service_tier"] != "standard_only" {
					t.Errorf("unexpected Claude inference request: %s %+v", r.URL.Path, payload)
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"type":"message","usage":{"input_tokens":700,"output_tokens":100,"cache_read_input_tokens":200,"cache_creation_input_tokens":100}}`)
			}))
			defer upstream.Close()
			g, _ := testGateway(t, cfg, upstream)
			w := httptest.NewRecorder()
			g.ServeHTTP(w, httptest.NewRequest("POST", "/anthropic/v1/messages", strings.NewReader(fmt.Sprintf(`{"model":%q}`, tc.apiModel))))
			snapshot, err := readBudgetSnapshot(g.ledger.path, cfg.RunID)
			if w.Code != 200 || err != nil || snapshot.EstimatedUSD != tc.wantUSD || snapshot.StopReason != "" || snapshot.UnmeasuredRequests != 0 {
				t.Fatalf("Claude cache estimate: response=%d snapshot=%+v err=%v", w.Code, snapshot, err)
			}
		})
	}
}

func TestBudgetPolicyValidation(t *testing.T) {
	cfg := testBudgetConfig(10)
	cfg.Policy.AgentBudgetUSD = 2
	exp := Experiment{Research: Research{Budget: &cfg.Policy, Summary: SummaryPolicy{Enabled: true}}}
	if err := exp.validateBudget(); err != nil {
		t.Fatal(err)
	}
	for _, amount := range []float64{0, -1, 0.0000001} {
		exp.Research.Budget.AgentBudgetUSD = amount
		if err := exp.validateBudget(); err == nil {
			t.Fatalf("invalid per-researcher budget accepted: %v", amount)
		}
	}
	exp.Research.Budget.AgentBudgetUSD = 2
	if err := (Experiment{}).validateBudget(); err != nil {
		t.Fatal(err)
	}
	if err := validateBudgetRunners(&cfg, []ProviderSpec{{Provider: "codex"}}); err == nil {
		t.Fatal("implicit model accepted")
	}
	if err := validateBudgetRunners(&cfg, []ProviderSpec{{Provider: "codex", Model: "test-model"}}); err != nil {
		t.Fatal(err)
	}
}

func TestResearcherAllowancesAreIndependentOfCountAndSummary(t *testing.T) {
	c := fakeSupervisor(t, func(context.Context, string) (Result, error) { return Result{}, nil })
	rc, err := BeginRun("budget-test")
	if err != nil {
		t.Fatal(err)
	}
	c.Run = rc
	cfg := testBudgetConfig(5)
	c.Experiment.Research.Budget = &cfg.Policy
	for _, count := range []int{1, 2, 20} {
		for _, summary := range []bool{false, true} {
			c.Agents = count
			c.Experiment.Research.Summary = SummaryPolicy{Enabled: summary}
			if err := c.Experiment.validateBudget(); err != nil {
				t.Fatal(err)
			}
			if assigned := c.assignedBudget(); assigned.LimitUSD != 5 {
				t.Fatalf("allowance changed for count=%d summary=%v: %+v", count, summary, assigned)
			}
		}
	}
}

func TestRunAllowanceUsesRosterAndRetainsIndependentRemainingBudgets(t *testing.T) {
	c := fakeSupervisor(t, func(context.Context, string) (Result, error) { return Result{}, nil })
	rc, err := BeginRun("budget-test")
	if err != nil {
		t.Fatal(err)
	}
	c.Run = rc
	for _, alias := range []string{"alpha", "beta"} {
		m := Member{}
		m.Alias = alias
		c.Run.Members = append(c.Run.Members, m)
	}
	cfg := testBudgetConfig(5)
	c.Experiment.Research.Budget = &cfg.Policy
	c.Experiment.Research.Summary = SummaryPolicy{Enabled: true}
	// The saved definition's count differs from the actual roster (CLI override).
	c.Experiment.Limits.Agents = 20
	if err := c.Run.SaveRecord(RunRecord{RunID: rc.ID, Agents: 2,
		Researchers: []ResearcherRecord{
			{Alias: "alpha", Budget: &BudgetSnapshot{LimitUSD: 5, EstimatedUSD: 7, RemainingUSD: 0}},
			{Alias: "beta", Budget: &BudgetSnapshot{LimitUSD: 5, EstimatedUSD: 1, RemainingUSD: 4}},
		},
		Summary: &SummaryRecord{Budget: &BudgetSnapshot{Uncapped: true, EstimatedUSD: 3}},
	}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ { // Refreshing must not charge the summary twice.
		c.refreshRunBudget()
		rec, err := rc.LoadRecord()
		if err != nil {
			t.Fatal(err)
		}
		if b := rec.Budget; b == nil || b.LimitUSD != 10 || b.EstimatedUSD != 11 || b.SummaryEstimatedUSD != 3 || b.RemainingUSD != 4 || b.ReservedUSD != 0 {
			t.Fatalf("research/summary allowances mixed: %+v", b)
		}
	}
}

func TestBudgetLedgerRetainsUsageAndMarksInterruptedRequestsOnResume(t *testing.T) {
	path := filepath.Join(t.TempDir(), "budget.json")
	cfg := testBudgetConfig(1)
	l, err := openBudgetLedger(path, cfg)
	if err != nil {
		t.Fatal(err)
	}
	id, err := l.admit(0)
	if err != nil {
		t.Fatal(err)
	}
	actual := int64(100000)
	l.settle(id, &actual)
	if _, err := l.admit(0); err != nil {
		t.Fatal(err)
	}
	l, err = openBudgetLedger(path, cfg)
	if err != nil {
		t.Fatal(err)
	}
	snap, _ := readBudgetSnapshot(path, cfg.RunID)
	if snap.EstimatedUSD != 0.1 || snap.UnmeasuredRequests != 1 || snap.RemainingUSD != 0.9 || snap.StopReason != "budget_usage_unavailable" {
		t.Fatalf("resume lost incomplete accounting: %+v", snap)
	}
	if _, err := l.admit(0); !errors.Is(err, errBudgetStopped) {
		t.Fatalf("unmeasured request allowed more spending: %v", err)
	}
	cfg.LimitUSD = 2
	if _, err := openBudgetLedger(path, cfg); err == nil {
		t.Fatal("retry increased original allowance")
	}
}

func TestBudgetLedgerMarksOutstandingRequestsAtShutdown(t *testing.T) {
	cfg := testBudgetConfig(1)
	l, err := openBudgetLedger(filepath.Join(t.TempDir(), "budget.json"), cfg)
	if err != nil {
		t.Fatal(err)
	}
	id, err := l.admit(0)
	if err != nil {
		t.Fatal(err)
	}
	l.abandonPending()
	actual := int64(100000)
	l.settle(id, &actual)
	snap, err := readBudgetSnapshot(l.path, cfg.RunID)
	if err != nil || snap.PendingRequests != 0 || snap.UnmeasuredRequests != 1 || snap.EstimatedUSD != 0 || snap.StopReason != "budget_usage_unavailable" {
		t.Fatalf("shutdown hid unmeasured work: %+v %v", snap, err)
	}
}

func TestBudgetGatewayMetersClaudeAndCodexStreams(t *testing.T) {
	for _, tc := range []struct {
		name, provider, payload string
		outputLimit             any
	}{
		{"codex_explicit_limit", "codex", `{"model":"test-model","stream":true,"max_output_tokens":9999}`, float64(9999)},
		{"codex_default_limit", "codex", `{"model":"test-model","stream":true}`, nil},
		{"claude_thinking", "claude", `{"model":"test-model","stream":true,"max_tokens":9999,"thinking":{"type":"enabled","budget_tokens":8192}}`, float64(9999)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			provider := tc.provider
			var paid atomic.Int64
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "input_tokens") || strings.HasSuffix(r.URL.Path, "count_tokens") {
					fmt.Fprint(w, `{"input_tokens":1000}`)
					return
				}
				paid.Add(1)
				var p map[string]any
				_ = json.NewDecoder(r.Body).Decode(&p)
				key := "max_output_tokens"
				tier := "default"
				if provider == "claude" {
					key = "max_tokens"
					tier = "standard_only"
				}
				if p[key] != tc.outputLimit || p["service_tier"] != tier {
					t.Errorf("harness output limit or configured tier changed: %+v", p)
				}
				if provider == "claude" {
					thinking, _ := p["thinking"].(map[string]any)
					if thinking["type"] != "enabled" || thinking["budget_tokens"] != float64(8192) {
						t.Errorf("harness thinking limit changed: %+v", p)
					}
				}
				w.Header().Set("Content-Type", "text/event-stream")
				if provider == "codex" {
					fmt.Fprint(w, "data: "+`{"type":"response.completed","response":{"usage":{"input_tokens":1000,"output_tokens":100,"input_tokens_details":{"cached_tokens":200,"cache_write_tokens":100}}}}`+"\n\n")
				} else {
					fmt.Fprint(w, "data: "+`{"type":"message_start","message":{"usage":{"input_tokens":700,"output_tokens":0,"cache_read_input_tokens":200,"cache_creation_input_tokens":100}}}`+"\n\n")
					fmt.Fprint(w, "data: "+`{"type":"message_delta","usage":{"output_tokens":100}}`+"\n\n")
					fmt.Fprint(w, "data: "+`{"type":"message_stop"}`+"\n\n")
				}
			}))
			defer upstream.Close()
			g, server := testGateway(t, testBudgetConfig(1), upstream)
			path := "/openai/v1/responses"
			if provider == "claude" {
				path = "/anthropic/v1/messages"
			}
			resp, err := http.Post(server.URL+path, "application/json", strings.NewReader(tc.payload))
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != 200 {
				t.Fatalf("status %d", resp.StatusCode)
			}
			s, err := readBudgetSnapshot(g.ledger.path, "run-budget001")
			if err != nil {
				t.Fatal(err)
			}
			if s.EstimatedUSD != 0.0028 || s.UncertainUSD != 0 || s.ReservedUSD != 0 || paid.Load() != 1 {
				t.Fatalf("wrong cache/stream accounting: %+v", s)
			}
		})
	}
}

func TestBudgetGatewayParallelRequestsCannotPassTheAllowance(t *testing.T) {
	entered, release := make(chan struct{}, 10), make(chan struct{})
	var paid atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paid.Add(1)
		entered <- struct{}{}
		<-release
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"usage":{"input_tokens":0,"output_tokens":50000}}`) // $0.50
	}))
	defer upstream.Close()
	cfg := testBudgetConfig(1)
	g, _ := testGateway(t, cfg, upstream)
	done := make(chan int, 10)
	for i := 0; i < 10; i++ {
		go func() {
			w := httptest.NewRecorder()
			g.ServeHTTP(w, httptest.NewRequest("POST", "/openai/v1/responses", strings.NewReader(`{"model":"test-model","max_output_tokens":50000}`)))
			done <- w.Code
		}()
	}
	<-entered
	<-entered
	time.Sleep(100 * time.Millisecond) // Without reservations the other eight would reach upstream now.
	snap, _ := readBudgetSnapshot(g.ledger.path, cfg.RunID)
	calls := paid.Load()
	close(release)
	if calls != 2 || snap.PendingRequests != 2 || snap.ReservedUSD != 1 || snap.RemainingUSD != 0 {
		t.Fatalf("parallel requests passed the allowance: calls=%d budget=%+v", calls, snap)
	}
	codes := map[int]int{}
	for i := 0; i < 10; i++ {
		codes[<-done]++
	}
	snap, _ = readBudgetSnapshot(g.ledger.path, cfg.RunID)
	if codes[200] != 2 || codes[402] != 8 || paid.Load() != 2 || snap.EstimatedUSD != 1 || snap.StopReason != "budget_exhausted" || snap.ReservedUSD != 0 {
		t.Fatalf("waiting requests not stopped at the allowance: codes=%v calls=%d budget=%+v", codes, paid.Load(), snap)
	}
}

func TestBudgetGatewayReportsMissingUsageWithoutInventingCost(t *testing.T) {
	for _, mode := range []string{"usage-missing", "provider-error"} {
		t.Run(mode, func(t *testing.T) {
			var paid atomic.Int64
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/responses" {
					t.Errorf("unexpected counting call: %s", r.URL.Path)
				}
				paid.Add(1)
				if mode == "provider-error" {
					w.WriteHeader(500)
				}
				fmt.Fprint(w, `{"error":"incomplete"}`)
			}))
			defer upstream.Close()
			g, _ := testGateway(t, testBudgetConfig(1), upstream)
			for i := 0; i < 2; i++ {
				w := httptest.NewRecorder()
				g.ServeHTTP(w, httptest.NewRequest("POST", "/openai/v1/responses", strings.NewReader(`{"model":"test-model"}`)))
			}
			snap, _ := readBudgetSnapshot(g.ledger.path, "run-budget001")
			if mode == "provider-error" {
				// Error replies are not billed: both calls ran, at $0, and the status is kept.
				if paid.Load() != 2 || snap.StopReason != "" || snap.UpstreamStatus != 500 || snap.UnmeasuredRequests != 0 || snap.EstimatedUSD != 0 || snap.UncertainUSD != 0 || snap.ReservedUSD != 0 {
					t.Fatalf("provider error stopped the researcher or was charged: %+v", snap)
				}
				return
			}
			// The unmeasured reply is uncertain up to its 128K-token output ceiling.
			if paid.Load() != 1 || snap.StopReason != "budget_usage_unavailable" || snap.UnmeasuredRequests != 1 || snap.EstimatedUSD != 0 || snap.UncertainUSD != 1.28 {
				t.Fatalf("missing usage hidden or spending restarted: %+v", snap)
			}
		})
	}
}

func TestBudgetDenialCannotFailOverOrStartAnotherRound(t *testing.T) {
	cfg := testBudgetConfig(1)
	l, err := openBudgetLedger(filepath.Join(t.TempDir(), "budget.json"), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("BEAM_SWARM_BUDGET_LEDGER", l.path)
	t.Setenv("BEAM_SWARM_BUDGET_RUN_ID", cfg.RunID)
	var calls int
	out, err := runGuestRounds(ResearcherIdentity{}, "codex", "alpha", "u", "goal", guestRoundDeps{runID: cfg.RunID, workDir: t.TempDir(), maxRounds: 10,
		runBrain: func(context.Context, string) (string, error) {
			calls++
			l.stop("budget_exhausted")
			return "partial finding", fmt.Errorf("%w: budget_exhausted", errBudgetStopped)
		}, post: func(Message) error { return nil }, sleep: func(time.Duration) {}})
	if err != nil || calls != 1 || out == nil || out.Report != "partial finding" {
		t.Fatalf("restarted exhausted work: calls=%d out=%+v err=%v", calls, out, err)
	}
	if shouldFailover(errBudgetStopped, "", nil) {
		t.Fatal("budget stop enabled fallback")
	}
	_, _, _, switches, err := runFailover(context.Background(), []ProviderSpec{{Provider: "codex"}, {Provider: "claude"}}, "goal", "", "", nil)
	if !errors.Is(err, errBudgetStopped) || len(switches) != 0 {
		t.Fatalf("fallback after budget denial: %v %v", switches, err)
	}
}

func TestBudgetNativeCLIFlagsUseSharedGateway(t *testing.T) {
	cfg := testBudgetConfig(1)
	path := filepath.Join(t.TempDir(), "budget.json")
	if _, err := openBudgetLedger(path, cfg); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BEAM_SWARM_BUDGET_LEDGER", path)
	t.Setenv("BEAM_SWARM_BUDGET_RUN_ID", cfg.RunID)
	t.Setenv("BEAM_SWARM_BUDGET_URL", "http://127.0.0.1:12345")
	_, args, err := providerArgv(ProviderSpec{Provider: "claude"}, AgentSpec{})
	if err != nil || slices.Contains(args, "--max-budget-usd") || !slices.Contains(args, "WebSearch") {
		t.Fatalf("Claude best-effort gateway flags: %v %v", args, err)
	}
	i := slices.Index(args, "--settings")
	var settings struct {
		Env      map[string]string `json:"env"`
		Fallback []string          `json:"fallbackModel"`
	}
	if i < 0 || json.Unmarshal([]byte(args[i+1]), &settings) != nil || settings.Env["CLAUDE_CODE_USE_MANTLE"] != "0" || settings.Env["ANTHROPIC_BASE_URL"] != "http://127.0.0.1:12345/anthropic" || len(settings.Fallback) != 0 {
		t.Fatalf("Claude inherits unmetered routing or implicit fallbacks: %v", args)
	}
	if i := slices.Index(args, "--setting-sources"); i < 0 || args[i+1] != "" {
		t.Fatal("Claude can load conflicting inherited settings")
	}
	_, args, err = providerArgv(ProviderSpec{Provider: "codex"}, AgentSpec{})
	if err != nil || !strings.Contains(strings.Join(args, " "), "supports_websockets=false") || !strings.Contains(strings.Join(args, " "), "/openai/v1") || !slices.Contains(args, `web_search="disabled"`) || !slices.Contains(args, "model_context_window=272000") {
		t.Fatalf("Codex bypasses shared gateway: %v %v", args, err)
	}
}

func TestBudgetRejectsUnknownModelsAndHostedToolsBeforeInference(t *testing.T) {
	for _, body := range []string{`{"model":"unknown"}`, `{"model":"test-model","tools":[{"type":"web_search"}]}`, `{"model":"test-model","tools":[{"type":"tool_search","execution":"server"}]}`, `{"model":"test-model","tools":[{"type":"tool_search"}]}`, `{"model":"test-model","background":true}`, `{"model":"test-model","speed":"fast"}`} {
		upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("unsupported request reached inference") }))
		g, server := testGateway(t, testBudgetConfig(1), upstream)
		resp, err := http.Post(server.URL+"/openai/v1/responses", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		s, _ := readBudgetSnapshot(g.ledger.path, "run-budget001")
		if resp.StatusCode != 400 || s.Requests != 0 || s.StopReason == "" {
			t.Fatalf("unsupported request admitted: %+v", s)
		}
		server.Close()
		upstream.Close()
	}
}

func TestBudgetAllowsCodexClientToolSearchAndMetersItsRequest(t *testing.T) {
	var paid atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "input_tokens") {
			fmt.Fprint(w, `{"input_tokens":1000}`)
			return
		}
		paid.Add(1)
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		tools, _ := payload["tools"].([]any)
		if len(tools) != 1 || tools[0].(map[string]any)["execution"] != "client" {
			t.Errorf("client tool search lost: %+v", payload)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"usage":{"input_tokens":1000,"output_tokens":100}}`)
	}))
	defer upstream.Close()
	g, server := testGateway(t, testBudgetConfig(1), upstream)
	resp, err := http.Post(server.URL+"/openai/v1/responses", "application/json", strings.NewReader(`{"model":"test-model","tools":[{"type":"tool_search","execution":"client"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	s, err := readBudgetSnapshot(g.ledger.path, "run-budget001")
	if err != nil || resp.StatusCode != 200 || paid.Load() != 1 || s.EstimatedUSD != 0.003 || s.Requests != 1 || s.StopReason != "" {
		t.Fatalf("client tool search rejected or unmetered: status=%d snapshot=%+v err=%v", resp.StatusCode, s, err)
	}
}

func TestBudgetForwardsImagesWithoutAnyTokenCountPreflight(t *testing.T) {
	for _, provider := range []string{"codex", "claude"} {
		t.Run(provider, func(t *testing.T) {
			imageData := "data:image/jpeg;base64," + strings.Repeat("a", 200000)
			payload := map[string]any{"model": "test-model"}
			route, upstreamRoute := "/openai/v1/responses", "/v1/responses"
			if provider == "codex" {
				payload["input"] = []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "input_image", "image_url": imageData, "detail": "original"}}}}
			} else {
				route, upstreamRoute = "/anthropic/v1/messages", "/v1/messages"
				payload["messages"] = []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/jpeg", "data": imageData}}}}}
			}
			body, _ := json.Marshal(payload)
			var calls atomic.Int64
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.URL.Path != upstreamRoute {
					t.Errorf("unexpected token-count endpoint: %s", r.URL.Path)
					w.WriteHeader(404)
					return
				}
				received, _ := io.ReadAll(r.Body)
				if !strings.Contains(string(received), imageData) {
					t.Error("image stripped from inference")
				}
				w.Header().Set("Content-Type", "application/json")
				if provider == "claude" {
					fmt.Fprint(w, `{"type":"message","usage":{"input_tokens":2000,"output_tokens":10}}`)
				} else {
					fmt.Fprint(w, `{"usage":{"input_tokens":2000,"output_tokens":10}}`)
				}
			}))
			defer upstream.Close()
			cfg := testBudgetConfig(1)
			cfg.Policy.MaxInputTokens = 1 // Legacy field cannot reject media.
			g, _ := testGateway(t, cfg, upstream)
			w := httptest.NewRecorder()
			g.ServeHTTP(w, httptest.NewRequest("POST", route, strings.NewReader(string(body))))
			snap, _ := readBudgetSnapshot(g.ledger.path, cfg.RunID)
			if w.Code != 200 || calls.Load() != 1 || snap.EstimatedUSD != 0.0041 || snap.StopReason != "" || snap.UnmeasuredRequests != 0 {
				t.Fatalf("image request rejected or unmetered: status=%d calls=%d budget=%+v", w.Code, calls.Load(), snap)
			}
		})
	}
}

func TestBudgetStopsOnlyWhenAllowanceIsReached(t *testing.T) {
	for _, finalCharge := range []int64{1, 100001} {
		t.Run(fmt.Sprint(finalCharge), func(t *testing.T) {
			cfg := testBudgetConfig(1)
			path := filepath.Join(t.TempDir(), "budget.json")
			l, err := openBudgetLedger(path, cfg)
			if err != nil {
				t.Fatal(err)
			}
			// Spending 95% and then all but one microdollar must still allow
			// requests. The last request can reach or overshoot the allowance.
			for _, charge := range []int64{950000, 49999, finalCharge} {
				id, err := l.admit(0)
				if err != nil {
					t.Fatalf("stopped with allowance remaining: %v", err)
				}
				l.settle(id, &charge)
			}
			if _, err := l.admit(0); !errors.Is(err, errBudgetStopped) {
				t.Fatalf("request after allowance reached was allowed: %v", err)
			}
			snap, err := readBudgetSnapshot(path, cfg.RunID)
			if err != nil {
				t.Fatal(err)
			}
			if snap.StopReason != "budget_exhausted" || snap.Requests != 3 || snap.Denied != 1 || snap.RemainingUSD != 0 || microUSD(snap.EstimatedUSD) != 999999+finalCharge {
				t.Fatalf("wrong boundary: %+v", snap)
			}
			l, err = openBudgetLedger(path, cfg)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = l.admit(0); !errors.Is(err, errBudgetStopped) {
				t.Fatal("restart reset exhausted budget")
			}
		})
	}
}

func TestBudgetFinalizesSavedFindingsWithoutAnotherModelRequest(t *testing.T) {
	workDir := t.TempDir()
	path := filepath.Join(workDir, "report.md")
	if err := os.WriteFile(path, []byte("Saved puffin finding"), 0600); err != nil {
		t.Fatal(err)
	}
	out := &workOut{Report: "brief closing text", Budget: &BudgetSnapshot{LimitUSD: 5, EstimatedUSD: 5.1, RemainingUSD: 0, StopReason: "budget_exhausted"}}
	if err := finalizeBudgetReport(workDir, out); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	for _, want := range []string{"Saved puffin finding", "Budget reached", "5.100000", "findings saved so far"} {
		if !strings.Contains(out.Report, want) || !strings.Contains(string(data), want) {
			t.Errorf("final report lost %q: %s", want, out.Report)
		}
	}
}

func TestBudgetExhaustionLetsProviderSaveItsFinalReport(t *testing.T) {
	cfg := testBudgetConfig(1)
	l, err := openBudgetLedger(filepath.Join(t.TempDir(), "budget.json"), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("BEAM_SWARM_BUDGET_LEDGER", l.path)
	t.Setenv("BEAM_SWARM_BUDGET_RUN_ID", cfg.RunID)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	text, _, events, err := finishProviderSpec(ctx, AgentSpec{
		PromptFile: filepath.Join(t.TempDir(), "prompt.md"),
		Provider:   ProviderSpec{Provider: "claude", Argv: []string{"/bin/sh", "-c", "sleep 1; printf '%s\\n' 'Saved findings'"}},
	}, func(e RunnerEvent) {
		if e.Type == "started" {
			l.stop("budget_exhausted")
		}
	})
	if !isBudgetLimitError(err) || ctx.Err() != nil || !strings.Contains(text, "Saved findings") {
		t.Fatalf("budget exhaustion interrupted finalization: report=%q err=%v", text, err)
	}
	if len(events) == 0 || events[len(events)-1].Phase != "finished" {
		t.Fatalf("budget exhaustion was presented as a failure: %+v", events)
	}
}

func TestBudgetedExperimentCatalogLoads(t *testing.T) {
	ch, err := LoadExperiment(filepath.Join("..", "..", "experiments", "puffin.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if ch.Research.Budget == nil || !ch.Research.Summary.Enabled {
		t.Fatalf("budget config lost: %+v", ch.Research)
	}
	if err := ch.validateBudget(); err != nil {
		t.Fatalf("edited experiment budget is invalid: %v", err)
	}
}

func TestMasterSummaryIsLastModelJobAndIncludesEveryBeam(t *testing.T) {
	var roots atomic.Int64
	c := fakeSupervisor(t, func(_ context.Context, alias string) (Result, error) {
		roots.Add(1)
		budget := &BudgetSnapshot{LimitUSD: 1, EstimatedUSD: 1.02, StopReason: "budget_exhausted", Requests: 1}
		if alias == "alpha" {
			budget.EstimatedUSD, budget.RemainingUSD, budget.StopReason = 1.01, 0, "budget_exhausted"
		}
		body, _ := json.Marshal(workOut{Report: "Finding from " + alias, StopReason: budget.StopReason, Rounds: 1, Provider: "codex", Model: "test-model", Budget: budget, Usage: Usage{Attempts: 1, Reported: true, ReportedAttempts: 1, TotalTokens: 10}})
		return Result{Stdout: string(body)}, nil
	})
	cfg := testBudgetConfig(3)
	cfg.Policy.AgentBudgetUSD = 1
	c.Experiment.Research.Budget = &cfg.Policy
	c.Experiment.Research.Summary = SummaryPolicy{Enabled: true, Master: "first"}
	c.Experiment.Runner = RunnerSpec{Primary: ProviderSpec{Provider: "codex", Model: "test-model"}}
	c.Experiment.Verifier = Verifier{}
	base := c.Client.transport
	var summaries atomic.Int64
	c.Client.transport = func(ctx context.Context, args []string, d time.Duration) (Result, error) {
		if len(args) > 3 && args[1] == "scp" && strings.HasSuffix(args[3], ":/home/beams/swarm/run/summary-task.json") {
			data, err := os.ReadFile(args[2])
			var task summaryTask
			if err != nil || json.Unmarshal(data, &task) != nil || task.Budget == nil || task.Budget.LimitUSD != cfg.Policy.AgentBudgetUSD {
				t.Errorf("summary is not capped at one researcher's allowance: %s %v", data, err)
			}
		}
		if slices.Contains(args, "summarize") {
			if roots.Load() != 2 {
				t.Errorf("summary launched before roots finished: %d", roots.Load())
			}
			ctrl, _ := c.Run.LoadControl()
			if ctrl.State != runControlStop {
				t.Errorf("research still enabled during summary: %+v", ctrl)
			}
			if args[2] != "alpha" {
				t.Errorf("wrong master %s", args[2])
			}
			summaries.Add(1)
			body, _ := json.Marshal(workOut{Report: "Master synthesis", Budget: &BudgetSnapshot{RunID: c.Run.ID, LimitUSD: 1, EstimatedUSD: 2.5, Requests: 1}, Usage: Usage{Attempts: 1, Reported: true, ReportedAttempts: 1, TotalTokens: 5}})
			return Result{Stdout: string(body)}, nil
		}
		return base(ctx, args, d)
	}
	if err := c.Orchestrate(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	rec, err := c.Run.LoadRecord()
	if err != nil {
		t.Fatal(err)
	}
	if summaries.Load() != 1 || rec.Summary == nil || rec.Summary.Status != "completed" || rec.Usage.TotalTokens != 25 {
		t.Fatalf("master summary not accounted once: %+v", rec)
	}
	if !rec.Valid || rec.TerminationReason != "budget_exhausted" {
		t.Fatalf("normal allowance stop made run invalid: %+v", rec)
	}
	if rec.Budget == nil || microUSD(rec.Budget.EstimatedUSD) != 4530000 || rec.Budget.LimitUSD != 2 || rec.Budget.SummaryEstimatedUSD != 2.5 || rec.Budget.RemainingUSD != 0 {
		t.Fatalf("summary budget missing: %+v", rec.Budget)
	}
	data, err := os.ReadFile(filepath.Join(c.Run.Dir, "researchers", "summary.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"Master synthesis", "Finding from alpha", "Finding from beta", "Estimated spend"} {
		if !strings.Contains(string(data), text) {
			t.Errorf("summary omitted %q", text)
		}
	}
}

func TestMasterSummaryWithoutBudget(t *testing.T) {
	c := fakeSupervisor(t, func(context.Context, string) (Result, error) { return fakeWork(VerdictFail), nil })
	c.Experiment.Research.Budget = nil
	c.Experiment.Research.Summary = SummaryPolicy{Enabled: true}
	base := c.Client.transport
	var summaries atomic.Int64
	c.Client.transport = func(ctx context.Context, args []string, d time.Duration) (Result, error) {
		if len(args) > 3 && args[1] == "scp" && strings.HasSuffix(args[3], ":/home/beams/swarm/run/summary-task.json") {
			data, err := os.ReadFile(args[2])
			var task summaryTask
			if err != nil || json.Unmarshal(data, &task) != nil || task.Budget != nil {
				t.Errorf("unbudgeted summary received a gateway policy: %s %v", data, err)
			}
		}
		if slices.Contains(args, "summarize") {
			summaries.Add(1)
			body, _ := json.Marshal(workOut{Report: "Direct model summary", Usage: Usage{Attempts: 1, Reported: true, ReportedAttempts: 1, TotalTokens: 5}})
			return Result{Stdout: string(body)}, nil
		}
		return base(ctx, args, d)
	}
	if err := c.Orchestrate(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	rec, err := c.Run.LoadRecord()
	if err != nil || summaries.Load() != 1 || rec.Summary == nil || rec.Summary.Status != "completed" || rec.Summary.Budget != nil || rec.Budget != nil || !strings.Contains(rec.Summary.Report, "Direct model summary") {
		t.Fatalf("unbudgeted summary: %+v %v", rec.Summary, err)
	}
}

func TestUnbudgetedGuestSkipsGatewayAndPreservesProviderRoutes(t *testing.T) {
	for _, key := range []string{"BEAM_SWARM_BUDGET_URL", "BEAM_SWARM_BUDGET_LEDGER", "BEAM_SWARM_BUDGET_RUN_ID"} {
		t.Setenv(key, "")
	}
	t.Setenv("OPENAI_BASE_URL", "https://beam.example/openai/v1")
	t.Setenv("ANTHROPIC_BASE_URL", "https://beam.example/anthropic")
	path := filepath.Join(t.TempDir(), "budget.json")
	g, err := startBudgetGateway(nil, path)
	if err != nil || g != nil || os.Getenv("OPENAI_BASE_URL") != "https://beam.example/openai/v1" || os.Getenv("ANTHROPIC_BASE_URL") != "https://beam.example/anthropic" {
		t.Fatalf("unbudgeted route was rewritten: %v %v", g, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("unbudgeted run created a ledger")
	}
	for _, provider := range []string{"claude", "codex"} {
		_, args, err := providerArgv(ProviderSpec{Provider: provider}, AgentSpec{})
		if err != nil || strings.Contains(strings.Join(args, " "), "swarm_budget") || slices.Contains(args, "--disallowedTools") || slices.Contains(args, "--setting-sources") {
			t.Fatalf("unbudgeted %s received gateway restrictions: %v %v", provider, args, err)
		}
	}
}

func TestGatewayUsageAndCost(t *testing.T) {
	priced := ModelPricing{InputUSD: 2, OutputUSD: 10, CacheReadUSD: 0.5, CacheWriteUSD: 3}
	for _, tc := range []struct {
		name, provider string
		price          ModelPricing
		frames         []string
		want           int64 // microUSD; -1 means unmeasured
	}{
		{"claude stream", "claude", priced, []string{
			`{"type":"message_start","message":{"usage":{"input_tokens":700,"output_tokens":0,"cache_read_input_tokens":200,"cache_creation_input_tokens":100}}}`,
			`{"type":"message_delta","usage":{"output_tokens":100}}`, `{"type":"message_stop"}`}, 2800},
		{"codex json disjoint cache", "codex", priced, []string{`{"usage":{"input_tokens":1000,"output_tokens":100,"input_tokens_details":{"cached_tokens":200,"cache_write_tokens":100}}}`}, 2800},
		{"codex incomplete is finished", "codex", priced, []string{`{"type":"response.incomplete","response":{"usage":{"input_tokens":100,"output_tokens":10}}}`}, 300},
		{"unset cache prices charge input", "claude", ModelPricing{InputUSD: 2, OutputUSD: 10}, []string{`{"type":"message","usage":{"input_tokens":100,"output_tokens":10,"cache_read_input_tokens":50,"cache_creation_input_tokens":50}}`}, 500},
		{"null fields are unreported", "claude", priced, []string{`{"type":"message","usage":{"input_tokens":10,"output_tokens":5,"cache_creation_input_tokens":null}}`}, 70},
		{"codex null cache detail", "codex", priced, []string{`{"usage":{"input_tokens":10,"output_tokens":5,"input_tokens_details":{"cached_tokens":null}}}`}, 70},
		{"negative output", "claude", priced, []string{`{"type":"message","usage":{"input_tokens":10,"output_tokens":-1000000}}`}, -1},
		{"invalid count is not forgotten", "claude", priced, []string{
			`{"type":"message_start","message":{"usage":{"output_tokens":-1000000}}}`,
			`{"type":"message_delta","usage":{"input_tokens":10,"output_tokens":5}}`, `{"type":"message_stop"}`}, -1},
		{"fractional tokens", "claude", priced, []string{`{"type":"message","usage":{"input_tokens":10.5,"output_tokens":5}}`}, -1},
		{"codex cache above input", "codex", priced, []string{`{"usage":{"input_tokens":100,"output_tokens":10,"input_tokens_details":{"cached_tokens":80,"cache_write_tokens":40}}}`}, -1},
		{"codex negative cache", "codex", priced, []string{`{"usage":{"input_tokens":100,"output_tokens":10,"input_tokens_details":{"cached_tokens":-5}}}`}, -1},
		{"missing output", "claude", priced, []string{`{"type":"message","usage":{"input_tokens":10}}`}, -1},
		{"stream never stopped", "claude", priced, []string{`{"type":"message_start","message":{"usage":{"input_tokens":10,"output_tokens":5}}}`}, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var u gatewayUsage
			for _, f := range tc.frames {
				u.consume(tc.provider, []byte(f))
			}
			got := int64(-1)
			if u.measured() {
				got = gatewayCost(tc.price, u)
			}
			if got != tc.want {
				t.Fatalf("cost = %d, want %d (usage %+v)", got, tc.want, u)
			}
		})
	}
}

func TestLatestBudgetPrefersTheNewerSnapshot(t *testing.T) {
	older := &BudgetSnapshot{Updated: "2026-10-05T10:00:00Z", EstimatedUSD: 1}
	newer := &BudgetSnapshot{Updated: "2026-10-05T10:00:01.5Z", EstimatedUSD: 2}
	if latestBudget(older, newer) != newer || latestBudget(newer, older) != newer || latestBudget(nil, older) != older || latestBudget(older, nil) != older {
		t.Fatal("latestBudget kept a stale snapshot")
	}
}
