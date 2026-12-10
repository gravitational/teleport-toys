package swarm

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const subagentConfigName = "subagents.json"

type subagentConfig struct {
	Budget  *guestBudget   `json:"budget,omitempty"`
	RunID   string         `json:"run_id,omitempty"`
	Parent  string         `json:"parent,omitempty"`
	Goal    string         `json:"goal,omitempty"`
	Policy  SubagentPolicy `json:"policy"`
	Runners []ProviderSpec `json:"runners,omitempty"`
}

type subagentRecord struct {
	ParentWorker string       `json:"parent_worker,omitempty"`
	ID           string       `json:"id"`
	RunID        string       `json:"run_id,omitempty"`
	Parent       string       `json:"parent,omitempty"`
	Depth        int          `json:"depth"`
	State        string       `json:"state"`
	Task         string       `json:"task"`
	Provider     ProviderSpec `json:"provider,omitempty"`
	Started      string       `json:"started"`
	Finished     string       `json:"finished,omitempty"`
	Usage        Usage        `json:"usage,omitempty"`
	Error        string       `json:"error,omitempty"`
	Result       string       `json:"result,omitempty"`
}

type delegateOptions struct {
	provider string
	model    string
	effort   string
	timeout  time.Duration
	task     string
}

func subagentConfigPath() string {
	return filepath.Join(guestRunDir, subagentConfigName)
}

func subagentRoot() string {
	return filepath.Join(guestWorkDir, "subagents")
}

func subagentRecordsDir() string {
	return filepath.Join(subagentRoot(), "records")
}

func subagentDepth() int {
	n, _ := strconv.Atoi(strings.TrimSpace(os.Getenv("BEAM_SWARM_SUBAGENT_DEPTH")))
	if n < 0 {
		return 0
	}
	return n
}

func isLocalSubagent() bool {
	return subagentDepth() > 0
}

func writeSubagentConfig(spec guestTaskFile, parent string) error {
	policy := spec.Subagents.normalized()
	if !policy.Enabled {
		_ = os.Remove(subagentConfigPath())
		return nil
	}
	cfg := subagentConfig{
		Budget:  spec.Budget,
		RunID:   strings.TrimSpace(spec.RunID),
		Parent:  strings.TrimSpace(parent),
		Goal:    strings.TrimSpace(spec.Goal),
		Policy:  policy,
		Runners: append([]ProviderSpec(nil), spec.Runners...),
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(guestRunDir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(subagentConfigPath(), append(data, '\n'), 0o600)
}

func loadSubagentConfig() (subagentConfig, error) {
	var cfg subagentConfig
	data, err := os.ReadFile(subagentConfigPath())
	if err != nil {
		return cfg, err
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, err
	}
	cfg.Policy = cfg.Policy.normalized()
	if !cfg.Policy.Enabled {
		return cfg, fmt.Errorf("local subagents are disabled")
	}
	if len(cfg.Runners) == 0 {
		return cfg, fmt.Errorf("local subagents have no runner")
	}
	return cfg, nil
}

func parseDelegateOptions(args []string) (delegateOptions, error) {
	var o delegateOptions
	var words []string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--provider":
			if i+1 >= len(args) {
				return o, fmt.Errorf("--provider needs claude or codex")
			}
			o.provider = strings.ToLower(strings.TrimSpace(args[i+1]))
			i++
		case "--model":
			if i+1 >= len(args) {
				return o, fmt.Errorf("--model needs a value")
			}
			o.model = strings.TrimSpace(args[i+1])
			i++
		case "--effort":
			if i+1 >= len(args) {
				return o, fmt.Errorf("--effort needs a value")
			}
			o.effort = strings.TrimSpace(args[i+1])
			i++
		case "--timeout":
			if i+1 >= len(args) {
				return o, fmt.Errorf("--timeout needs a duration")
			}
			d, err := time.ParseDuration(strings.TrimSpace(args[i+1]))
			if err != nil || d <= 0 {
				return o, fmt.Errorf("invalid --timeout %q", args[i+1])
			}
			o.timeout = d
			i++
		case "--name":
			if i+1 >= len(args) {
				return o, fmt.Errorf("--name needs a value")
			}
			// Accepted for CLI compatibility; worker IDs are generated.
			i++
		default:
			words = append(words, args[i])
		}
	}
	o.task = strings.TrimSpace(strings.Join(words, " "))
	if o.task == "" {
		return o, fmt.Errorf("usage: swarm-guest delegate [--async] [--provider claude|codex] [--timeout 5m] TASK")
	}
	if o.provider != "" && o.provider != "auto" && o.provider != "same" && o.provider != "claude" && o.provider != "codex" {
		return o, fmt.Errorf("unknown delegate provider %q", o.provider)
	}
	return o, nil
}

