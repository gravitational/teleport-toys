package swarm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

const budgetBodyLimit = 16 << 20

// Beams can select Mantle (or another Claude backend) through inherited flags.
// Budgeted invocations must select the Anthropic Messages route explicitly.
func claudeBudgetEnv(base string) map[string]string {
	return map[string]string{
		"ANTHROPIC_BASE_URL":                     base + "/anthropic",
		"ANTHROPIC_API_URL":                      base + "/anthropic",
		"ANTHROPIC_BEDROCK_MANTLE_BASE_URL":      base + "/anthropic",
		"CLAUDE_CODE_USE_MANTLE":                 "0",
		"CLAUDE_CODE_USE_BEDROCK":                "0",
		"CLAUDE_CODE_USE_VERTEX":                 "0",
		"CLAUDE_CODE_USE_FOUNDRY":                "0",
		"CLAUDE_CODE_USE_ANTHROPIC_AWS":          "0",
		"CLAUDE_CODE_USE_ANTHROPIC_GOOGLE_CLOUD": "0",
		"CLAUDE_CODE_USE_GATEWAY":                "0",
		// Claude Code makes its own Haiku calls; pin them to a priced model.
		"ANTHROPIC_DEFAULT_HAIKU_MODEL": "claude-haiku-4-5-20251001",
		// Beams' provider rejects experimental fields such as context_management.
		// Preserve this compatibility setting when ignoring inherited settings.
		"CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS":   "1",
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1",
	}
}

type budgetGateway struct {
	ledger    *budgetLedger
	policy    BudgetPolicy
	upstreams map[string]string
	client    *http.Client
	server    *http.Server
	url       string
	closeOnce sync.Once
}

func startBudgetGateway(cfg *guestBudget, ledgerPath string) (*budgetGateway, error) {
	if cfg == nil {
		return nil, nil
	}
	l, err := openBudgetLedger(ledgerPath, *cfg)
	if err != nil {
		return nil, err
	}
	g := &budgetGateway{ledger: l, policy: cfg.Policy, upstreams: map[string]string{
		"codex": os.Getenv("OPENAI_BASE_URL"), "claude": os.Getenv("ANTHROPIC_BASE_URL")},
		client: &http.Client{Timeout: 20 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	g.url = "http://" + listener.Addr().String()
	g.server = &http.Server{Handler: g, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = g.server.Serve(listener) }()
	// Local delegates and native CLI subagents inherit these values. The gateway
	// retains the original Teleport URLs and never introduces provider API keys.
	env := claudeBudgetEnv(g.url)
	for key, value := range map[string]string{
		"OPENAI_BASE_URL": g.url + "/openai/v1", "ANTHROPIC_BASE_URL": g.url + "/anthropic",
		"BEAM_SWARM_BUDGET_URL": g.url, "BEAM_SWARM_BUDGET_LEDGER": ledgerPath,
		"BEAM_SWARM_BUDGET_RUN_ID": cfg.RunID,
	} {
		env[key] = value
	}
	for key, value := range env {
		if err := os.Setenv(key, value); err != nil {
			_ = g.server.Close()
			return nil, err
		}
	}
	return g, nil
}

func (g *budgetGateway) close() {
	if g != nil {
		g.closeOnce.Do(func() {
			// Let completed responses settle before taking the final snapshot.
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if err := g.server.Shutdown(ctx); err != nil {
				_ = g.server.Close()
			}
			g.ledger.abandonPending()
		})
	}
}

func (g *budgetGateway) deny(w http.ResponseWriter, reason string, status int) {
	g.ledger.stop(reason)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"type": "budget_error", "code": reason, "message": reason}})
}

