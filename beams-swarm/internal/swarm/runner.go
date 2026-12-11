package swarm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// AgentSpec is the goal and environment context handed to a researcher
// process. The harness does not choose the route inside that process.
// Callers: finishProvider, runFailover, and guestDelegateCLI.
type AgentSpec struct {
	RunID      string
	Prompt     string
	PromptFile string
	Provider   ProviderSpec
	WorkDir    string
	Env        []string
}

// RunnerEvent is one observable runner fact. Hidden chain-of-thought is omitted.
// Disk schema: one JSON object per line in events.ndjson. time is RFC3339.
type RunnerEvent struct {
	SessionMode   string    `json:"session_mode,omitempty"`
	ID            string    `json:"id,omitempty"`
	RunID         string    `json:"run_id,omitempty"`
	Attempt       string    `json:"attempt,omitempty"`
	Sequence      uint64    `json:"sequence,omitempty"`
	Phase         string    `json:"phase,omitempty"`
	ToolIDs       []string  `json:"tool_ids,omitempty"`
	Session       string    `json:"session,omitempty"`
	Version       string    `json:"cli_version,omitempty"`
	Effort        string    `json:"effort,omitempty"`
	ContextTokens int64     `json:"context_tokens,omitempty"`
	Time          time.Time `json:"time"`
	Type          string    `json:"type"`
	Text          string    `json:"text,omitempty"`
	Usage         *Usage    `json:"usage,omitempty"`
	Provider      string    `json:"provider,omitempty"`
	Model         string    `json:"model,omitempty"`
	ModelSource   string    `json:"model_source,omitempty"`
}

type providerRunner struct{}

func (providerRunner) Run(ctx context.Context, spec AgentSpec) (<-chan RunnerEvent, <-chan error) {
	events := make(chan RunnerEvent, 32)
	errs := make(chan error, 1)
	go func() {
		defer close(events)
		defer close(errs)
		errs <- runProvider(ctx, spec, events)
	}()
	return events, errs
}

func dirOf(path string) string {
	i := strings.LastIndex(path, "/")
	if i <= 0 {
		return "."
	}
	return path[:i]
}

func runBrainPrompt(ctx context.Context, brain, prompt string) (string, error) {
	text, _, _, err := finishProvider(ctx, ProviderSpec{Provider: brain}, prompt, "", nil)
	return text, err
}

func finishProvider(ctx context.Context, p ProviderSpec, prompt, promptFile string, emit func(RunnerEvent)) (string, Usage, []RunnerEvent, error) {
	return finishProviderSpec(ctx, AgentSpec{Prompt: prompt, PromptFile: promptFile, Provider: p}, emit)
}