func delegateProvider(cfg subagentConfig, o delegateOptions) ProviderSpec {
	p := cfg.Runners[0]
	if o.provider != "" && o.provider != "same" && o.provider != "auto" {
		p = ProviderSpec{Provider: o.provider}
		for _, runner := range cfg.Runners {
			if runner.Provider == o.provider {
				p = runner
				break
			}
		}
	}
	if o.model != "" {
		p.Model = o.model
	}
	if o.effort != "" {
		p.Effort = o.effort
	}
	return p
}

func acquireSubagentLock(path string) (*os.File, error) {
	for i := 0; i < 100; i++ {
		f, err := processLock(path)
		if err == nil {
			return f, nil
		}
		time.Sleep(10 * time.Millisecond)
	}
	return nil, fmt.Errorf("local delegation lock busy")
}

func acquireSubagentSlot(max int) (*os.File, int, error) {
	dir := filepath.Join(subagentRoot(), "slots")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, 0, err
	}
	for i := 0; i < max; i++ {
		f, err := processLock(filepath.Join(dir, fmt.Sprintf("%02d.lock", i)))
		if err == nil {
			return f, i, nil
		}
	}
	return nil, 0, fmt.Errorf("all %d local subagent slots are busy", max)
}

func subagentRecordCount() int {
	entries, err := os.ReadDir(subagentRecordsDir())
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
			n++
		}
	}
	return n
}

func saveSubagentRecord(r subagentRecord) error {
	if err := os.MkdirAll(subagentRecordsDir(), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(subagentRecordsDir(), r.ID+".json"), append(data, '\n'), 0o600)
}

func listSubagentRecords(runID string) []subagentRecord {
	entries, err := os.ReadDir(subagentRecordsDir())
	if err != nil {
		return nil
	}
	var out []subagentRecord
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(subagentRecordsDir(), e.Name()))
		if err != nil {
			continue
		}
		var r subagentRecord
		if json.Unmarshal(data, &r) != nil {
			continue
		}
		if runID != "" && strings.TrimSpace(r.RunID) != strings.TrimSpace(runID) {
			continue
		}
		out = append(out, r)
	}
	return out
}

func guestDelegatesCLI() error {
	cfg, err := loadSubagentConfig()
	if err != nil {
		return err
	}
	rows := listSubagentRecords(cfg.RunID)
	if len(rows) == 0 {
		fmt.Println("no local workers")
		return nil
	}
	for _, r := range rows {
		detail := strings.TrimSpace(r.Result)
		if detail == "" {
			detail = strings.TrimSpace(r.Error)
		}
		if detail == "" {
			detail = strings.TrimSpace(r.Task)
		}
		fmt.Printf("%s\t%s\t%s\t%s\n", r.ID, r.State, r.Provider.label(), clip(oneLine(detail), 180))
	}
	return nil
}

func stripAsyncDelegateArg(args []string) ([]string, bool) {
	out := make([]string, 0, len(args))
	async := false
	for _, arg := range args {
		if arg == "--async" {
			async = true
			continue
		}
		out = append(out, arg)
	}
	return out, async
}

func launchAsyncDelegate(args []string) error {
	bin, err := os.Executable()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(subagentRoot(), 0o755); err != nil {
		return err
	}
	logPath := filepath.Join(subagentRoot(), "async.log")
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	cmd := exec.Command(bin, append([]string{"delegate"}, args...)...)
	cmd.Stdout = log
	cmd.Stderr = log
	cmd.Env = os.Environ()
	if err := cmd.Start(); err != nil {
		_ = log.Close()
		return err
	}
	pid := cmd.Process.Pid
	_ = cmd.Process.Release()
	_ = log.Close()
	fmt.Printf("queued local worker pid=%d\n", pid)
	return nil
}

func subagentUsage(runID string) (Usage, int) {
	entries, err := os.ReadDir(subagentRecordsDir())
	if err != nil {
		return Usage{}, 0
	}
	var total Usage
	count := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(subagentRecordsDir(), e.Name()))
		if err != nil {
			continue
		}
		var r subagentRecord
		if json.Unmarshal(data, &r) != nil {
			continue
		}
		if runID != "" && strings.TrimSpace(r.RunID) != strings.TrimSpace(runID) {
			continue
		}
		count++
		total = total.add(r.Usage)
	}
	return total, count
}

func delegatePrompt(cfg subagentConfig, id string, depth int, task, workDir string) string {
	nested := "Do not create more local subagents."
	if depth < cfg.Policy.MaxDepth {
		nested = fmt.Sprintf("If another independent investigation would materially help, you may delegate again with swarm-guest delegate. Local delegation depth is limited to %d.", cfg.Policy.MaxDepth)
	}
	return fmt.Sprintf(`You work for root researcher %s on this Beam. You are not a global swarm member. Do not post to the swarm board.

GLOBAL GOAL:
%s

DELEGATED TASK:
%s

Worker id: %s
Workspace: %s
Parent workspace: %s. Inspect it when useful. Do not destroy shared parent files.
%s

Return conclusions, evidence, commands or files worth inspecting, uncertainties, and failed routes. State each fact once. No recap. No private chain-of-thought.
`, cfg.Parent, cfg.Goal, task, id, workDir, guestWorkDir, nested)
}