func (g *budgetGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Claude probes its configured API URL before invoking the model. This
	// HEAD request carries no inference and needs no upstream/model access.
	if r.Method == http.MethodHead && r.URL.Path == "/anthropic/api/hello" && r.Header.Get("Upgrade") == "" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	provider, path := "", ""
	if strings.HasPrefix(r.URL.Path, "/openai/v1/") {
		provider, path = "codex", strings.TrimPrefix(r.URL.Path, "/openai/v1")
	}
	if strings.HasPrefix(r.URL.Path, "/anthropic/v1/") {
		provider, path = "claude", strings.TrimPrefix(r.URL.Path, "/anthropic/v1")
	}
	paid := r.Method == http.MethodPost && ((provider == "codex" && path == "/responses") || (provider == "claude" && path == "/messages"))
	free := (r.Method == http.MethodPost && ((provider == "codex" && path == "/responses/input_tokens") || (provider == "claude" && path == "/messages/count_tokens"))) || (r.Method == http.MethodGet && path == "/models")
	if provider == "" || (!paid && !free) || r.Header.Get("Upgrade") != "" {
		g.ledger.stopEndpoint("budget_unsupported_endpoint", r.Method+" "+r.URL.Path)
		g.deny(w, "budget_unsupported_endpoint", http.StatusBadRequest)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, budgetBodyLimit))
	if err != nil {
		g.deny(w, "budget_request_too_large", http.StatusBadRequest)
		return
	}
	if free {
		g.forwardFree(w, r, provider, path, body)
		return
	}
	var payload map[string]any
	if json.Unmarshal(body, &payload) != nil {
		g.deny(w, "budget_invalid_request", http.StatusBadRequest)
		return
	}
	model, _ := payload["model"].(string)
	price, ok := g.policy.Models[provider+"/"+model]
	if !ok {
		g.deny(w, "budget_unknown_model", http.StatusBadRequest)
		return
	}
	// Hosted tools, premium tiers and fast mode have charges not represented by token rates.
	if !budgetToolsSupported(provider, payload["tools"]) || payload["background"] == true || (payload["speed"] != nil && payload["speed"] != "standard") {
		g.deny(w, "budget_unsupported_pricing", http.StatusBadRequest)
		return
	}
	if provider == "codex" {
		payload["service_tier"] = "default"
	} else {
		payload["service_tier"] = "standard_only"
	}
	// Hold the reply's worst-case output cost while it runs. Output limits stay
	// the harness's; Codex sends none by default, so assume the 128K maximum.
	key := "max_tokens"
	if provider == "codex" {
		key = "max_output_tokens"
	}
	limit, ok := payload[key].(float64)
	if !ok || limit <= 0 || limit > 1e9 {
		limit = 128000
	}
	reserve := gatewayCost(price, gatewayUsage{output: int64(limit)})
	id, err := g.ledger.admit(reserve)
	for errors.Is(err, errBudgetBusy) {
		// A parallel request waits for in-flight ones to settle rather than fail.
		select {
		case <-r.Context().Done():
			return
		case <-time.After(time.Second):
		}
		id, err = g.ledger.admit(reserve)
	}
	if err != nil {
		reason := "budget_persistence_failed"
		if s, readErr := readBudgetSnapshot(g.ledger.path, g.ledger.state.RunID); readErr == nil && s.StopReason != "" {
			reason = s.StopReason
		}
		g.deny(w, reason, http.StatusPaymentRequired)
		return
	}
	var actual *int64
	defer func() { g.ledger.settle(id, actual) }()
	body, _ = json.Marshal(payload)
	upstream, err := g.request(r.Context(), r.Header, provider, path, body)
	if err != nil {
		http.Error(w, "inference transport failed; usage unavailable", http.StatusBadGateway)
		return
	}
	defer upstream.Body.Close()
	if upstream.StatusCode < 200 || upstream.StatusCode >= 300 {
		// Providers do not bill error replies. Book $0 before the client can
		// retry, so one 429 or 529 does not stop the researcher.
		g.ledger.noteUpstreamStatus(upstream.StatusCode)
		zero := int64(0)
		actual = &zero
		g.ledger.settle(id, actual)
	}
	copyBudgetHeaders(w.Header(), upstream.Header)
	w.WriteHeader(upstream.StatusCode)
	if upstream.StatusCode < 200 || upstream.StatusCode >= 300 {
		_, _ = io.Copy(w, io.LimitReader(upstream.Body, budgetBodyLimit))
		return
	}
	u := gatewayUsage{}
	charge := func() {
		if actual == nil && u.measured() {
			cost := gatewayCost(price, u)
			actual = &cost
			// Persist before the client sees completion and can send its next
			// request. The deferred settlement is harmless once the ID is gone.
			g.ledger.settle(id, actual)
		}
	}
	if strings.Contains(upstream.Header.Get("Content-Type"), "text/event-stream") {
		scanner := bufio.NewScanner(upstream.Body)
		scanner.Buffer(make([]byte, 64*1024), budgetBodyLimit)
		for scanner.Scan() {
			line := scanner.Bytes()
			if bytes.HasPrefix(line, []byte("data:")) {
				u.consume(provider, bytes.TrimSpace(bytes.TrimPrefix(line, []byte("data:"))))
				charge()
			}
			if _, err := w.Write(append(append([]byte(nil), line...), '\n')); err != nil {
				return
			}
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
		}
		if scanner.Err() != nil {
			return
		}
	} else {
		data, err := io.ReadAll(io.LimitReader(upstream.Body, budgetBodyLimit+1))
		if err != nil || len(data) > budgetBodyLimit {
			return
		}
		u.consume(provider, data)
		charge()
		if _, err := w.Write(data); err != nil {
			return
		}
	}
}

func cacheRate(configured, input float64) float64 {
	if configured == 0 {
		return input
	}
	return configured
}

// gatewayCost is the microUSD charge for one measured response. Rates are USD
// per million tokens, so tokens times rate is already microUSD.
func gatewayCost(price ModelPricing, u gatewayUsage) int64 {
	return int64(math.Ceil(float64(u.input)*price.InputUSD + float64(u.output)*price.OutputUSD +
		float64(u.cacheRead)*cacheRate(price.CacheReadUSD, price.InputUSD) + float64(u.cacheWrite)*cacheRate(price.CacheWriteUSD, price.InputUSD)))
}

