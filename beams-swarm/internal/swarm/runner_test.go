package swarm

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestParseClaudeStreamToolResultHTTP(t *testing.T) {
	line := `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"x","content":"HTTP/2 401\r\ndate: Tue, 29 Sep 2026 11:39:47 GMT\r\nwww-authenticate: Basic realm=\"WebDav\""}]}}`
	ev, ok := parseClaudeStream(line, ProviderSpec{Provider: "claude"})
	if !ok || ev.Type != "tool" || ev.Text != "HTTP 401" {
		t.Fatalf("%v %+v", ok, ev)
	}
}

func TestParseClaudeStreamToolResultHTML(t *testing.T) {
	line := `{"type":"user","message":{"content":[{"type":"tool_result","content":"=== HTTP 404 ===\n<!DOCTYPE html><html><head></head></html>"}]}}`
	ev, ok := parseClaudeStream(line, ProviderSpec{Provider: "claude"})
	if !ok || ev.Text != "HTTP 404 HTML" {
		t.Fatalf("%v %+v", ok, ev)
	}
}

func TestParseClaudeStreamAssistantToolUse(t *testing.T) {
	line := `{"type":"assistant","message":{"content":[{"type":"thinking","thinking":"secret"},{"type":"tool_use","name":"Bash"}]}}`
	ev, ok := parseClaudeStream(line, ProviderSpec{Provider: "claude"})
	if !ok || ev.Type != "tool" || ev.Text != "Bash" {
		t.Fatalf("%v %+v", ok, ev)
	}
}

func TestFormatRecentLineHidesStreamJSON(t *testing.T) {
	raw := `{"type":"assistant","message":{"content":[{"type":"thinking","thinking":"nope"}]}}`
	if got := formatRecentLine(raw); got != "" {
		t.Fatalf("leaked %q", got)
	}
	http := `{"type":"user","message":{"content":[{"type":"tool_result","content":"HTTP/2 200\r\ncontent-type: text/plain"}]}}`
	if got := formatRecentLine(http); got != "HTTP 200" {
		t.Fatalf("%q", got)
	}
	if got := formatRecentLine("curl https://www.example.com"); !strings.Contains(got, "example.com") {
		t.Fatalf("%q", got)
	}
}

func TestParseClaudeStreamToolResultTextBlocks(t *testing.T) {
	line := `{"type":"user","message":{"content":[{"type":"tool_result","content":[{"type":"text","text":"HTTP/2 200\nOK"}]}]}}`
	ev, ok := parseClaudeStream(line, ProviderSpec{Provider: "claude"})
	if !ok || ev.Text != "HTTP 200" {
		t.Fatalf("%v %+v", ok, ev)
	}
}

func TestUserFrameWithoutToolResultIsNotOutput(t *testing.T) {
	line := `{"type":"user","message":{"content":[{"type":"text","text":"hello"}]}}`
	if ev, ok := parseClaudeStream(line, ProviderSpec{}); ok {
		t.Fatalf("parsed %+v", ev)
	}
	if !claudeStreamFrame(line) {
		t.Fatal("should skip as stream frame")
	}
}

func TestFormatRecentLineStoredEvents(t *testing.T) {
	http := `{"type":"user","message":{"content":[{"type":"tool_result","content":"HTTP/2 401\r\nwww-authenticate: Basic"}]}}`
	if got := formatRecentLine(http); got != "HTTP 401" {
		t.Fatalf("%q", got)
	}
	if got := formatRecentLine("Bash"); got != "Bash" {
		t.Fatalf("%q", got)
	}
}

func TestResearcherActivityFormatsNDJSON(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BEAM_SWARM_DIR", dir)
	const id = "run-aabbccdd"
	line := `{"type":"output","text":"{\"type\":\"user\",\"message\":{\"content\":[{\"type\":\"tool_result\",\"content\":\"HTTP/2 401\\r\\nwww-authenticate: Basic\"}]}}"}` + "\n"
	line += `{"type":"tool","text":"Bash"}` + "\n"
	line += `{"type":"tool","text":"Bash"}` + "\n"
	mustWrite(t, filepath.Join(dir, "runs", id, "researchers", "alpha", "events.ndjson"), line)
	got := recentFromActivity(runnerActivity(id, "alpha"))
	if len(got) != 2 || got[0] != "HTTP 401" || got[1] != "Bash" {
		t.Fatalf("%v", got)
	}
	act := researcherActivity(id, "alpha", []JournalEvent{{
		UTC: "2026-09-29T12:00:00Z", Kind: "round_started", Beam: "RESEARCHER-alpha", Text: "round 2",
	}}, []BoardLine{{
		UTC: "2026-09-29T12:01:00Z", Kind: KindDiscovery, From: "RESEARCHER-alpha", Text: "open redirect",
	}})
	if len(act) < 3 {
		t.Fatalf("activity %v", act)
	}
	joined := ""
	for _, e := range act {
		joined += e.Kind + ","
	}
	if !strings.Contains(joined, KindDiscovery) || !strings.Contains(joined, "round_started") {
		t.Fatalf("kinds %s", joined)
	}
	if act[0].Kind == "tool" || act[0].Kind == "output" {
		t.Fatalf("untimed runner sorted to front: %+v", act)
	}
}