func finishProviderSpec(ctx context.Context, spec AgentSpec, emit func(RunnerEvent)) (string, Usage, []RunnerEvent, error) {
	if err := invocationBudgetError(); err != nil {
		return "", Usage{}, nil, err
	}
	invocationCtx := ctx
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	events, errs := providerRunner{}.Run(ctx, spec)
	var text strings.Builder
	var usage Usage
	var saw []RunnerEvent
	attempt := newID()
	var sequence uint64
	record := func(ev RunnerEvent) {
		sequence++
		ev.ID, ev.RunID, ev.Attempt, ev.Sequence = newID(), spec.RunID, attempt, sequence
		if ev.Time.IsZero() {
			ev.Time = time.Now().UTC()
		}
		saw = append(saw, ev)
		if emit != nil {
			emit(ev)
		}
		if ev.Usage != nil {
			// Result usage is a cumulative provider total, not a delta.
			usage = *ev.Usage
		}
		if ev.Type == "result" && strings.TrimSpace(ev.Text) != "" {
			text.Reset()
			text.WriteString(ev.Text)
		}
	}
	heartbeat := time.NewTicker(5 * time.Second)
	defer heartbeat.Stop()
	budgetTick := time.NewTicker(200 * time.Millisecond)
	defer budgetTick.Stop()
	var budgetErr error
	for events != nil {
		select {
		case ev, ok := <-events:
			if !ok {
				events = nil
				continue
			}
			record(ev)
		case <-heartbeat.C:
			record(RunnerEvent{Type: "heartbeat", Provider: spec.Provider.Provider, Model: spec.Provider.Model})
		case <-budgetTick.C:
			if budgetErr == nil {
				budgetErr = invocationBudgetError()
				if budgetErr != nil {
					// A normal budget stop blocks new HTTP requests. Let the
					// active response and local finalization finish naturally.
					if !isBudgetLimitError(budgetErr) {
						cancel()
					}
				}
			}
		}
	}
	err := <-errs
	if budgetErr == nil {
		budgetErr = invocationBudgetError()
	}
	if budgetErr != nil {
		err = budgetErr
	}
	// An interrupted response can lose its usage footer at the research
	// deadline. Retain the accounting gap without hiding the actual stop.
	if stopErr := invocationCtx.Err(); stopErr != nil {
		err = errors.Join(stopErr, err)
	}
	if text.Len() == 0 {
		for i := len(saw) - 1; i >= 0; i-- {
			if (saw[i].Type == "output" || saw[i].Type == "result") && strings.TrimSpace(saw[i].Text) != "" {
				text.WriteString(saw[i].Text)
				break
			}
		}
	}
	usage.Attempts = 1
	usage.AccountingVersion = 2
	if usage.Reported {
		usage.ReportedAttempts = 1
	}
	if usage.CostReported {
		usage.CostedAttempts = 1
	}
	record(RunnerEvent{Type: "accounting", Usage: &usage, Provider: spec.Provider.Provider, Model: spec.Provider.Model})
	if err != nil {
		phase := "failed"
		if errors.Is(err, context.DeadlineExceeded) {
			phase = "timeout"
		} else if errors.Is(err, context.Canceled) {
			phase = "cancelled"
		} else if isBudgetLimitError(err) {
			phase = "finished"
		}
		record(RunnerEvent{Type: "ended", Phase: phase, Text: clip(err.Error(), 240), Provider: spec.Provider.Provider, Model: spec.Provider.Model})
	}
	return text.String(), usage, saw, err
}

func runProvider(ctx context.Context, spec AgentSpec, events chan<- RunnerEvent) error {
	p := spec.Provider
	bin, args, err := providerArgv(p, spec)
	if err != nil {
		return err
	}
	sessionMode := "fresh"
	if len(p.Argv) > 0 {
		sessionMode = "custom_command"
	}
	send(events, RunnerEvent{Type: "started", Text: p.label(), Provider: p.Provider, Model: p.Model, Effort: p.Effort, Version: providerVersion(ctx, p), SessionMode: sessionMode})
	cmd := exec.CommandContext(ctx, bin, args...)
	if dir := strings.TrimSpace(spec.WorkDir); dir != "" {
		cmd.Dir = dir
	}
	if len(spec.Env) > 0 {
		cmd.Env = append(os.Environ(), spec.Env...)
	}
	// Never inherit the SSH session stdin. Native harnesses receive a finite
	// prompt stream, avoiding Linux's per-argument size limit for large summaries.
	// Custom commands get an immediate EOF and use their prompt file instead.
	cmd.Stdin = bytes.NewReader(nil)
	if len(p.Argv) == 0 && (strings.EqualFold(strings.TrimSpace(p.Provider), "codex") || strings.EqualFold(strings.TrimSpace(p.Provider), "claude")) {
		prompt := spec.Prompt
		if !strings.HasSuffix(prompt, "\n") {
			prompt += "\n"
		}
		cmd.Stdin = strings.NewReader(prompt)
	}
	cmd.SysProcAttr = researcherSysProcAttr()
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = 2 * time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return providerErr(p, err, stderr.String())
	}
	// Provider descendants must not keep running after their invocation exits.
	defer syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	var plain strings.Builder
	var result string
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)
	for sc.Scan() {
		line := sc.Text()
		ev, ok := parseProviderStream(line, p)
		if ok {
			if ev.Type == "result" && strings.TrimSpace(ev.Text) != "" {
				result = ev.Text
			}
			send(events, ev)
			continue
		}
		if providerStreamFrame(line, p) {
			continue
		}
		plain.WriteString(line)
		plain.WriteByte('\n')
		send(events, RunnerEvent{Type: "output", Text: clip(line, 240), Provider: p.Provider, Model: p.Model})
	}
	if scanErr := sc.Err(); scanErr != nil {
		// A child may be blocked writing the unread remainder of an oversized
		// frame. Close the pipe and kill its group before waiting for it.
		_ = stdout.Close()
		_ = cmd.Cancel()
		_ = cmd.Wait()
		return fmt.Errorf("provider output: %w", scanErr)
	}
	waitErr := cmd.Wait()
	if result == "" && plain.Len() > 0 {
		send(events, RunnerEvent{Type: "result", Text: plain.String(), Provider: p.Provider, Model: p.Model})
	}
	if waitErr != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return providerErr(p, waitErr, stderr.String()+" "+plain.String())
	}
	send(events, RunnerEvent{Type: "finished", Provider: p.Provider, Model: p.Model})
	return nil
}