func subagentEvent(kind, id string, p ProviderSpec, text string) {
	text = strings.ReplaceAll(oneLine(text), "|", "/")
	appendEvent(filepath.Join(guestWorkDir, "events.ndjson"), RunnerEvent{
		Type:     kind,
		Text:     id + "|" + p.label() + "|" + clip(text, 180),
		Provider: p.Provider,
		Model:    p.Model,
	})
}

func guestDelegateCLI(args []string) error {
	syncArgs, async := stripAsyncDelegateArg(args)
	cfg, err := loadSubagentConfig()
	if err != nil {
		return err
	}
	o, err := parseDelegateOptions(syncArgs)
	if err != nil {
		return err
	}
	if err := validateBudgetRunners(cfg.Budget, []ProviderSpec{delegateProvider(cfg, o)}); err != nil {
		return err
	}
	if cfg.Budget != nil {
		if err := invocationBudgetError(); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(subagentRoot(), 0o755); err != nil {
		return err
	}
	if async {
		return launchAsyncDelegate(syncArgs)
	}
	depth := subagentDepth()
	if depth >= cfg.Policy.MaxDepth {
		return fmt.Errorf("local delegation depth %d reached", cfg.Policy.MaxDepth)
	}
	slot, _, err := acquireSubagentSlot(cfg.Policy.MaxConcurrent)
	if err != nil {
		return err
	}
	defer unlockProcess(slot)
	totalLock, err := acquireSubagentLock(filepath.Join(subagentRoot(), "total.lock"))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(subagentRecordsDir(), 0o755); err != nil {
		unlockProcess(totalLock)
		return err
	}
	if n := subagentRecordCount(); n >= cfg.Policy.MaxTotal {
		unlockProcess(totalLock)
		return fmt.Errorf("local delegation budget exhausted: %d/%d", n, cfg.Policy.MaxTotal)
	}
	id := fmt.Sprintf("sub-%d-%d", time.Now().UnixNano(), os.Getpid())
	rec := subagentRecord{
		ID: id, RunID: cfg.RunID, Parent: cfg.Parent, Depth: depth + 1,
		ParentWorker: os.Getenv("BEAM_SWARM_SUBAGENT_ID"),
		State:        "starting", Task: o.task, Started: time.Now().UTC().Format(time.RFC3339),
	}
	p := delegateProvider(cfg, o)
	rec.Provider = p
	if err := saveSubagentRecord(rec); err != nil {
		unlockProcess(totalLock)
		return err
	}
	unlockProcess(totalLock)

	workDir := filepath.Join(subagentRoot(), id)
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return err
	}
	rec.State = "running"
	_ = saveSubagentRecord(rec)
	subagentEvent("subagent_started", id, p, o.task)

	limit, err := time.ParseDuration(cfg.Policy.Timeout)
	if err != nil || limit <= 0 {
		limit = 5 * time.Minute
	}
	if o.timeout > 0 && o.timeout < limit {
		limit = o.timeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	if cfg.Budget != nil {
		cancel()
		ctx, cancel = guestTurnContext(guestRoundDeps{runID: cfg.RunID, controlPath: filepath.Join(guestRunDir, "control.json"), localStopPath: filepath.Join(guestRunDir, "local-workers-stop.json"), turnTimeout: limit}, time.Now())
	}
	defer cancel()
	prompt := delegatePrompt(cfg, id, depth+1, o.task, workDir)
	text, usage, _, runErr := finishProviderSpec(ctx, AgentSpec{
		RunID: cfg.RunID, Prompt: prompt, PromptFile: filepath.Join(workDir, "prompt.md"), Provider: p, WorkDir: workDir,
		Env: []string{fmt.Sprintf("BEAM_SWARM_SUBAGENT_DEPTH=%d", depth+1), "BEAM_SWARM_SUBAGENT_ID=" + id},
	}, func(ev RunnerEvent) {
		appendEvent(filepath.Join(workDir, "events.ndjson"), ev)
		switch ev.Type {
		case "tool":
			subagentEvent("subagent_tool", id, p, ev.Text)
		case "output":
			subagentEvent("subagent_output", id, p, ev.Text)
		}
	})

	rec.Usage = usage
	rec.Finished = time.Now().UTC().Format(time.RFC3339)
	result := strings.TrimSpace(text)
	if result != "" {
		rec.Result = result
		_ = os.WriteFile(filepath.Join(workDir, "result.md"), []byte(result+"\n"), 0o600)
	}
	if runErr != nil {
		rec.State = "failed"
		rec.Error = clip(runErr.Error(), 240)
		_ = saveSubagentRecord(rec)
		subagentEvent("subagent_failed", id, p, rec.Error)
		return runErr
	}
	rec.State = "finished"
	if err := saveSubagentRecord(rec); err != nil {
		return err
	}
	subagentEvent("subagent_finished", id, p, rec.Result)
	fmt.Println(result)
	return nil
}
