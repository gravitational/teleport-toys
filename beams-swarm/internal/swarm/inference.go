package swarm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// Observer features on the controller call Teleport inference directly, using
// the endpoints the researcher harnesses use. Each call is single-shot,
// non-streaming, and returns one structured result.

const inferenceBodyLimit = 4 << 20

var (
	errInferenceTruncated    = errors.New("the model ran out of output tokens before finishing")
	errInferenceUnconfigured = errors.New("no inference endpoint")
)

type inferenceRequest struct {
	Provider    string
	Model       string
	Effort      string
	System      string
	Prompt      string
	Tool        string // name of the structured result
	ToolInfo    string
	Schema      map[string]any
	MaxTokens   int
	Temperature *float64 // Claude only; GPT-5 reasoning models reject it
}

type inferenceResult struct {
	Output   json.RawMessage
	Usage    Usage
	Measured bool
	Priced   bool
	Cost     int64 // microUSD, set when Measured and Priced
	Latency  time.Duration
}

// inferenceError keeps the HTTP status and the provider's short error text.
// Response bodies are never retained.
type inferenceError struct {
	Status int
	Detail string
}

func (e *inferenceError) Error() string {
	switch {
	case e.Status == 0:
		return e.Detail
	case e.Detail == "":
		return fmt.Sprintf("inference HTTP %d", e.Status)
	default:
		return fmt.Sprintf("inference HTTP %d: %s", e.Status, e.Detail)
	}
}

// retryable is false when only a configuration change can make the call work.
func (e *inferenceError) retryable() bool {
	return e.Status == 0 || e.Status == http.StatusRequestTimeout || e.Status == http.StatusConflict ||
		e.Status == http.StatusTooManyRequests || e.Status >= 500
}

type inferenceClient struct {
	http          *http.Client
	getenv        func(string) string
	price         *ModelPricing
	ledger        *budgetLedger // set only together with price
	noTemperature bool          // the model rejected a temperature setting
}

func newInferenceClient(timeout time.Duration) *inferenceClient {
	return &inferenceClient{
		http:   &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		getenv: os.Getenv,
	}
}

// inferenceEndpoint mirrors the budget gateway: Claude speaks the Messages API
// under ANTHROPIC_BASE_URL and Codex the Responses API under OPENAI_BASE_URL.
func inferenceEndpoint(getenv func(string) string, provider string) (string, error) {
	key := ""
	switch provider {
	case "claude":
		key = "ANTHROPIC_BASE_URL"
	case "codex":
		key = "OPENAI_BASE_URL"
	default:
		return "", fmt.Errorf("unknown inference provider %q", provider)
	}
	base := strings.TrimRight(strings.TrimSpace(getenv(key)), "/")
	u, err := url.Parse(base)
	if base == "" || err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return "", fmt.Errorf("%w: %s is not set in this process", errInferenceUnconfigured, key)
	}
	if provider == "codex" {
		return base + "/responses", nil
	}
	if !strings.HasSuffix(base, "/v1") {
		base += "/v1"
	}
	return base + "/messages", nil
}