func TestRunnerActivityScrubsSecrets(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BEAM_SWARM_DIR", dir)
	const id = "run-scrubtest"
	mustWrite(t, filepath.Join(dir, "runs", id, "researchers", "alpha", "events.ndjson"),
		`{"type":"output","time":"2026-09-23T10:00:00Z","text":"hit rt-0123456789abcdef r-0123456789abcdef"}`+"\n")
	got := runnerActivity(id, "alpha")
	if len(got) != 1 || strings.Contains(got[0].Text, "rt-") || strings.Contains(got[0].Text, "r-0123") {
		t.Fatalf("%+v", got)
	}
}

func TestClaudeStreamFrame(t *testing.T) {
	if !claudeStreamFrame(`{"type":"system","subtype":"init"}`) {
		t.Fatal("system")
	}
	if claudeStreamFrame("plain progress") {
		t.Fatal("plain")
	}
}

func TestParseCodexStreamAgentMessage(t *testing.T) {
	line := `{"type":"item.completed","item":{"id":"item_3","type":"agent_message","text":"Repo contains docs."}}`
	ev, ok := parseCodexStream(line, ProviderSpec{Provider: "codex", Model: "gpt-5"})
	if !ok || ev.Type != "output" || ev.Text != "Repo contains docs." {
		t.Fatalf("%v %+v", ok, ev)
	}
}

func TestParseCodexStreamCommand(t *testing.T) {
	line := `{"type":"item.started","item":{"type":"command_execution","command":"bash -lc ls"}}`
	ev, ok := parseCodexStream(line, ProviderSpec{Provider: "codex"})
	if !ok || ev.Type != "tool" || !strings.Contains(ev.Text, "ls") {
		t.Fatalf("%v %+v", ok, ev)
	}
	done := `{"type":"item.completed","item":{"type":"command_execution","command":"bash -lc ls"}}`
	if ev, ok := parseCodexStream(done, ProviderSpec{Provider: "codex"}); ok {
		t.Fatalf("completed command logged twice: %+v", ev)
	}
}

func TestParseCodexStreamCapturesSessionWithoutContent(t *testing.T) {
	line := `{"type":"thread.started","thread_id":"0199"}`
	if ev, ok := parseCodexStream(line, ProviderSpec{Provider: "codex"}); !ok || ev.Type != "session" || ev.Session != "0199" || ev.Text != "" {
		t.Fatalf("session metadata %+v, parsed=%v", ev, ok)
	}
	if !codexStreamFrame(line) {
		t.Fatal("should recognize as a stream frame")
	}
	if ev, ok := parseCodexStream(`{"type":"item.completed","item":{"type":"reasoning","text":"private reasoning"}}`, ProviderSpec{Provider: "codex"}); ok {
		t.Fatalf("reasoning must stay private: %+v", ev)
	}
}

func TestProviderArgvCodexStreamsJSON(t *testing.T) {
	bin, args, err := providerArgv(ProviderSpec{Provider: "codex"}, AgentSpec{Prompt: "go"})
	if err != nil || bin != "codex" {
		t.Fatal(err)
	}
	if !slices.Contains(args, "--json") || !slices.Contains(args, "-") {
		t.Fatalf("args %v", args)
	}
	if slices.Contains(args, "go") {
		t.Fatalf("prompt leaked onto argv: %v", args)
	}
}

func TestClaudeReceivesLargeSummaryThroughStdin(t *testing.T) {
	dir := t.TempDir()
	captured := filepath.Join(dir, "prompt.txt")
	script := `#!/bin/sh
if [ "$1" = "--version" ]; then
  echo fake-claude
  exit 0
fi
cat > "$CAPTURED_PROMPT"
echo '{"type":"result","result":"summary complete"}'
`
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("CAPTURED_PROMPT", captured)
	t.Setenv("BEAM_SWARM_BUDGET_LEDGER", "")
	prompt := strings.Repeat("A Beam returned this finding.\n", 6000)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	text, _, _, err := finishProviderSpec(ctx, AgentSpec{Provider: ProviderSpec{Provider: "claude"}, Prompt: prompt}, nil)
	if err != nil || text != "summary complete" {
		t.Fatalf("large summary failed: %q %v", text, err)
	}
	got, err := os.ReadFile(captured)
	if err != nil || string(got) != prompt {
		t.Fatalf("summary prompt missing from stdin: bytes=%d err=%v", len(got), err)
	}
}