func providerArgv(p ProviderSpec, spec AgentSpec) (string, []string, error) {
	if len(p.Argv) > 0 {
		path := strings.TrimSpace(spec.PromptFile)
		if path == "" {
			path = "/home/beams/swarm/work/prompt.md"
		}
		if err := os.MkdirAll(dirOf(path), 0o755); err != nil {
			return "", nil, err
		}
		if err := os.WriteFile(path, []byte(spec.Prompt), 0o600); err != nil {
			return "", nil, err
		}
		argv := make([]string, len(p.Argv))
		for i, a := range p.Argv {
			argv[i] = strings.ReplaceAll(a, "${PROMPT_FILE}", path)
		}
		return argv[0], argv[1:], nil
	}
	switch strings.ToLower(strings.TrimSpace(p.Provider)) {
	case "claude":
		args := []string{"-p", "--dangerously-skip-permissions", "--output-format", "stream-json", "--verbose"}
		if path := os.Getenv("BEAM_SWARM_BUDGET_LEDGER"); path != "" {
			// Hosted search has tool fees outside the configured token rates.
			args = append(args, "--disallowedTools", "WebSearch")
			base := os.Getenv("BEAM_SWARM_BUDGET_URL")
			if base == "" {
				return "", nil, fmt.Errorf("budgeted Claude requires the shared gateway URL")
			}
			// Inline settings override inherited routing. Ignore Beam/user/project
			// defaults that can switch models or start implicit provider fallbacks.
			settings, _ := json.Marshal(map[string]any{"env": claudeBudgetEnv(base), "fallbackModel": []string{}})
			args = append(args, "--setting-sources", "", "--settings", string(settings))
		}
		if m := strings.TrimSpace(p.Model); m != "" {
			args = append(args, "--model", m)
		}
		if e := strings.TrimSpace(p.Effort); e != "" {
			args = append(args, "--effort", e)
		}
		return "claude", args, nil
	case "codex":
		args := []string{"exec", "--json", "--dangerously-bypass-approvals-and-sandbox", "--skip-git-repo-check"}
		if base := os.Getenv("BEAM_SWARM_BUDGET_URL"); base != "" {
			// An explicit provider overrides a configured native/OAuth provider and
			// disables WebSockets, so managed Codex requests use the HTTP gateway.
			// The price table holds short-context rates, which end at 272K input tokens.
			args = append(args, "-c", `web_search="disabled"`, "-c", "model_context_window=272000", "-c", `model_provider="swarm_budget"`, "-c", fmt.Sprintf(`model_providers.swarm_budget={name="Beam budget",base_url=%q,env_key="OPENAI_API_KEY",wire_api="responses",supports_websockets=false,request_max_retries=0,stream_max_retries=0}`, base+"/openai/v1"))
		}
		if m := strings.TrimSpace(p.Model); m != "" {
			args = append(args, "--model", m)
		}
		args = append(args, "-")
		return "codex", args, nil
	default:
		return "", nil, fmt.Errorf("unknown provider %s", p.Provider)
	}
}

func parseProviderStream(line string, p ProviderSpec) (RunnerEvent, bool) {
	if strings.EqualFold(strings.TrimSpace(p.Provider), "codex") {
		return parseCodexStream(line, p)
	}
	return parseClaudeStream(line, p)
}

func providerStreamFrame(line string, p ProviderSpec) bool {
	if strings.EqualFold(strings.TrimSpace(p.Provider), "codex") {
		return codexStreamFrame(line)
	}
	return claudeStreamFrame(line)
}

