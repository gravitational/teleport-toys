package swarm

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

// Live summaries: while researchers work, the supervisor regularly asks a
// model to describe the run from its own scrubbed RunView. The model writes
// the prose only; time, counts, spend and states on the dashboard always come
// from the RunView itself.

const (
	liveSummaryPrompt          = "live-summary/v1"
	liveSummaryDefaultInterval = 45 * time.Second
	liveSummaryMinInterval     = 20 * time.Second
	liveSummaryTargetUpdates   = 60
	liveSummaryDefaultBudget   = 2.0
	liveSummaryMaxUpdates      = 120 // bounds models without configured prices
	liveSummaryPoll            = 2 * time.Second
	liveSummaryTick            = 10 * time.Second
	liveSummaryManualGap       = 15 * time.Second
	liveSummaryRebuildEvery    = 5
	liveSummaryCallTimeout     = 90 * time.Second
	liveSummaryFirstBackoff    = 30 * time.Second
	liveSummaryMaxBackoff      = 5 * time.Minute
	liveSummaryClosingDelay    = 15 * time.Second // lets final reports and scores land
	liveSummaryExitWait        = 2 * time.Minute
	liveSummaryHistoryLimit    = 50

	liveSummaryFile    = "live-summary.json"
	liveSummaryHistory = "live-summary.ndjson"
	liveSummaryInput   = "live-summary-input.json"
	liveSummaryRequest = "live-summary.request"
	liveSummaryLedger  = "live-summary-budget.json"
)

var liveSummaryDefaultModels = map[string]string{"claude": "claude-sonnet-5", "codex": "openai.gpt-5.6-terra"}

