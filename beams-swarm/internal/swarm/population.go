package swarm

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ProviderSpec is one model process. Failover uses the next spec only when
// this process fails, not when the researcher has not solved the task.
// Callers: runnerChain, assignRunners, guest task JSON, ResearcherRecord.
type ProviderSpec struct {
	Provider string   `yaml:"provider" json:"provider,omitempty"`
	Model    string   `yaml:"model,omitempty" json:"model,omitempty"`
	Effort   string   `yaml:"effort,omitempty" json:"effort,omitempty"`
	Argv     []string `yaml:"argv,omitempty" json:"argv,omitempty"`
}

func (p ProviderSpec) label() string {
	name := strings.TrimSpace(p.Provider)
	if name == "" {
		name = "exec"
	}
	if m := strings.TrimSpace(p.Model); m != "" {
		name += "/" + m
	}
	if e := strings.TrimSpace(p.Effort); e != "" {
		name += " effort=" + e
	}
	return name
}

func (p ProviderSpec) known() bool {
	if len(p.Argv) > 0 {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(p.Provider)) {
	case "claude", "codex":
		return true
	default:
		return false
	}
}

// Population assigns providers to researchers. Seed makes the assignment repeatable.
type Population struct {
	Seed       int64       `yaml:"seed" json:"seed,omitempty"`
	Allocation string      `yaml:"allocation,omitempty" json:"allocation,omitempty"`
	Runners    []PopRunner `yaml:"runners" json:"runners,omitempty"`
}

// PopRunner is one slice of a population.
type PopRunner struct {
	Provider string `yaml:"provider" json:"provider"`
	Model    string `yaml:"model,omitempty" json:"model,omitempty"`
	Effort   string `yaml:"effort,omitempty" json:"effort,omitempty"`
	Count    int    `yaml:"count,omitempty" json:"count,omitempty"`
}

func (p PopRunner) spec() ProviderSpec {
	return ProviderSpec{Provider: p.Provider, Model: p.Model, Effort: p.Effort}
}

// Failover is one provider switch on the same beam.
type Failover struct {
	From   string `json:"from"`
	To     string `json:"to,omitempty"`
	Reason string `json:"reason"`
}