func inferencePayload(getenv func(string) string, req inferenceRequest) ([]byte, http.Header, error) {
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	var body map[string]any
	switch req.Provider {
	case "claude":
		h.Set("x-api-key", envOr(getenv, "ANTHROPIC_API_KEY", "teleport"))
		h.Set("anthropic-version", "2023-06-01")
		if token := strings.TrimSpace(getenv("ANTHROPIC_AUTH_TOKEN")); token != "" {
			h.Set("Authorization", "Bearer "+token)
		}
		// Standard tier keeps the charge within the configured token rates.
		body = map[string]any{
			"model":      req.Model,
			"max_tokens": req.MaxTokens,
			"system":     []any{map[string]any{"type": "text", "text": req.System + "\n\nAnswer only by calling the " + req.Tool + " tool.", "cache_control": map[string]any{"type": "ephemeral"}}},
			"messages":   []any{map[string]any{"role": "user", "content": req.Prompt}},
			"tools":      []any{map[string]any{"name": req.Tool, "description": req.ToolInfo, "input_schema": req.Schema}},
			// Opus 5.5 rejects a forced tool_choice; a missing call is already an error the caller retries.
			"tool_choice":  map[string]any{"type": "auto"},
			"service_tier": "standard_only",
		}
		if req.Temperature != nil {
			body["temperature"] = *req.Temperature
		}
	case "codex":
		h.Set("Authorization", "Bearer "+envOr(getenv, "OPENAI_API_KEY", "teleport"))
		body = map[string]any{
			"model":             req.Model,
			"instructions":      req.System,
			"input":             []any{map[string]any{"role": "user", "content": req.Prompt}},
			"text":              map[string]any{"format": map[string]any{"type": "json_schema", "name": req.Tool, "description": req.ToolInfo, "schema": req.Schema, "strict": true}},
			"max_output_tokens": req.MaxTokens,
			"store":             false,
			"service_tier":      "default",
		}
		if req.Effort != "" {
			body["reasoning"] = map[string]any{"effort": req.Effort}
		}
	default:
		return nil, nil, fmt.Errorf("unknown inference provider %q", req.Provider)
	}
	data, err := json.Marshal(body)
	return data, h, err
}

func envOr(getenv func(string) string, key, fallback string) string {
	if v := strings.TrimSpace(getenv(key)); v != "" {
		return v
	}
	return fallback
}

// call sends one request. A model that rejects the temperature setting gets
// the request again without it, and later calls leave it out. The rejected
// attempt stays in the result's usage as an unmeasured attempt.
func (c *inferenceClient) call(ctx context.Context, req inferenceRequest) (inferenceResult, error) {
	if c.noTemperature {
		req.Temperature = nil
	}
	out, err := c.send(ctx, req)
	var ie *inferenceError
	if req.Temperature != nil && errors.As(err, &ie) && ie.Status == http.StatusBadRequest && strings.Contains(strings.ToLower(ie.Detail), "temperature") {
		c.noTemperature = true
		req.Temperature = nil
		retry, err := c.send(ctx, req)
		retry.Usage, retry.Latency = out.Usage.add(retry.Usage), out.Latency+retry.Latency
		return retry, err
	}
	return out, err
}

// send makes one HTTP request. With a ledger, admission happens first and
// measured usage is settled at the configured rates; unknown usage is recorded
// as an unmeasured request rather than as free.
func (c *inferenceClient) send(ctx context.Context, req inferenceRequest) (inferenceResult, error) {
	var out inferenceResult
	endpoint, err := inferenceEndpoint(c.getenv, req.Provider)
	if err != nil {
		return out, err
	}
	body, headers, err := inferencePayload(c.getenv, req)
	if err != nil {
		return out, err
	}
	id := ""
	if c.ledger != nil {
		if id, err = c.ledger.admit(gatewayCost(*c.price, gatewayUsage{output: int64(req.MaxTokens)})); err != nil {
			return out, err
		}
		defer func() {
			if id != "" {
				c.ledger.release(id)
			}
		}()
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return out, err
	}
	r.Header = headers
	out.Usage = Usage{AccountingVersion: 2, Attempts: 1}
	started := time.Now()
	resp, err := c.http.Do(r)
	if err != nil {
		out.Latency = time.Since(started)
		return out, &inferenceError{Detail: "inference request failed: " + clip(Scrub(err.Error()), 200)}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, inferenceBodyLimit+1))
	out.Latency = time.Since(started)
	if err != nil || len(data) > inferenceBodyLimit {
		return out, &inferenceError{Detail: "inference response could not be read"}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if id != "" {
			// Providers do not bill a rejected request, as the budget gateway assumes too.
			c.ledger.settle(id, new(int64))
			id = ""
		}
		return out, &inferenceError{Status: resp.StatusCode, Detail: providerErrorText(resp.StatusCode, data)}
	}
	var u gatewayUsage
	u.consume(req.Provider, data)
	if u.measured() {
		out.Measured = true
		out.Usage.InputTokens, out.Usage.OutputTokens = u.input, u.output
		out.Usage.CacheReadTokens, out.Usage.CacheWriteTokens = u.cacheRead, u.cacheWrite
		out.Usage.TotalTokens = u.input + u.output + u.cacheRead + u.cacheWrite
		out.Usage.ReportedAttempts, out.Usage.Reported = 1, true
		if c.price != nil {
			out.Priced, out.Cost = true, gatewayCost(*c.price, u)
			out.Usage.CostUSD = float64(out.Cost) / 1e6
			out.Usage.CostedAttempts, out.Usage.CostReported = 1, true
			if id != "" {
				c.ledger.settle(id, &out.Cost)
				id = ""
			}
		}
	}
	out.Output, err = inferenceOutput(req, data)
	return out, err
}