func budgetToolsSupported(provider string, v any) bool {
	tools, _ := v.([]any)
	for _, item := range tools {
		t, ok := item.(map[string]any)
		if !ok {
			return false
		}
		kind, _ := t["type"].(string)
		if provider == "claude" {
			if kind != "" && kind != "custom" {
				return false
			}
			continue
		}
		if kind == "namespace" {
			if !budgetToolsSupported(provider, t["tools"]) {
				return false
			}
			continue
		}
		// Codex uses this to discover its own deferred tools. Client execution
		// has no hosted tool charge; server/default execution remains blocked.
		if kind == "tool_search" && t["execution"] == "client" {
			continue
		}
		if kind != "function" && kind != "custom" {
			return false
		}
	}
	return true
}

func (g *budgetGateway) request(ctx context.Context, headers http.Header, provider, path string, body []byte) (*http.Response, error) {
	base := strings.TrimRight(g.upstreams[provider], "/")
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, fmt.Errorf("missing Teleport inference endpoint for %s", provider)
	}
	if provider == "claude" && !strings.HasSuffix(base, "/v1") {
		base += "/v1"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	copyBudgetHeaders(req.Header, headers)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept-Encoding", "identity")
	return g.client.Do(req)
}

func copyBudgetHeaders(dst, src http.Header) {
	for key, values := range src {
		switch strings.ToLower(key) {
		case "connection", "keep-alive", "proxy-authenticate", "proxy-authorization", "te", "trailer", "transfer-encoding", "upgrade", "content-length", "content-encoding", "accept-encoding":
			continue
		}
		dst[key] = append([]string(nil), values...)
	}
}

func (g *budgetGateway) forwardFree(w http.ResponseWriter, r *http.Request, provider, path string, body []byte) {
	// Counting endpoints are free; model discovery is intentionally unsupported
	// rather than forwarding arbitrary unmetered endpoints.
	if r.Method != http.MethodPost {
		http.Error(w, "models must be configured explicitly", http.StatusBadRequest)
		return
	}
	resp, err := g.request(r.Context(), r.Header, provider, path, body)
	if err != nil {
		http.Error(w, "token count transport failed", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	copyBudgetHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, io.LimitReader(resp.Body, budgetBodyLimit))
}

type gatewayUsage struct {
	input, output, cacheRead, cacheWrite     int64
	inputSeen, outputSeen, complete, invalid bool
}

func (u gatewayUsage) measured() bool {
	return u.complete && u.inputSeen && u.outputSeen && !u.invalid
}

func (u *gatewayUsage) consume(provider string, data []byte) {
	var raw map[string]any
	if json.Unmarshal(data, &raw) != nil {
		return
	}
	kind, _ := raw["type"].(string)
	usage, _ := raw["usage"].(map[string]any)
	if provider == "codex" {
		if response, ok := raw["response"].(map[string]any); ok {
			usage, _ = response["usage"].(map[string]any)
		}
		u.complete = u.complete || kind == "response.completed" || kind == "response.incomplete" || (kind == "" && usage != nil)
	} else {
		if message, ok := raw["message"].(map[string]any); ok {
			usage, _ = message["usage"].(map[string]any)
		}
		u.complete = u.complete || kind == "message_stop" || kind == "message"
	}
	if usage == nil {
		return
	}
	// Only explicitly reported nonnegative integer categories are usable; null means not reported.
	read := func(key string, dest *int64, seen *bool) {
		if v, ok := usage[key]; ok && v != nil {
			n, ok := v.(float64)
			if !ok || n < 0 || n > 1e9 || n != math.Trunc(n) {
				u.invalid = true
				return
			}
			*dest = int64(n)
			if seen != nil {
				*seen = true
			}
		}
	}
	read("input_tokens", &u.input, &u.inputSeen)
	read("output_tokens", &u.output, &u.outputSeen)
	if provider == "claude" {
		read("cache_read_input_tokens", &u.cacheRead, nil)
		read("cache_creation_input_tokens", &u.cacheWrite, nil)
	} else {
		if details, ok := usage["input_tokens_details"].(map[string]any); ok {
			for key, dest := range map[string]*int64{"cached_tokens": &u.cacheRead, "cache_write_tokens": &u.cacheWrite} {
				if v, ok := details[key]; ok && v != nil {
					n, ok := v.(float64)
					if !ok || n < 0 || n > float64(u.input) || math.Trunc(n) != n {
						u.invalid = true
					} else {
						*dest = int64(n)
					}
				}
			}
		}
		if u.cacheRead+u.cacheWrite > u.input {
			u.invalid = true
		} else {
			u.input -= u.cacheRead + u.cacheWrite
		}
	}
}