// LiveSummaryPolicy is research.live_summary. Live summaries are on unless
// enabled is false.
type LiveSummaryPolicy struct {
	Enabled   *bool   `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Provider  string  `yaml:"provider,omitempty" json:"provider,omitempty"`
	Model     string  `yaml:"model,omitempty" json:"model,omitempty"`
	Interval  string  `yaml:"interval,omitempty" json:"interval,omitempty"`
	BudgetUSD float64 `yaml:"budget_usd,omitempty" json:"budget_usd,omitempty"`
}

func (p LiveSummaryPolicy) on() bool { return p.Enabled == nil || *p.Enabled }

func (p LiveSummaryPolicy) provider() string {
	if p.Provider == "" {
		return "claude"
	}
	return p.Provider
}

func (p LiveSummaryPolicy) model() string {
	if m := strings.TrimSpace(p.Model); m != "" {
		return m
	}
	return liveSummaryDefaultModels[p.provider()]
}

func (p LiveSummaryPolicy) effort() string {
	if p.provider() == "codex" {
		return "low"
	}
	return ""
}

func (p LiveSummaryPolicy) budget() float64 {
	if p.BudgetUSD > 0 {
		return p.BudgetUSD
	}
	return liveSummaryDefaultBudget
}

// interval widens the default for long runs so the schedule gives a run about
// 60 updates. A configured interval is used as given.
func (p LiveSummaryPolicy) interval(deadline time.Duration) time.Duration {
	if d, err := time.ParseDuration(strings.TrimSpace(p.Interval)); err == nil && p.Interval != "" {
		return max(d, liveSummaryMinInterval)
	}
	return max(liveSummaryDefaultInterval, deadline/liveSummaryTargetUpdates)
}

func (p LiveSummaryPolicy) validate() error {
	switch p.Provider {
	case "", "claude", "codex":
	default:
		return fmt.Errorf("research.live_summary.provider must be claude or codex")
	}
	if strings.ContainsAny(p.Model, " \t\r\n") || len(p.Model) > 120 {
		return fmt.Errorf("research.live_summary.model must be a model id without spaces")
	}
	if p.Interval != "" {
		if d, err := time.ParseDuration(strings.TrimSpace(p.Interval)); err != nil || d < liveSummaryMinInterval {
			return fmt.Errorf("research.live_summary.interval must be a duration of at least %s", liveSummaryMinInterval)
		}
	}
	if !validMoney(p.BudgetUSD) {
		return fmt.Errorf("research.live_summary.budget_usd must be a positive amount")
	}
	return nil
}

// LiveSummaryPolicyView is the effective policy, with defaults filled in.
type LiveSummaryPolicyView struct {
	Enabled   bool    `json:"enabled"`
	Provider  string  `json:"provider"`
	Model     string  `json:"model"`
	Interval  string  `json:"interval"`
	BudgetUSD float64 `json:"budget_usd"`
}

func liveSummaryPolicyView(p LiveSummaryPolicy, deadline time.Duration) LiveSummaryPolicyView {
	return LiveSummaryPolicyView{Enabled: p.on(), Provider: p.provider(), Model: p.model(), Interval: liveDuration(p.interval(deadline)), BudgetUSD: p.budget()}
}

// LiveSummaryRecord is live-summary.json: the narrator's state and its latest
// accepted update. Only the run's supervisor writes it.
type LiveSummaryRecord struct {
	Status          string             `json:"status"` // starting, ok, error, paused, unavailable, final, stopped
	Detail          string             `json:"detail,omitempty"`
	Updating        bool               `json:"updating,omitempty"`
	Provider        string             `json:"provider"`
	Model           string             `json:"model"`
	Prompt          string             `json:"prompt_version"`
	IntervalSeconds int                `json:"interval_seconds"`
	BudgetUSD       float64            `json:"budget_usd"`
	Priced          bool               `json:"priced"`
	Updates         int                `json:"updates"`
	Failures        int                `json:"failures,omitempty"`
	Started         string             `json:"started"`
	Updated         string             `json:"updated"`
	RetryAt         string             `json:"retry_at,omitempty"`
	Usage           Usage              `json:"usage"`
	Budget          *BudgetSnapshot    `json:"budget,omitempty"`
	Latest          *LiveSummaryUpdate `json:"latest,omitempty"`
}

// LiveSummaryUpdate is one accepted model answer, grounded in the packet it
// was given. live-summary.ndjson keeps every update.
type LiveSummaryUpdate struct {
	Sequence        int              `json:"sequence"`
	Generated       string           `json:"generated"`
	EvidenceThrough string           `json:"evidence_through,omitempty"`
	Mode            string           `json:"mode"` // update, rebuild, closing
	Prompt          string           `json:"prompt_version"`
	Provider        string           `json:"provider"`
	Model           string           `json:"model"`
	Stage           string           `json:"stage,omitempty"`
	NewEvents       int              `json:"new_events"`
	Attempts        int              `json:"attempts"`
	LatencyMS       int64            `json:"latency_ms"`
	Usage           Usage            `json:"usage"`
	Headline        string           `json:"headline"`
	Status          string           `json:"status"`
	SinceLast       []string         `json:"since_last"`
	Researchers     []LiveResearcher `json:"researchers"`
	Findings        []LiveFinding    `json:"findings"`
	Attention       []LiveAttention  `json:"attention"`
	Next            string           `json:"next,omitempty"`
}

type LiveResearcher struct {
	Alias    string         `json:"alias"`
	Focus    string         `json:"focus"`
	Signal   string         `json:"signal"`
	Filled   bool           `json:"filled,omitempty"` // built from the researcher's own activity
	Evidence []LiveCitation `json:"evidence,omitempty"`
}

type LiveFinding struct {
	Text     string         `json:"text"`
	Status   string         `json:"status"`
	By       []string       `json:"by,omitempty"`
	Evidence []LiveCitation `json:"evidence"`
}

type LiveAttention struct {
	Level    string         `json:"level"`
	Text     string         `json:"text"`
	Evidence []LiveCitation `json:"evidence"`
}

// LiveCitation is the source event behind a packet id.
type LiveCitation struct {
	ID     string `json:"id"`
	Source string `json:"source"` // board, journal, activity, operator
	Who    string `json:"who,omitempty"`
	Kind   string `json:"kind,omitempty"`
	UTC    string `json:"utc,omitempty"`
	Text   string `json:"text"`
}

// liveNarrator runs in the supervisor process. Only its own goroutine touches
// rec and the scheduling state; finish and stop talk to it through channels.
type liveNarrator struct {
	store    *RunStore
	runID    string
	dir      string
	provider string
	model    string
	effort   string
	interval time.Duration
	client   *inferenceClient

	rec         LiveSummaryRecord
	seen        map[string]bool
	sig         string
	started     time.Time
	lastCall    time.Time
	lastSuccess time.Time
	retryAt     time.Time
	failures    int

	ending    chan string
	finishing atomic.Bool
	cancel    context.CancelFunc
	done      chan struct{}
}

// startLiveSummary starts this run's narrator, or returns nil when the
// experiment opts out. Live summaries never stop or delay a run, so a start
// failure is journaled and the run continues without them.
func (c *Supervisor) startLiveSummary(deadline time.Duration) *liveNarrator {
	if c.Run == nil || c.Experiment == nil || !c.Experiment.Research.LiveSummary.on() {
		return nil
	}
	n, err := newLiveNarrator(c.Run.Dir, c.Run.ID, c.Experiment, deadline, os.Getenv)
	if err != nil {
		_ = c.appendJournal("live-summary", "", "Live summaries are off for this run: "+err.Error())
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	n.cancel = cancel
	go n.run(ctx)
	return n
}

func newLiveNarrator(dir, runID string, ch *Experiment, deadline time.Duration, getenv func(string) string) (*liveNarrator, error) {
	policy := ch.Research.LiveSummary
	now := time.Now()
	n := &liveNarrator{
		store: &RunStore{root: filepath.Dir(filepath.Dir(dir))}, runID: runID, dir: dir,
		provider: policy.provider(), model: policy.model(), effort: policy.effort(), interval: policy.interval(deadline),
		client: newInferenceClient(liveSummaryCallTimeout), seen: map[string]bool{}, started: now,
		ending: make(chan string, 1), done: make(chan struct{}), cancel: func() {},
	}
	n.client.getenv = getenv
	n.rec = LiveSummaryRecord{Status: "starting", Provider: n.provider, Model: n.model, Prompt: liveSummaryPrompt,
		IntervalSeconds: int(n.interval / time.Second), BudgetUSD: policy.budget(), Started: stamp(now)}
	if price := liveSummaryPricing(ch, n.store.root, n.provider, n.model); price != nil {
		ledger, err := openBudgetLedger(filepath.Join(dir, liveSummaryLedger), guestBudget{RunID: runID, LimitUSD: policy.budget(),
			Policy: BudgetPolicy{Models: map[string]ModelPricing{n.provider + "/" + n.model: *price}}})
		if err != nil {
			return nil, err
		}
		n.client.price, n.client.ledger, n.rec.Priced = price, ledger, true
	}
	if _, err := inferenceEndpoint(getenv, n.provider); err != nil {
		n.rec.Status, n.rec.Detail = "unavailable", liveSentence(err.Error())
	}
	return n, n.save()
}

// liveSummaryPricing uses the experiment's own budget rates, then the shared
// estimate file in the store root (controller) or beside it (local checkout).
// Without rates only tokens are recorded.
func liveSummaryPricing(ch *Experiment, root, provider, model string) *ModelPricing {
	if ch != nil && ch.Research.Budget != nil {
		if p, ok := budgetModelPricing(*ch.Research.Budget, provider, model); ok {
			return &p
		}
	}
	for _, path := range []string{filepath.Join(root, budgetEstimateFile), filepath.Join(filepath.Dir(root), budgetEstimateFile)} {
		probe := Experiment{Research: Research{Budget: &BudgetPolicy{PricingFile: path}}}
		if probe.resolveBudgetPricing(path) != nil {
			continue
		}
		p, ok := budgetModelPricing(*probe.Research.Budget, provider, model)
		if ok && validMoney(p.InputUSD) && validMoney(p.OutputUSD) && validMoney(p.CacheReadUSD) && validMoney(p.CacheWriteUSD) {
			return &p
		}
	}
	return nil
}

func (n *liveNarrator) run(ctx context.Context) {
	defer close(n.done)
	if n.terminal() {
		return
	}
	poll := time.NewTicker(liveSummaryPoll)
	defer poll.Stop()
	var last time.Time
	for {
		select {
		case <-ctx.Done():
			n.exit()
			return
		case ending := <-n.ending:
			n.closing(ctx, ending)
			n.exit()
			return
		case now := <-poll.C:
			requested := n.requested()
			if !requested && now.Sub(last) < liveSummaryTick {
				continue
			}
			last = now
			n.tick(ctx, now, requested)
		}
	}
}

// tick decides whether an update is due. Updates come when there is new
// evidence and the interval has passed, right away on a stage change, hold,
// resume or stop, and on an operator's refresh request. Every fifth update is
// a rebuild without the previous update, so mistakes cannot compound.
func (n *liveNarrator) tick(ctx context.Context, now time.Time, requested bool) {
	if n.terminal() {
		if requested {
			n.ackRequest()
		}
		return
	}
	if requested && now.Sub(n.lastCall) < liveSummaryManualGap {
		return // served once the gap has passed
	}
	if !requested && now.Before(n.retryAt) {
		return
	}
	if !n.rec.Priced && n.rec.Updates >= liveSummaryMaxUpdates {
		n.halt("paused", fmt.Sprintf("Live summaries stopped after %d updates, the most one run without model prices gets. The closing update still comes.", liveSummaryMaxUpdates))
		return
	}
	v, err := n.store.View(n.runID)
	if err != nil {
		return
	}
	unseen, work := liveUnseen(v, n.seen)
	var due bool
	switch {
	case requested, n.failures > 0:
		due = true
	case n.rec.Updates == 0:
		due = work > 0 || now.Sub(n.started) >= n.interval
	case liveSignature(v) != n.sig:
		due = now.Sub(n.lastCall) >= liveSummaryManualGap
	default:
		due = unseen > 0 && now.Sub(n.lastSuccess) >= n.interval
	}
	if !due {
		return
	}
	if requested {
		n.ackRequest()
	}
	mode := "update"
	if requested || n.failures > 0 || n.rec.Updates == 0 || (n.rec.Updates+1)%liveSummaryRebuildEvery == 0 {
		mode = "rebuild"
	}
	n.update(ctx, v, mode, "", now)
}

// update asks for one summary. A truncated or rejected answer gets one retry
// with the reason attached; a second failure keeps the last good update.
func (n *liveNarrator) update(ctx context.Context, v RunView, mode, ending string, now time.Time) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*liveSummaryCallTimeout)
	defer cancel()
	n.lastCall = now
	n.rec.Updating = true
	_ = n.save()
	defer func() {
		n.rec.Updating = false
		_ = n.save()
	}()
	p := buildLivePacket(v, n.seen, n.rec.Latest, mode, ending, now)
	var usage Usage
	var latency time.Duration
	repair := ""
	for attempt := 1; ; attempt++ {
		res, err := n.client.call(ctx, p.request(n.provider, n.model, n.effort, repair))
		usage, latency = usage.add(res.Usage), latency+res.Latency
		n.rec.Usage = n.rec.Usage.add(res.Usage)
		var u LiveSummaryUpdate
		var problems []string
		switch {
		case errors.Is(err, errInferenceTruncated):
			problems = []string{"the answer was cut off before it finished, so keep every text field short"}
		case err != nil:
			n.fail(err, now)
			return false
		default:
			u, problems = p.validate(res.Output)
		}
		if len(problems) == 0 {
			n.commit(v, p, u, mode, attempt, latency, usage, now)
			return true
		}
		if attempt == 2 {
			n.fail(fmt.Errorf("the answer was rejected twice: %s", strings.Join(problems, "; ")), now)
			return false
		}
		repair = strings.Join(problems, "; ") + "."
	}
}

func (n *liveNarrator) commit(v RunView, p *livePacket, u LiveSummaryUpdate, mode string, attempts int, latency time.Duration, usage Usage, now time.Time) {
	u.Sequence = n.rec.Updates + 1
	u.Generated, u.EvidenceThrough = stamp(now), stamp(p.through)
	u.Mode, u.Prompt, u.Provider, u.Model = mode, liveSummaryPrompt, n.provider, n.model
	if v.Stage != nil {
		u.Stage = v.Stage.Label
	}
	u.NewEvents, u.Attempts, u.LatencyMS, u.Usage = p.fresh, attempts, latency.Milliseconds(), usage
	switch {
	case mode == "closing":
		u.Status = "ended"
	case v.State == "hold":
		u.Status = "hold"
	case v.State == "stopped":
		u.Status = "stopped"
	}
	for _, key := range p.unseen {
		n.seen[key] = true
	}
	n.sig, n.lastSuccess, n.failures, n.retryAt = liveSignature(v), now, 0, time.Time{}
	n.rec.Updates++
	n.rec.Status, n.rec.Detail, n.rec.Failures, n.rec.RetryAt = "ok", "", 0, ""
	if mode == "closing" {
		n.rec.Status = "final"
	}
	n.rec.Latest = &u
	if data, err := json.Marshal(u); err == nil {
		appendLiveHistory(n.dir, data)
	}
	if data, err := json.MarshalIndent(p.body, "", "  "); err == nil {
		_ = atomicObserverWrite(filepath.Join(n.dir, liveSummaryInput), data)
	}
}

// fail backs off from 30s, doubling up to 5 minutes; errors only a
// configuration change can fix wait the full 5 minutes. A missing endpoint or
// the spending cap ends updates for the run.
func (n *liveNarrator) fail(err error, now time.Time) {
	switch {
	case errors.Is(err, errBudgetStopped):
		detail := fmt.Sprintf("Paused at this run's $%.2f live summary cap.", n.rec.BudgetUSD)
		if !strings.Contains(err.Error(), "budget_exhausted") {
			detail = "Paused because live summary spend could not be recorded."
		}
		n.halt("paused", detail)
		return
	case errors.Is(err, errInferenceUnconfigured):
		n.halt("unavailable", liveSentence(err.Error()))
		return
	case errors.Is(err, context.Canceled):
		return
	}
	n.failures++
	backoff := min(liveSummaryFirstBackoff<<min(n.failures-1, 4), liveSummaryMaxBackoff)
	var ie *inferenceError
	if errors.As(err, &ie) && !ie.retryable() {
		backoff = liveSummaryMaxBackoff
	}
	n.retryAt = now.Add(backoff)
	n.rec.Status, n.rec.Failures, n.rec.RetryAt = "error", n.failures, stamp(n.retryAt)
	n.rec.Detail = liveSentence(clip(Scrub(err.Error()), 300))
}

func (n *liveNarrator) halt(status, detail string) {
	n.rec.Status, n.rec.Detail, n.rec.RetryAt = status, detail, ""
	n.retryAt = time.Time{}
	_ = n.save()
}

func (n *liveNarrator) terminal() bool { return !n.rec.live() }

// live is true while the narrator may still change the record.
func (r *LiveSummaryRecord) live() bool {
	switch r.Status {
	case "starting", "ok", "error":
		return true
	}
	return false
}

// closing is the last update, made once research has ended. A pause still
// gets it: the update cap pauses only routine updates, and a spent budget
// refuses the call before it is sent.
func (n *liveNarrator) closing(ctx context.Context, ending string) {
	if n.terminal() && n.rec.Status != "paused" {
		return
	}
	select {
	case <-ctx.Done():
		return
	case <-time.After(liveSummaryClosingDelay):
	}
	v, err := n.store.View(n.runID)
	if err != nil {
		return
	}
	if !n.update(ctx, v, "closing", ending, time.Now()) && !n.terminal() {
		n.rec.Status, n.rec.RetryAt = "stopped", ""
		n.rec.Detail = "The closing update failed. " + n.rec.Detail
	}
}

func (n *liveNarrator) exit() {
	if !n.terminal() {
		n.rec.Status, n.rec.RetryAt = "stopped", ""
		n.rec.Detail = "Research ended before a closing update."
	}
	n.rec.Updating = false
	_ = n.save()
}

// finish asks for the closing update and returns at once, so the supervisor
// never waits on it while collecting results.
func (n *liveNarrator) finish(verdict, termination string, passed bool) {
	if n == nil {
		return
	}
	n.finishing.Store(true)
	select {
	case n.ending <- liveEndingText(verdict, termination, passed):
	default:
	}
}

// stop gives a requested closing update up to wait to finish, then ends the
// narrator.
func (n *liveNarrator) stop(wait time.Duration) {
	if n == nil {
		return
	}
	if n.finishing.Load() {
		select {
		case <-n.done:
		case <-time.After(wait):
		}
	}
	n.cancel()
	select {
	case <-n.done:
	case <-time.After(5 * time.Second):
	}
}

func liveEndingText(verdict, termination string, passed bool) string {
	switch {
	case passed || verdict == "pass":
		return "The verifier confirmed the goal, so research stopped."
	case termination == "deadline":
		return "Research reached its time limit."
	case termination == "operator_stop":
		return "An operator stopped the research."
	case termination == "cancelled":
		return "The supervisor was interrupted, so research was cancelled."
	case termination == "halt":
		return "The supervisor halted research because it could not continue safely."
	case verdict == "fail":
		return "The verifier rejected the reported result."
	default:
		return "Every researcher finished its work."
	}
}

func (n *liveNarrator) requested() bool {
	_, err := os.Stat(filepath.Join(n.dir, liveSummaryRequest))
	return err == nil
}

func (n *liveNarrator) ackRequest() {
	_ = os.Remove(filepath.Join(n.dir, liveSummaryRequest))
}

func (n *liveNarrator) save() error {
	n.rec.Updated = stamp(time.Now())
	if n.client.ledger != nil {
		if b, err := readBudgetSnapshot(filepath.Join(n.dir, liveSummaryLedger), n.runID); err == nil {
			n.rec.Budget = b
		}
	}
	data, err := json.MarshalIndent(n.rec, "", "  ")
	if err != nil {
		return err
	}
	return atomicObserverWrite(filepath.Join(n.dir, liveSummaryFile), data)
}

func appendLiveHistory(dir string, line []byte) {
	f, err := os.OpenFile(filepath.Join(dir, liveSummaryHistory), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(line, '\n'))
}

func liveSentence(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return s
	}
	s = strings.ToUpper(s[:1]) + s[1:]
	if !strings.HasSuffix(s, ".") {
		s += "."
	}
	return s
}

func readLiveSummary(dir string) *LiveSummaryRecord {
	data, err := os.ReadFile(filepath.Join(dir, liveSummaryFile))
	if err != nil {
		return nil
	}
	var rec LiveSummaryRecord
	if json.Unmarshal(data, &rec) != nil {
		return nil
	}
	return &rec
}

// readLiveSummaryHistory returns up to limit updates, newest first.
func readLiveSummaryHistory(dir string, limit int) []LiveSummaryUpdate {
	out := []LiveSummaryUpdate{}
	f, err := os.Open(filepath.Join(dir, liveSummaryHistory))
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		var u LiveSummaryUpdate
		if json.Unmarshal(sc.Bytes(), &u) != nil {
			continue
		}
		out = append(out, u)
		if len(out) > limit {
			out = out[1:]
		}
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// requestLiveSummaryRefresh asks the run's narrator for an update now. The
// narrator polls for this file and removes it once served.
func requestLiveSummaryRefresh(dir, by string) error {
	data, err := json.Marshal(map[string]string{"utc": stamp(time.Now()), "by": by})
	if err != nil {
		return err
	}
	return atomicObserverWrite(filepath.Join(dir, liveSummaryRequest), data)
}

// LiveSummaryProbe is the result of one minimal structured call through the
// path the narrator uses.
type LiveSummaryProbe struct {
	Provider string
	Model    string
	Endpoint string
	Latency  time.Duration
	Usage    Usage
	Measured bool
	Output   string
}

// ProbeLiveSummary checks that this process can reach the model with a forced
// structured answer. Called from cmd/swarm live-summary probe.
func ProbeLiveSummary(ctx context.Context, provider, model string) (LiveSummaryProbe, error) {
	policy := LiveSummaryPolicy{Provider: provider, Model: model}
	if err := policy.validate(); err != nil {
		return LiveSummaryProbe{}, err
	}
	out := LiveSummaryProbe{Provider: policy.provider(), Model: policy.model()}
	endpoint, err := inferenceEndpoint(os.Getenv, out.Provider)
	if err != nil {
		return out, err
	}
	out.Endpoint = Scrub(endpoint)
	zero := 0.0
	req := inferenceRequest{
		Provider: out.Provider, Model: out.Model, Effort: policy.effort(), Temperature: &zero,
		System: "You check that structured answers work. Answer only by calling publish_probe.",
		Prompt: `Call publish_probe with ok set to true and echo set to "live summary probe".`,
		Tool:   "publish_probe", ToolInfo: "Report that the call worked.",
		Schema: map[string]any{"type": "object", "additionalProperties": false, "required": []string{"ok", "echo"},
			"properties": map[string]any{"ok": map[string]any{"type": "boolean"}, "echo": map[string]any{"type": "string"}}},
		MaxTokens: 200,
	}
	if out.Provider == "codex" {
		req.MaxTokens = 2000
	}
	res, err := newInferenceClient(liveSummaryCallTimeout).call(ctx, req)
	out.Latency, out.Usage, out.Measured = res.Latency, res.Usage, res.Measured
	if err != nil {
		return out, err
	}
	out.Output = string(res.Output)
	return out, nil
}