// providerErrorText extracts the provider's short error message and adds a
// hint for the statuses an operator can act on.
func providerErrorText(status int, data []byte) string {
	var body struct {
		Error   json.RawMessage `json:"error"`
		Message string          `json:"message"`
	}
	text := ""
	if json.Unmarshal(data, &body) == nil {
		var detail struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		}
		var plain string
		switch {
		case json.Unmarshal(body.Error, &detail) == nil && (detail.Type != "" || detail.Message != ""):
			text = strings.Trim(detail.Type+": "+detail.Message, ": ")
		case json.Unmarshal(body.Error, &plain) == nil:
			text = plain
		default:
			text = body.Message
		}
	}
	text = clip(Scrub(strings.Join(strings.Fields(text), " ")), 240)
	hint := ""
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		hint = "this Beam may not be allowed to use the model app"
	case http.StatusNotFound:
		hint = "the model or endpoint was not found"
	}
	switch {
	case text == "":
		return hint
	case hint == "":
		return text
	default:
		return text + " (" + hint + ")"
	}
}

func inferenceOutput(req inferenceRequest, data []byte) (json.RawMessage, error) {
	if req.Provider == "claude" {
		var msg struct {
			StopReason string `json:"stop_reason"`
			Content    []struct {
				Type  string          `json:"type"`
				Name  string          `json:"name"`
				Input json.RawMessage `json:"input"`
			} `json:"content"`
		}
		if err := json.Unmarshal(data, &msg); err != nil {
			return nil, fmt.Errorf("unreadable Claude response: %w", err)
		}
		if msg.StopReason == "max_tokens" {
			return nil, errInferenceTruncated
		}
		for _, block := range msg.Content {
			if block.Type == "tool_use" && block.Name == req.Tool && len(block.Input) > 0 {
				return block.Input, nil
			}
		}
		return nil, fmt.Errorf("the model did not call %s (stop reason %q)", req.Tool, msg.StopReason)
	}
	var resp struct {
		Status     string `json:"status"`
		Incomplete *struct {
			Reason string `json:"reason"`
		} `json:"incomplete_details"`
		Output []struct {
			Type    string `json:"type"`
			Content []struct {
				Type    string `json:"type"`
				Text    string `json:"text"`
				Refusal string `json:"refusal"`
			} `json:"content"`
		} `json:"output"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, fmt.Errorf("unreadable Codex response: %w", err)
	}
	if resp.Status == "incomplete" {
		if resp.Incomplete != nil && resp.Incomplete.Reason != "max_output_tokens" {
			return nil, fmt.Errorf("the response was incomplete: %s", clip(resp.Incomplete.Reason, 80))
		}
		return nil, errInferenceTruncated
	}
	var text strings.Builder
	for _, item := range resp.Output {
		if item.Type != "message" {
			continue
		}
		for _, part := range item.Content {
			switch part.Type {
			case "output_text":
				text.WriteString(part.Text)
			case "refusal":
				return nil, fmt.Errorf("the model refused: %s", clip(Scrub(part.Refusal), 200))
			}
		}
	}
	raw := strings.TrimSpace(text.String())
	if raw == "" || !json.Valid([]byte(raw)) {
		return nil, fmt.Errorf("the model returned no structured result")
	}
	return json.RawMessage(raw), nil
}