// Usage is model consumption reported by a runner. Cost is set only when the provider reports it.
type Usage struct {
	AccountingVersion int     `json:"accounting_version,omitempty"`
	PartialTokens     bool    `json:"partial_tokens,omitempty"`
	InputTokens       int64   `json:"input_tokens,omitempty"`
	OutputTokens      int64   `json:"output_tokens,omitempty"`
	CacheReadTokens   int64   `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens  int64   `json:"cache_write_tokens,omitempty"`
	TotalTokens       int64   `json:"total_tokens,omitempty"`
	CostUSD           float64 `json:"cost_usd,omitempty"`
	Attempts          int     `json:"attempts,omitempty"`
	ReportedAttempts  int     `json:"reported_attempts,omitempty"`
	CostedAttempts    int     `json:"costed_attempts,omitempty"`
	Reported          bool    `json:"reported,omitempty"`
	CostReported      bool    `json:"cost_reported,omitempty"`
}

func (u Usage) add(o Usage) Usage {
	if u.Attempts == 0 && !u.Reported && !u.CostReported {
		u.AccountingVersion = o.AccountingVersion
	} else if o.Attempts > 0 && u.AccountingVersion != o.AccountingVersion {
		u.AccountingVersion = 0
	}
	if u.TotalTokens == 0 {
		u.TotalTokens = u.InputTokens + u.OutputTokens + u.CacheReadTokens + u.CacheWriteTokens
	}
	if o.TotalTokens == 0 {
		o.TotalTokens = o.InputTokens + o.OutputTokens + o.CacheReadTokens + o.CacheWriteTokens
	}
	u.InputTokens += o.InputTokens
	u.OutputTokens += o.OutputTokens
	u.CacheReadTokens += o.CacheReadTokens
	u.CacheWriteTokens += o.CacheWriteTokens
	u.TotalTokens += o.TotalTokens
	u.CostUSD += o.CostUSD
	u.Attempts += o.Attempts
	u.ReportedAttempts += o.ReportedAttempts
	u.CostedAttempts += o.CostedAttempts
	u.Reported = u.Reported || o.Reported
	u.CostReported = u.CostReported || o.CostReported
	u.PartialTokens = u.PartialTokens || o.PartialTokens
	if u.TotalTokens == 0 {
		u.TotalTokens = u.InputTokens + u.OutputTokens + u.CacheReadTokens + u.CacheWriteTokens
	}
	return u
}

// PromptTokens includes uncached inputs and both cache categories. The categories
// are disjoint in accounting version 2; provider wire formats are normalized.
func (u Usage) PromptTokens() int64 {
	return u.InputTokens + u.CacheReadTokens + u.CacheWriteTokens
}

func (u Usage) TokenStatus() string {
	if u.Attempts > 0 && u.ReportedAttempts == u.Attempts && !u.PartialTokens {
		return "reported"
	}
	if u.ReportedAttempts > 0 || u.Reported {
		return "partial"
	}
	return "unavailable"
}

func (u Usage) CostStatus() string {
	if u.Attempts > 0 && u.CostedAttempts == u.Attempts {
		return "reported"
	}
	if u.CostedAttempts > 0 || u.CostUSD > 0 {
		return "partial"
	}
	return "unavailable"
}

func validateProviders(ch Experiment) error {
	check := func(p ProviderSpec) error {
		if strings.TrimSpace(p.Provider) == "" && len(p.Argv) == 0 {
			return nil
		}
		if !p.known() {
			return fmt.Errorf("unknown provider %s", p.Provider)
		}
		return nil
	}
	if err := check(ch.Runner.Primary); err != nil {
		return err
	}
	for _, p := range ch.Runner.Fallback {
		if err := check(p); err != nil {
			return err
		}
	}
	for _, r := range ch.Population.Runners {
		if r.Count < 0 {
			return fmt.Errorf("population count for %s must be >= 0", r.Provider)
		}
		if err := check(r.spec()); err != nil {
			return err
		}
	}
	return nil
}

func assignRunners(aliases []string, pop Population) (map[string]ProviderSpec, error) {
	names := append([]string(nil), aliases...)
	sort.Strings(names)
	out := map[string]ProviderSpec{}
	if len(pop.Runners) == 0 || len(names) == 0 {
		return out, nil
	}
	explicit := false
	for _, r := range pop.Runners {
		if r.Count > 0 {
			explicit = true
		}
	}
	var slots []ProviderSpec
	if explicit {
		for _, r := range pop.Runners {
			if !r.spec().known() {
				return nil, fmt.Errorf("unknown provider %s", r.Provider)
			}
			for i := 0; i < r.Count; i++ {
				slots = append(slots, r.spec())
			}
		}
		if len(slots) != len(names) {
			return nil, fmt.Errorf("population counts %d do not match %d researchers", len(slots), len(names))
		}
	} else {
		for _, r := range pop.Runners {
			if !r.spec().known() {
				return nil, fmt.Errorf("unknown provider %s", r.Provider)
			}
		}
		for len(slots) < len(names) {
			for _, r := range pop.Runners {
				if len(slots) == len(names) {
					break
				}
				slots = append(slots, r.spec())
			}
		}
		rng := rand.New(rand.NewSource(pop.Seed))
		rng.Shuffle(len(slots), func(i, j int) { slots[i], slots[j] = slots[j], slots[i] })
	}
	for i, alias := range names {
		out[alias] = slots[i]
	}
	return out, nil
}

// beamProviderNames is what Teleport Beams preinstall.
// Inference is Anthropic and OpenAI via the beam proxy; there is no Gemini CLI.
// https://goteleport.com/docs/beams/
func beamProviderNames() []string {
	return []string{"claude", "codex"}
}

func availableProviders() []string {
	return append([]string(nil), beamProviderNames()...)
}

func (c *Supervisor) runnerChain(alias, preferred string) []ProviderSpec {
	var primary ProviderSpec
	var fallback []ProviderSpec
	explicitFallback := false
	if c != nil && c.Experiment != nil {
		primary = c.Experiment.Runner.Primary
		fallback = append([]ProviderSpec(nil), c.Experiment.Runner.Fallback...)
		explicitFallback = len(c.Experiment.Runner.Fallback) > 0
		if len(c.Experiment.Runner.Argv) > 0 && strings.TrimSpace(primary.Provider) == "" && len(primary.Argv) == 0 {
			primary = ProviderSpec{Provider: "exec", Argv: append([]string(nil), c.Experiment.Runner.Argv...)}
		}
	}
	if c != nil {
		if assigned, ok := c.assigned[alias]; ok {
			primary = assigned
		}
	}
	if strings.TrimSpace(primary.Provider) == "" && len(primary.Argv) == 0 {
		name := strings.TrimSpace(preferred)
		if name == "" || name == "auto" {
			detected := availableProviders()
			if len(detected) == 0 {
				name = ""
			} else {
				name = detected[0]
			}
		}
		if name == "" {
			return nil
		}
		primary = ProviderSpec{Provider: name}
	}
	chain := []ProviderSpec{primary}
	seen := map[string]struct{}{providerKey(primary): {}}
	for _, p := range fallback {
		k := providerKey(p)
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		chain = append(chain, p)
	}
	if !explicitFallback && (c == nil || c.Experiment == nil || c.Experiment.Research.Budget == nil) {
		for _, name := range beamProviderNames() {
			p := ProviderSpec{Provider: name}
			k := providerKey(p)
			if _, ok := seen[k]; ok {
				continue
			}
			seen[k] = struct{}{}
			chain = append(chain, p)
		}
	}
	return chain
}

func providerKey(p ProviderSpec) string {
	if len(p.Argv) > 0 {
		return "exec:" + strings.Join(p.Argv, " ")
	}
	return strings.ToLower(strings.TrimSpace(p.Provider)) + "/" + strings.TrimSpace(p.Model)
}

type healthState struct {
	Healthy bool     `json:"healthy"`
	Reason  string   `json:"reason,omitempty"`
	Beams   []string `json:"beams,omitempty"`
}

type healthFile struct {
	Providers map[string]healthState `json:"providers"`
}

func loadHealth(path string) healthFile {
	h := healthFile{Providers: map[string]healthState{}}
	data, err := os.ReadFile(path)
	if err != nil {
		return h
	}
	_ = json.Unmarshal(data, &h)
	if h.Providers == nil {
		h.Providers = map[string]healthState{}
	}
	return h
}

func (h healthFile) save(path string) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	if err := os.MkdirAll(dirOf(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(h, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o600)
}

func (h healthFile) blocked(provider string) bool {
	st, ok := h.Providers[strings.ToLower(strings.TrimSpace(provider))]
	return ok && !st.Healthy
}

var (
	healthMu    sync.Mutex
	healthDirty bool
)

const providerQuorum = 3

func circuitWide(reason string) bool {
	return reason == "rate_limit"
}

func noteProviderDown(path, provider, reason string) {
	noteProviderReport(path, provider, reason, "")
}

func noteProviderReport(path, provider, reason, beam string) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	beam = strings.TrimSpace(beam)
	if provider == "" || provider == "exec" {
		return
	}
	healthMu.Lock()
	defer healthMu.Unlock()
	h := loadHealth(path)
	_, existed := h.Providers[provider]
	prev := h.Providers[provider]
	st := prev
	st.Reason = reason
	if beam != "" {
		seen := false
		for _, b := range st.Beams {
			if b == beam {
				seen = true
				break
			}
		}
		if !seen {
			st.Beams = append(st.Beams, beam)
		}
	}
	reporters := len(st.Beams)
	if beam == "" {
		reporters = providerQuorum
	}
	wide := circuitWide(reason) || reporters >= providerQuorum
	already := existed && !prev.Healthy && (circuitWide(prev.Reason) || len(prev.Beams) >= providerQuorum || len(prev.Beams) == 0)
	if wide || already {
		st.Healthy = false
		healthDirty = true
	} else {
		st.Healthy = true
	}
	h.Providers[provider] = st
	_ = h.save(path)
}

func providerDown(path, provider string) bool {
	if loadHealth(path).blocked(provider) {
		return true
	}
	runPath := filepath.Join(dirOf(path), "provider-health-run.json")
	if runPath == path {
		return false
	}
	return loadHealth(runPath).blocked(provider)
}

func (c *Supervisor) resetRemoteProviderHealth(ctx context.Context) {
	if c == nil || c.Client == nil || c.State == nil {
		return
	}
	_ = c.eachAgent(ctx, func(ctx context.Context, m Member) error {
		_, _ = c.Client.Run(ctx, []string{"beams", "exec", m.Alias, "--", "rm", "-f", "/home/beams/swarm/run/provider-health.json", "/home/beams/swarm/run/provider-health-run.json"}, 20*time.Second)
		return nil
	})
}

func failoverFields(text string) (provider, reason string) {
	for _, field := range strings.Fields(text) {
		if strings.HasPrefix(field, "provider=") {
			provider = strings.TrimPrefix(field, "provider=")
		}
		if strings.HasPrefix(field, "reason=") {
			reason = strings.TrimPrefix(field, "reason=")
		}
	}
	return provider, reason
}

func (c *Supervisor) pushProviderHealth(ctx context.Context) {
	healthMu.Lock()
	dirty := healthDirty
	healthDirty = false
	healthMu.Unlock()
	if !dirty || c == nil || c.Client == nil || c.State == nil {
		return
	}
	if c.Run == nil {
		return
	}
	local := c.Run.healthPath()
	_ = c.eachReachableAgent(ctx, func(ctx context.Context, m Member) error {
		if c.agentTransportLive(m.Alias) {
			return nil
		}
		_, _ = c.Client.Run(ctx, []string{"beams", "exec", m.Alias, "--", "mkdir", "-p", "/home/beams/swarm/run"}, 20*time.Second)
		_, _ = c.Client.Run(ctx, []string{"beams", "scp", local, m.Alias + ":/home/beams/swarm/run/provider-health-run.json"}, 20*time.Second)
		return nil
	})
}

var eventPull struct {
	sync.Mutex
	next map[string]time.Time
}

func (c *Supervisor) pullEventTail(ctx context.Context, alias string) {
	alias = strings.TrimSpace(alias)
	if alias == "" || c == nil || c.Client == nil {
		return
	}
	if c.Run == nil {
		return
	}
	if c.agentTransportLive(alias) {
		return
	}
	key := c.Run.ID + ":" + alias
	eventPull.Lock()
	if eventPull.next == nil {
		eventPull.next = map[string]time.Time{}
	}
	if time.Now().Before(eventPull.next[key]) {
		eventPull.Unlock()
		return
	}
	eventPull.next[key] = time.Now().Add(2 * time.Second)
	eventPull.Unlock()
	if c.Run == nil {
		return
	}
	dest := filepath.Join(c.Run.researcherDir(alias), "events.ndjson")
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return
	}
	c.pullObserverSnapshot(ctx, alias, dest)
}

func readOffset(path string) int64 {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func recentFromActivity(act []ActivityEvent) []string {
	out := make([]string, 0, 8)
	for _, e := range act {
		if e.Kind != "tool" && e.Kind != "output" && e.Kind != "failover" {
			continue
		}
		out = append(out, e.Text)
	}
	if len(out) > 8 {
		out = out[len(out)-8:]
	}
	return out
}

func activityBefore(a, b ActivityEvent) bool {
	ta, tb := parseUTC(a.UTC), parseUTC(b.UTC)
	aOK, bOK := !ta.IsZero(), !tb.IsZero()
	switch {
	case aOK && bOK:
		return ta.Before(tb)
	case aOK != bOK:
		return aOK
	default:
		return false
	}
}

const researcherActivityCap = 80

func runnerActivity(runID, alias string) []ActivityEvent {
	dir, err := runDirFor(runID)
	if err != nil {
		return nil
	}
	data, err := os.ReadFile(filepath.Join(dir, "researchers", alias, "events.ndjson"))
	if err != nil {
		return nil
	}
	var out []ActivityEvent
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var ev RunnerEvent
		if json.Unmarshal([]byte(line), &ev) != nil {
			continue
		}
		if ev.Type != "tool" && ev.Type != "output" && ev.Type != "failover" && !strings.HasPrefix(ev.Type, "subagent_") {
			continue
		}
		text := Scrub(formatRecentLine(ev.Text))
		if text == "" {
			continue
		}
		if len(out) > 0 && out[len(out)-1].Kind == ev.Type && out[len(out)-1].Text == text {
			continue
		}
		item := ActivityEvent{Kind: ev.Type, Text: Scrub(text)}
		if !ev.Time.IsZero() {
			item.UTC = ev.Time.UTC().Format(time.RFC3339)
		}
		out = append(out, item)
	}
	return out
}

func subagentViews(runID, alias string) []SubagentView {
	dir, err := runDirFor(runID)
	if err != nil {
		return nil
	}
	data, err := os.ReadFile(filepath.Join(dir, "researchers", alias, "events.ndjson"))
	if err != nil {
		return nil
	}
	by := map[string]*SubagentView{}
	var order []string
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var ev RunnerEvent
		if json.Unmarshal([]byte(line), &ev) != nil || !strings.HasPrefix(ev.Type, "subagent_") {
			continue
		}
		parts := strings.SplitN(ev.Text, "|", 3)
		if len(parts) < 2 || strings.TrimSpace(parts[0]) == "" {
			continue
		}
		id := strings.TrimSpace(parts[0])
		v, ok := by[id]
		if !ok {
			v = &SubagentView{ID: id}
			by[id] = v
			order = append(order, id)
		}
		v.Provider = Scrub(strings.TrimSpace(parts[1]))
		text := ""
		if len(parts) == 3 {
			text = Scrub(strings.TrimSpace(parts[2]))
		}
		switch ev.Type {
		case "subagent_started":
			v.State = "running"
			v.Task = text
		case "subagent_finished":
			v.State = "finished"
			v.Result = text
		case "subagent_failed":
			v.State = "failed"
			v.Result = text
		}
	}
	out := make([]SubagentView, 0, len(order))
	for _, id := range order {
		out = append(out, *by[id])
	}
	return out
}

func researcherActivity(runID, alias string, journal []JournalEvent, messages []BoardLine) []ActivityEvent {
	out := runnerActivity(runID, alias)
	for _, m := range messages {
		if !sameAgent(alias, m.Alias) && !sameAgent(alias, m.From) {
			continue
		}
		text := formatRecentLine(m.Text)
		if text == "" {
			text = clip(oneLine(m.Text), 160)
		}
		out = append(out, ActivityEvent{UTC: m.UTC, Kind: NormalizeKind(m.Kind), Text: Scrub(text)})
	}
	for _, ev := range journal {
		if !sameAgent(alias, ev.Beam) || !researcherJournalKind(ev.Kind) {
			continue
		}
		text := clip(oneLine(ev.Text), 160)
		out = append(out, ActivityEvent{UTC: ev.UTC, Kind: ev.Kind, Text: Scrub(text)})
	}
	sort.SliceStable(out, func(i, j int) bool {
		return activityBefore(out[i], out[j])
	})
	deduped := out[:0]
	for _, e := range out {
		if len(deduped) > 0 && deduped[len(deduped)-1].Kind == e.Kind && deduped[len(deduped)-1].Text == e.Text {
			continue
		}
		deduped = append(deduped, e)
	}
	if len(deduped) > researcherActivityCap {
		deduped = deduped[len(deduped)-researcherActivityCap:]
	}
	return deduped
}

func sameAgent(alias, name string) bool {
	a := aliasKey(alias)
	n := aliasKey(name)
	return a != "" && strings.EqualFold(a, n)
}

func researcherJournalKind(kind string) bool {
	switch kind {
	case "researcher_started", "round_started", "round_finished", "researcher_finished", "runner_failover", "solved", "score", "agent-error":
		return true
	default:
		return false
	}
}

func formatRecentLine(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if ev, ok := parseClaudeStream(s, ProviderSpec{}); ok {
		return clip(oneLine(ev.Text), 160)
	}
	if claudeStreamFrame(s) {
		return ""
	}
	if strings.HasPrefix(s, "{") && strings.Contains(s, `"type"`) {
		return ""
	}
	return clip(oneLine(s), 160)
}

func (c *Supervisor) ingestLifecycle(data []byte, from string) error {
	from = strings.TrimSpace(from)
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var msg Message
		if json.Unmarshal([]byte(line), &msg) != nil || (c.Run != nil && msg.RunID != "" && msg.RunID != c.Run.ID) {
			continue
		}
		life := lifecycleJournalKind(msg.Kind)
		if life == "" {
			continue
		}
		if c.Run != nil {
			if err := c.Run.AppendJournal(life, from, clip(msg.Text, 160)); err != nil {
				return err
			}
		}
		if life == "runner_failover" && c.Run != nil {
			if provider, reason := failoverFields(msg.Text); provider != "" {
				noteProviderReport(c.Run.healthPath(), provider, reason, from)
			}
		}
	}
	return nil
}