func TestShouldFailoverIncompleteCodexTurn(t *testing.T) {
	err := errExit("codex: exit status 1: Reading additional input from stdin")
	saw := []RunnerEvent{
		{Type: "started", Text: "codex"},
		{Type: "output", Text: "I'll start with the environment"},
	}
	if !shouldFailover(err, saw[1].Text, saw) {
		t.Fatal("partial Codex stream must fail over")
	}
	if shouldFailover(context.DeadlineExceeded, "partial", saw) {
		t.Fatal("deadline is not a failover")
	}
}

func TestShouldNotFailoverCompletedTurn(t *testing.T) {
	err := errExit("exit status 1")
	saw := []RunnerEvent{{Type: "result", Text: "I found nothing useful"}}
	if shouldFailover(err, "I found nothing useful", saw) {
		t.Fatal("a completed answer is not a failover")
	}
}

func TestShouldFailoverStdinEvenAfterResult(t *testing.T) {
	err := errExit("codex: exit status 1: Reading additional input from stdin...")
	saw := []RunnerEvent{
		{Type: "output", Text: "I'll start with the environment"},
		{Type: "result"},
	}
	if !shouldFailover(err, saw[0].Text, saw) {
		t.Fatal("stdin death is not an answer, even if a result frame arrived")
	}
	if !stdinPoisoned(err) {
		t.Fatal("stdin banner must be recognized")
	}
}

func TestParseCodexStreamSkipsReconnect(t *testing.T) {
	line := `{"type":"error","message":"Reconnecting... 1/5 (stream disconnected before completion: stream closed before response.completed)"}`
	if ev, ok := parseCodexStream(line, ProviderSpec{Provider: "codex"}); ok {
		t.Fatalf("reconnect treated as output: %+v", ev)
	}
}

func TestFailoverStdinBannerAfterTurnCompleted(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	mustWrite(t, filepath.Join(dir, "codex"), `#!/bin/sh
printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"partial"}}'
printf '%s\n' '{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":1}}'
echo 'Reading additional input from stdin...' >&2
exit 1
`)
	mustWrite(t, filepath.Join(dir, "claude"), "#!/bin/sh\nprintf '%s\\n' '{\"type\":\"result\",\"result\":\"from claude\",\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}'\n")
	if err := os.Chmod(filepath.Join(dir, "codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, "claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	text, _, used, switches, err := runFailover(context.Background(), []ProviderSpec{{Provider: "codex"}, {Provider: "claude"}}, "do work", filepath.Join(dir, "health.json"), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if used.Provider != "claude" || !strings.Contains(text, "from claude") {
		t.Fatalf("used=%s text=%q", used.Provider, text)
	}
	if len(switches) != 1 || switches[0].From != "codex" {
		t.Fatalf("switches %+v", switches)
	}
}

func TestFailoverFromIncompleteCodexToClaude(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	mustWrite(t, filepath.Join(dir, "codex"), "#!/bin/sh\nprintf '%s\\n' '{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"partial\"}}'\nexit 1\n")
	mustWrite(t, filepath.Join(dir, "claude"), "#!/bin/sh\nprintf '%s\\n' '{\"type\":\"result\",\"result\":\"from claude\",\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}'\n")
	if err := os.Chmod(filepath.Join(dir, "codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, "claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	text, _, used, switches, err := runFailover(context.Background(), []ProviderSpec{{Provider: "codex"}, {Provider: "claude"}}, "do work", filepath.Join(dir, "health.json"), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if used.Provider != "claude" || !strings.Contains(text, "from claude") {
		t.Fatalf("used=%s text=%q", used.Provider, text)
	}
	if len(switches) != 1 || switches[0].From != "codex" {
		t.Fatalf("switches %+v", switches)
	}
}

func TestCodexExecReadsPromptFromStdin(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	mustWrite(t, filepath.Join(dir, "codex"), `#!/bin/sh
prompt=$(cat)
case "$prompt" in
*"unique-prompt-token"*) ;;
*) echo "missing prompt on stdin: $prompt" >&2; exit 1 ;;
esac
printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"from stdin"}}'
printf '%s\n' '{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":1}}'
`)
	if err := os.Chmod(filepath.Join(dir, "codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	text, _, _, err := finishProvider(context.Background(), ProviderSpec{Provider: "codex"}, "unique-prompt-token", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if text != "from stdin" {
		t.Fatalf("text %q", text)
	}
}

func TestFinishProviderKeepsLastCodexMessage(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	mustWrite(t, filepath.Join(dir, "codex"), `#!/bin/sh
printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"preamble"}}'
printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"final answer"}}'
printf '%s\n' '{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":2}}'
`)
	if err := os.Chmod(filepath.Join(dir, "codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	text, _, saw, err := finishProvider(context.Background(), ProviderSpec{Provider: "codex"}, "do work", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if text != "final answer" {
		t.Fatalf("text %q", text)
	}
	if !providerTurnFinished(saw) {
		t.Fatal("turn.completed should finish the turn")
	}
}