func parseCodexStream(line string, p ProviderSpec) (RunnerEvent, bool) {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "{") {
		return RunnerEvent{}, false
	}
	var raw map[string]any
	if json.Unmarshal([]byte(line), &raw) != nil {
		return RunnerEvent{}, false
	}
	ev := RunnerEvent{Provider: p.Provider, Model: p.Model}
	switch strings.ToLower(fmt.Sprint(raw["type"])) {
	case "thread.started":
		ev.Type = "session"
		ev.Session, _ = raw["thread_id"].(string)
		return ev, ev.Session != ""
	case "item.started", "item.completed":
		item, _ := raw["item"].(map[string]any)
		kind := strings.ToLower(fmt.Sprint(item["type"]))
		switch kind {
		case "command_execution":
			id, _ := item["id"].(string)
			completed := strings.ToLower(fmt.Sprint(raw["type"])) == "item.completed"
			if completed {
				if id == "" {
					return RunnerEvent{}, false
				}
				ev.Type, ev.Phase, ev.ToolIDs = "tool_result", "tool_finished", []string{id}
				ev.Text = "command completed"
				if status, _ := item["status"].(string); status != "" {
					ev.Text = "command " + status
				}
				return ev, true
			}
			cmd, _ := item["command"].(string)
			cmd = strings.TrimSpace(cmd)
			if cmd == "" {
				return RunnerEvent{}, false
			}
			ev.Type = "tool"
			ev.Phase, ev.ToolIDs = "tool_started", []string{id}
			ev.Text = clip(oneLine(cmd), 120)
			return ev, true
		case "mcp_tool_call", "web_search", "collab_tool_call":
			id, _ := item["id"].(string)
			ev.ToolIDs = []string{id}
			ev.Type, ev.Phase, ev.Text = "tool", "tool_started", kind
			if strings.ToLower(fmt.Sprint(raw["type"])) == "item.completed" {
				ev.Type, ev.Phase, ev.Text = "tool_result", "tool_finished", kind+" completed"
			}
			return ev, true
		case "agent_message":
			if strings.ToLower(fmt.Sprint(raw["type"])) != "item.completed" {
				return RunnerEvent{}, false
			}
			text, _ := item["text"].(string)
			text = strings.TrimSpace(text)
			if text == "" {
				return RunnerEvent{}, false
			}
			ev.Type = "output"
			ev.Text = text
			return ev, true
		default:
			return RunnerEvent{}, false
		}
	case "turn.completed":
		ev.Type = "result"
		if u, ok := usageFromCodex(raw["usage"]); ok {
			ev.Usage = &u
		}
		return ev, true
	case "turn.failed", "error":
		msg := strings.TrimSpace(fmt.Sprint(raw["message"]))
		if msg == "" || msg == "<nil>" {
			if errMap, ok := raw["error"].(map[string]any); ok {
				msg = strings.TrimSpace(fmt.Sprint(errMap["message"]))
			}
		}
		if msg == "" || msg == "<nil>" {
			return RunnerEvent{}, false
		}
		low := strings.ToLower(msg)
		if strings.Contains(low, "reconnect") || strings.Contains(low, "stream disconnected") || strings.Contains(low, "stream closed") {
			return RunnerEvent{}, false
		}
		ev.Type = "output"
		ev.Text = clip(msg, 240)
		return ev, true
	default:
		return RunnerEvent{}, false
	}
}

func usageFromCodex(v any) (Usage, bool) {
	m, ok := v.(map[string]any)
	if !ok || !hasTokenCounts(m) {
		return Usage{}, false
	}
	u := Usage{
		AccountingVersion: 2,
		Reported:          true,
		PartialTokens:     !completeTokenCounts(m),
		InputTokens:       num(m["input_tokens"]),
		OutputTokens:      num(m["output_tokens"]),
		CacheReadTokens:   num(m["cached_input_tokens"]),
	}
	u.InputTokens = max(0, u.InputTokens)
	u.OutputTokens = max(0, u.OutputTokens)
	// Codex includes cached_input_tokens in input_tokens. Normalize to the
	// disjoint categories used by Claude instead of counting the cache twice.
	if u.CacheReadTokens < 0 {
		u.CacheReadTokens = 0
		u.PartialTokens = true
	}
	if tokenCountReported(m["input_tokens"]) {
		if u.CacheReadTokens > u.InputTokens {
			u.CacheReadTokens = u.InputTokens
			u.PartialTokens = true
		}
		u.InputTokens -= u.CacheReadTokens
	}
	u.TotalTokens = u.InputTokens + u.OutputTokens + u.CacheReadTokens
	return u, true
}

func codexStreamFrame(line string) bool {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "{") {
		return false
	}
	var raw map[string]any
	if json.Unmarshal([]byte(line), &raw) != nil {
		return false
	}
	switch strings.ToLower(fmt.Sprint(raw["type"])) {
	case "thread.started", "turn.started", "turn.completed", "turn.failed",
		"item.started", "item.updated", "item.completed", "error":
		return true
	default:
		return false
	}
}

func parseClaudeStream(line string, p ProviderSpec) (RunnerEvent, bool) {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "{") {
		return RunnerEvent{}, false
	}
	var raw map[string]any
	if json.Unmarshal([]byte(line), &raw) != nil {
		return RunnerEvent{}, false
	}
	ev := RunnerEvent{Provider: p.Provider, Model: p.Model}
	switch strings.ToLower(fmt.Sprint(raw["type"])) {
	case "system":
		ev.Type = "session"
		ev.Session, _ = raw["session_id"].(string)
		if model, _ := raw["model"].(string); model != "" {
			ev.Model = model
			ev.ModelSource = "reported"
		}
		return ev, ev.Session != ""
	case "result":
		ev.Type = "result"
		ev.Text = strings.TrimSpace(fmt.Sprint(raw["result"]))
		if ev.Text == "<nil>" {
			ev.Text = ""
		}
		u, reported := usageFrom(raw["usage"])
		if cost, ok := raw["total_cost_usd"].(float64); ok {
			u.CostUSD = cost
			u.CostReported = true
		}
		if reported || u.CostReported {
			ev.Usage = &u
		}
		return ev, true
	case "assistant":
		msg, _ := raw["message"].(map[string]any)
		content, _ := msg["content"].([]any)
		if model, _ := msg["model"].(string); model != "" {
			ev.Model = model
			ev.ModelSource = "reported"
		}
		if u, ok := usageFrom(msg["usage"]); ok {
			ev.ContextTokens = u.PromptTokens() + u.OutputTokens
		}
		var text strings.Builder
		var tools []string
		for _, item := range content {
			block, _ := item.(map[string]any)
			kind := strings.ToLower(fmt.Sprint(block["type"]))
			if kind == "thinking" || kind == "redacted_thinking" {
				continue
			}
			if kind == "text" {
				if s, _ := block["text"].(string); s != "" {
					text.WriteString(s)
				}
			}
			if kind == "tool_use" {
				name, _ := block["name"].(string)
				tools = append(tools, strings.TrimSpace(name))
				id, _ := block["id"].(string)
				ev.ToolIDs = append(ev.ToolIDs, id)
			}
		}
		if len(tools) > 0 {
			ev.Type, ev.Phase = "tool", "tool_started"
			ev.Text = strings.Join(tools, ", ")
			return ev, true
		}
		if text.Len() > 0 {
			ev.Type = "output"
			ev.Text = clip(text.String(), 240)
			return ev, true
		}
		if ev.ContextTokens > 0 {
			ev.Type = "context"
			return ev, true
		}
		return RunnerEvent{}, false
	case "user":
		msg, _ := raw["message"].(map[string]any)
		content, _ := msg["content"].([]any)
		var results []string
		for _, item := range content {
			block, _ := item.(map[string]any)
			if strings.ToLower(fmt.Sprint(block["type"])) != "tool_result" {
				continue
			}
			id, _ := block["tool_use_id"].(string)
			ev.ToolIDs = append(ev.ToolIDs, id)
			if text := summarizeToolResult(block); text != "" {
				results = append(results, text)
			}
		}
		if len(ev.ToolIDs) == 0 {
			return RunnerEvent{}, false
		}
		ev.Type, ev.Phase = "tool", "tool_finished"
		ev.Text = strings.Join(results, "; ")
		if ev.Text == "" {
			ev.Text = "tool completed"
		}
		return ev, true
	default:
		return RunnerEvent{}, false
	}
}

var httpStatusRe = regexp.MustCompile(`(?i)(?:HTTP/\d(?:\.\d)?|=== HTTP)\s+(\d{3})`)

func claudeStreamFrame(line string) bool {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "{") {
		return false
	}
	var raw map[string]any
	if json.Unmarshal([]byte(line), &raw) != nil {
		return false
	}
	switch strings.ToLower(fmt.Sprint(raw["type"])) {
	case "system", "assistant", "user", "result", "stream_event", "progress", "error":
		return true
	default:
		return false
	}
}

func summarizeToolResult(block map[string]any) string {
	text := contentText(block["content"])
	if m := httpStatusRe.FindStringSubmatch(text); len(m) > 1 {
		label := "HTTP " + m[1]
		low := strings.ToLower(text)
		if strings.Contains(low, "<html") || strings.Contains(low, "<!doctype") {
			return label + " HTML"
		}
		return label
	}
	line := oneLine(text)
	if line == "" || line == "<nil>" {
		return ""
	}
	return clip(line, 120)
}

func contentText(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case []any:
		var b strings.Builder
		for _, item := range t {
			if s, ok := item.(string); ok {
				if b.Len() > 0 {
					b.WriteByte('\n')
				}
				b.WriteString(s)
				continue
			}
			m, _ := item.(map[string]any)
			if s, _ := m["text"].(string); s != "" {
				if b.Len() > 0 {
					b.WriteByte('\n')
				}
				b.WriteString(s)
			}
		}
		return b.String()
	default:
		return ""
	}
}

func usageFrom(v any) (Usage, bool) {
	m, ok := v.(map[string]any)
	if !ok || !hasTokenCounts(m) {
		return Usage{}, false
	}
	u := Usage{
		AccountingVersion: 2,
		Reported:          true,
		PartialTokens:     !completeTokenCounts(m),
		InputTokens:       max(0, num(m["input_tokens"])),
		OutputTokens:      max(0, num(m["output_tokens"])),
		CacheReadTokens:   max(0, num(m["cache_read_input_tokens"])),
		CacheWriteTokens:  max(0, num(m["cache_creation_input_tokens"])),
	}
	u.TotalTokens = u.InputTokens + u.OutputTokens + u.CacheReadTokens + u.CacheWriteTokens
	return u, true
}

// Empty/malformed objects are not reports of zero consumption. Preserve a
// partial report's available counts, while marking missing input/output fields.
func hasTokenCounts(m map[string]any) bool {
	for _, key := range []string{"input_tokens", "output_tokens", "cached_input_tokens", "cache_read_input_tokens", "cache_creation_input_tokens"} {
		switch m[key].(type) {
		case float64, int64, json.Number:
			return true
		}
	}
	return false
}

func completeTokenCounts(m map[string]any) bool {
	for _, key := range []string{"input_tokens", "output_tokens"} {
		if !tokenCountReported(m[key]) {
			return false
		}
	}
	return true
}

func tokenCountReported(value any) bool {
	switch value.(type) {
	case float64, int64, json.Number:
		return num(value) >= 0
	}
	return false
}

func num(v any) int64 {
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int64:
		return n
	case json.Number:
		i, _ := n.Int64()
		return i
	default:
		return 0
	}
}

func send(events chan<- RunnerEvent, ev RunnerEvent) {
	if ev.Time.IsZero() {
		ev.Time = time.Now().UTC()
	}
	events <- ev
}

func providerErr(p ProviderSpec, err error, detail string) error {
	detail = clip(strings.TrimSpace(detail), 400)
	if detail == "" {
		return fmt.Errorf("%s: %w", p.label(), err)
	}
	return fmt.Errorf("%s: %w: %s", p.label(), err, detail)
}

// providerUnavailable reports infrastructure failure. A finished answer is not unavailable.
func providerUnavailable(err error, output string) bool {
	if err == nil {
		return strings.TrimSpace(output) == ""
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	blob := strings.ToLower(err.Error())
	needles := []string{
		"rate limit", "rate_limit", "429", "overloaded", "529",
		"unavailable", "connection reset", "connection refused",
		"unauthorized", "401", "403", "quota",
		"api error", "not found", "enoent",
		"stream disconnected", "stream closed", "reconnect",
		"additional input from stdin",
	}
	for _, n := range needles {
		if strings.Contains(blob, n) {
			return true
		}
	}
	return strings.TrimSpace(output) == ""
}

func providerTurnFinished(saw []RunnerEvent) bool {
	for _, ev := range saw {
		if ev.Type == "finished" || ev.Type == "result" {
			return true
		}
	}
	return false
}

// shouldFailover is true when this invocation did not complete a provider turn.
// A partial Codex sentence plus exit 1 is not an answer; the next runner must run.
func shouldFailover(err error, output string, saw []RunnerEvent) bool {
	if errors.Is(err, errBudgetStopped) {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if stdinPoisoned(err) {
		return true
	}
	if providerTurnFinished(saw) {
		return providerUnavailable(err, output)
	}
	if err != nil {
		return true
	}
	return strings.TrimSpace(output) == ""
}

func stdinPoisoned(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "additional input from stdin")
}

func failoverReason(err error) string {
	if err == nil {
		return "empty output"
	}
	blob := strings.ToLower(err.Error())
	switch {
	case strings.Contains(blob, "rate"), strings.Contains(blob, "429"), strings.Contains(blob, "529"), strings.Contains(blob, "overload"), strings.Contains(blob, "quota"):
		return "rate_limit"
	case strings.Contains(blob, "401"), strings.Contains(blob, "403"), strings.Contains(blob, "unauthorized"), strings.Contains(blob, "enoent"), strings.Contains(blob, "not found"):
		return "local"
	default:
		return "provider unavailable"
	}
}

func runFailover(ctx context.Context, chain []ProviderSpec, prompt, healthPath, eventsPath string, post func(Message) error) (string, Usage, ProviderSpec, []Failover, error) {
	var partial string
	var usage Usage
	var switches []Failover
	var used ProviderSpec
	for i, p := range chain {
		if providerDown(healthPath, p.Provider) {
			continue
		}
		body := prompt
		if strings.TrimSpace(partial) != "" {
			body += "\n\nA previous runner stopped because the provider failed. Its partial output follows. Continue the same work on this machine.\n" + clip(partial, 8000)
		}
		text, u, saw, err := finishProvider(ctx, p, body, "", func(ev RunnerEvent) {
			if ev.RunID == "" {
				ev.RunID = loadControlFile(filepath.Join(dirOf(healthPath), "control.json")).RunID
			}
			appendEvent(eventsPath, ev)
		})
		usage = usage.add(u)
		if errors.Is(err, errBudgetStopped) {
			return text, usage, p, switches, err
		}
		finished := providerTurnFinished(saw)
		if !stdinPoisoned(err) && strings.TrimSpace(text) != "" && (err == nil || finished && !providerUnavailable(err, text)) {
			return text, usage, p, switches, nil
		}
		if !shouldFailover(err, text, saw) {
			return text, usage, p, switches, err
		}
		reason := failoverReason(err)
		noteProviderDown(healthPath, p.Provider, reason)
		next := ""
		if i+1 < len(chain) {
			next = chain[i+1].label()
		}
		sw := Failover{From: p.label(), To: next, Reason: reason}
		switches = append(switches, sw)
		appendEvent(eventsPath, RunnerEvent{Type: "failover", Text: sw.From + " -> " + sw.To + " reason: " + reason, Provider: p.Provider, Model: p.Model})
		if post != nil {
			_ = post(Message{Kind: KindRunnerFailover, Text: fmt.Sprintf("provider=%s model=%s next=%s reason=%s", p.Provider, p.Model, next, reason)})
		}
		if strings.TrimSpace(text) != "" {
			partial = strings.TrimSpace(partial + "\n" + text)
		}
		used = p
		if ctx.Err() != nil {
			return partial, usage, used, switches, ctx.Err()
		}
	}
	if len(switches) == 0 {
		return "", usage, used, switches, fmt.Errorf("no healthy provider")
	}
	return partial, usage, used, switches, fmt.Errorf("%s", switches[len(switches)-1].Reason)
}

func appendEvent(path string, ev RunnerEvent) {
	if strings.TrimSpace(path) == "" {
		return
	}
	if ev.Time.IsZero() {
		ev.Time = time.Now().UTC()
	}
	if ev.ID == "" {
		ev.ID = newID()
	}
	if err := os.MkdirAll(dirOf(path), 0o755); err != nil {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	data, err := json.Marshal(ev)
	if err != nil {
		return
	}
	_, _ = f.Write(append(data, '\n'))
}

// agentExecBudget is the remote exec ceiling for one researcher process.
func (c *Supervisor) agentExecBudget() time.Duration {
	budget := workDeadline
	if c != nil && c.Experiment != nil {
		if d := c.Experiment.deadline(); d > budget {
			budget = d
		}
	}
	return budget + time.Minute
}
