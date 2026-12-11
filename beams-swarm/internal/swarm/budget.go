package swarm

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var errBudgetStopped = errors.New("budget stopped")

// errBudgetBusy means in-flight requests hold the rest of the allowance.
var errBudgetBusy = errors.New("budget held by in-flight requests")

func isBudgetLimitError(err error) bool {
	// Retain compatibility with saved runs from the former early-stop policy.
	return errors.Is(err, errBudgetStopped) && (strings.Contains(err.Error(), "budget_exhausted") || strings.Contains(err.Error(), "budget_almost_reached"))
}

// Budgets track best-effort inference cost at explicitly configured rates. They
// are cooperative guardrails, not a billing authority or an OS security boundary.
type BudgetPolicy struct {
	AgentBudgetUSD  float64                 `yaml:"agent_budget_usd,omitempty" json:"agent_budget_usd,omitempty"`
	MaxOutputTokens int64                   `yaml:"max_output_tokens,omitempty" json:"max_output_tokens,omitempty"` // Legacy field; output limits are left to the model harness.
	MaxInputTokens  int64                   `yaml:"max_input_tokens,omitempty" json:"max_input_tokens,omitempty"`   // Legacy field; best-effort admission does not count inputs.
	PricingFile     string                  `yaml:"pricing_file,omitempty" json:"pricing_file,omitempty"`
	Models          map[string]ModelPricing `yaml:"models,omitempty" json:"models"`
}

type ModelPricing struct {
	InputUSD      float64 `yaml:"input_usd_per_million" json:"input_usd_per_million"`
	OutputUSD     float64 `yaml:"output_usd_per_million" json:"output_usd_per_million"`
	CacheReadUSD  float64 `yaml:"cache_read_usd_per_million,omitempty" json:"cache_read_usd_per_million,omitempty"`
	CacheWriteUSD float64 `yaml:"cache_write_usd_per_million,omitempty" json:"cache_write_usd_per_million,omitempty"`
}

type SummaryPolicy struct {
	Enabled bool   `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Master  string `yaml:"master,omitempty" json:"master,omitempty"`
}

type guestBudget struct {
	RunID    string       `json:"run_id"`
	LimitUSD float64      `json:"limit_usd"`
	Policy   BudgetPolicy `json:"policy"`
}

type BudgetSnapshot struct {
	Updated                 string  `json:"updated,omitempty"`
	RunID                   string  `json:"run_id"`
	LimitUSD                float64 `json:"limit_usd"`
	Uncapped                bool    `json:"uncapped,omitempty"` // Only on final summaries recorded before summaries were capped.
	SummaryEstimatedUSD     float64 `json:"summary_estimated_usd,omitempty"`
	LiveSummaryEstimatedUSD float64 `json:"live_summary_estimated_usd,omitempty"`
	EstimatedUSD            float64 `json:"estimated_usd"`
	ReservedUSD             float64 `json:"reserved_usd"`
	UncertainUSD            float64 `json:"uncertain_usd"`
	RemainingUSD            float64 `json:"remaining_usd"`
	Requests                int     `json:"requests"`
	Denied                  int     `json:"denied"`
	StopReason              string  `json:"stop_reason,omitempty"`
	DeniedEndpoint          string  `json:"denied_endpoint,omitempty"`
	UpstreamStatus          int     `json:"upstream_status,omitempty"`
	PendingRequests         int     `json:"pending_requests,omitempty"`
	UnmeasuredRequests      int     `json:"unmeasured_requests,omitempty"`
	UntrackedInvocations    int     `json:"untracked_invocations,omitempty"`
	ObservedBeams           int     `json:"observed_beams,omitempty"`
	TotalBeams              int     `json:"total_beams,omitempty"`
}

func validMoney(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && v <= 1e6 }
func microUSD(v float64) int64  { return int64(math.Round(v * 1e6)) }

func (ch Experiment) validateBudget() error {
	p := ch.Research.Budget
	if p == nil {
		return nil
	}
	if !validMoney(p.AgentBudgetUSD) || microUSD(p.AgentBudgetUSD) < 1 {
		return fmt.Errorf("research.budget requires positive agent_budget_usd")
	}
	if len(p.Models) == 0 {
		return fmt.Errorf("research.budget.models requires explicit model pricing")
	}
	for key, r := range p.Models {
		parts := strings.SplitN(key, "/", 2)
		if len(parts) != 2 || (parts[0] != "codex" && parts[0] != "claude") || parts[1] == "" {
			return fmt.Errorf("research.budget.models key %q must be provider/model", key)
		}
		if !validMoney(r.InputUSD) || r.InputUSD <= 0 || !validMoney(r.OutputUSD) || r.OutputUSD <= 0 || !validMoney(r.CacheReadUSD) || !validMoney(r.CacheWriteUSD) {
			return fmt.Errorf("research.budget.models[%q] requires positive input/output and nonnegative cache rates", key)
		}
	}
	return nil
}

func (c *Supervisor) assignedBudget() *guestBudget {
	if c.Experiment == nil || c.Experiment.Research.Budget == nil {
		return nil
	}
	p := *c.Experiment.Research.Budget
	return &guestBudget{RunID: c.Run.ID, LimitUSD: float64(microUSD(p.AgentBudgetUSD)) / 1e6, Policy: p}
}

func validateBudgetRunners(p *guestBudget, runners []ProviderSpec) error {
	if p == nil {
		return nil
	}
	for _, r := range runners {
		if len(r.Argv) > 0 {
			return fmt.Errorf("budgeted runs do not support custom runner argv")
		}
		if _, ok := budgetModelPricing(p.Policy, r.Provider, r.Model); !ok {
			return fmt.Errorf("budgeted runner %s needs an explicit model and matching research.budget.models pricing", r.label())
		}
	}
	return nil
}

func budgetModelPricing(policy BudgetPolicy, provider, model string) (ModelPricing, bool) {
	price, ok := policy.Models[provider+"/"+model]
	if !ok && provider == "claude" && strings.HasSuffix(model, "[1m]") {
		// Claude Code strips this context selector before sending the API model ID.
		price, ok = policy.Models[provider+"/"+strings.TrimSuffix(model, "[1m]")]
	}
	return price, ok
}

// A single gateway owns a ledger while work.lock is held. All child processes
// share that gateway; its mutex serializes admission and atomic file writes make
// polling safe. Each in-flight request holds its worst-case output cost, so
// parallel requests cannot jointly pass the allowance; a lone request still can.
// Missing usage is recorded explicitly and stops new work.
type budgetLedger struct {
	mu    sync.Mutex
	path  string
	state budgetState
}

type budgetState struct {
	Updated              string           `json:"updated,omitempty"`
	RunID                string           `json:"run_id"`
	ConfigHash           string           `json:"config_hash"`
	Limit                int64            `json:"limit_microusd"`
	Spent                int64            `json:"estimated_microusd"`
	Uncertain            int64            `json:"uncertain_microusd"`
	Pending              map[string]int64 `json:"pending"`
	Requests             int              `json:"requests"`
	Denied               int              `json:"denied"`
	StopReason           string           `json:"stop_reason,omitempty"`
	DeniedEndpoint       string           `json:"denied_endpoint,omitempty"`
	UpstreamStatus       int              `json:"upstream_status,omitempty"`
	UnmeasuredRequests   int              `json:"unmeasured_requests,omitempty"`
	UntrackedInvocations int              `json:"untracked_invocations,omitempty"`
}

func openBudgetLedger(path string, cfg guestBudget) (*budgetLedger, error) {
	data, _ := json.Marshal(cfg)
	hash := fmt.Sprintf("%x", sha256.Sum256(data))
	l := &budgetLedger{path: path, state: budgetState{RunID: cfg.RunID, ConfigHash: hash, Limit: microUSD(cfg.LimitUSD), Pending: map[string]int64{}}}
	data, err := os.ReadFile(path)
	if err == nil {
		if err := json.Unmarshal(data, &l.state); err != nil {
			return nil, fmt.Errorf("invalid budget ledger: %w", err)
		}
		if l.state.RunID != cfg.RunID || l.state.ConfigHash != hash {
			return nil, fmt.Errorf("budget ledger run/configuration mismatch")
		}
		for _, amount := range l.state.Pending {
			l.state.Uncertain += amount
			l.state.UnmeasuredRequests++
		}
		if len(l.state.Pending) > 0 && l.state.StopReason == "" {
			l.state.StopReason = "budget_usage_unavailable"
		}
		l.state.Pending = map[string]int64{}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	if err := l.save(); err != nil {
		return nil, err
	}
	return l, nil
}

func (s budgetState) snapshot() BudgetSnapshot {
	reserved := int64(0)
	for _, n := range s.Pending {
		reserved += n
	}
	return BudgetSnapshot{Updated: s.Updated, RunID: s.RunID, LimitUSD: float64(s.Limit) / 1e6, EstimatedUSD: float64(s.Spent) / 1e6,
		ReservedUSD: float64(reserved) / 1e6, UncertainUSD: float64(s.Uncertain) / 1e6,
		RemainingUSD: float64(max(0, s.Limit-s.Spent-s.Uncertain-reserved)) / 1e6,
		Requests:     s.Requests, Denied: s.Denied, StopReason: s.StopReason, DeniedEndpoint: s.DeniedEndpoint, UpstreamStatus: s.UpstreamStatus,
		PendingRequests: len(s.Pending), UnmeasuredRequests: s.UnmeasuredRequests, UntrackedInvocations: s.UntrackedInvocations}
}

// A provider invocation with no gateway traffic is an accounting gap, even if
// the harness reports a cost. Never silently classify that invocation as free.
func (l *budgetLedger) noteInvocation(attempts int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if attempts <= 0 || l.state.Requests != 0 || l.state.Denied != 0 {
		return
	}
	l.state.UntrackedInvocations = max(l.state.UntrackedInvocations, attempts)
	if l.state.StopReason == "" {
		l.state.StopReason = "budget_gateway_untracked"
	}
	if err := l.save(); err != nil {
		l.state.StopReason = "budget_persistence_failed"
	}
}

func (l *budgetLedger) save() error {
	l.state.Updated = time.Now().UTC().Format(time.RFC3339Nano)
	data, err := json.Marshal(l.state)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(l.path), 0o700); err != nil {
		return err
	}
	return atomicObserverWrite(l.path, data)
}

func (l *budgetLedger) admit(reserve int64) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.state.StopReason == "" && l.state.Spent+l.state.Uncertain >= l.state.Limit {
		l.state.StopReason = "budget_exhausted"
	}
	if l.state.StopReason != "" {
		l.state.Denied++
		if err := l.save(); err != nil {
			return "", err
		}
		return "", fmt.Errorf("%w: %s", errBudgetStopped, l.state.StopReason)
	}
	if !l.state.Uncapped && l.state.snapshot().RemainingUSD == 0 {
		return "", errBudgetBusy
	}
	id := newID()
	l.state.Pending[id] = reserve
	l.state.Requests++
	if err := l.save(); err != nil {
		l.state.StopReason = "budget_persistence_failed"
		return "", err
	}
	return id, nil
}

func (l *budgetLedger) settle(id string, actual *int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	reserved, ok := l.state.Pending[id]
	if !ok {
		return
	}
	delete(l.state.Pending, id)
	if actual == nil {
		l.state.Uncertain += reserved
		l.state.UnmeasuredRequests++
		l.state.StopReason = "budget_usage_unavailable"
	} else {
		l.state.Spent += *actual
		if l.state.StopReason == "" && l.state.Spent+l.state.Uncertain >= l.state.Limit {
			l.state.StopReason = "budget_exhausted"
		}
	}
	if err := l.save(); err != nil {
		l.state.StopReason = "budget_persistence_failed"
	}
}

// release ends a request whose usage is unknown without stopping later
// requests. Optional observer calls use it so one failed call does not end the
// feature; the gap stays visible as an unmeasured request.
func (l *budgetLedger) release(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.state.Pending[id]; !ok {
		return
	}
	delete(l.state.Pending, id)
	l.state.UnmeasuredRequests++
	if err := l.save(); err != nil {
		l.state.StopReason = "budget_persistence_failed"
	}
}

// Once the gateway closes, outstanding requests cannot be measured reliably.
// Mark them unmeasured rather than manufacturing a zero-cost usage report.
func (l *budgetLedger) abandonPending() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.state.Pending) == 0 {
		return
	}
	for _, amount := range l.state.Pending {
		l.state.Uncertain += amount
		l.state.UnmeasuredRequests++
	}
	if l.state.StopReason == "" {
		l.state.StopReason = "budget_usage_unavailable"
	}
	l.state.Pending = map[string]int64{}
	if err := l.save(); err != nil {
		l.state.StopReason = "budget_persistence_failed"
	}
}

func (l *budgetLedger) stop(reason string) {
	l.stopEndpoint(reason, "")
}

// Keep safe transport diagnostics without retaining provider response bodies,
// which may contain credentials or private prompt content.
func (l *budgetLedger) noteUpstreamStatus(status int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.state.UpstreamStatus = status
	if err := l.save(); err != nil {
		l.state.StopReason = "budget_persistence_failed"
	}
}

func (l *budgetLedger) stopEndpoint(reason, endpoint string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.state.StopReason == "" {
		l.state.StopReason = reason
		l.state.DeniedEndpoint = clip(Scrub(endpoint), 160)
		l.state.Denied++
		_ = l.save()
	}
}

func readBudgetSnapshot(path, runID string) (*BudgetSnapshot, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var state budgetState
	if err := json.Unmarshal(data, &state); err != nil {
		return nil, err
	}
	if state.RunID != runID {
		return nil, fmt.Errorf("budget run identity mismatch")
	}
	s := state.snapshot()
	return &s, nil
}

func invocationBudgetError() error {
	path := os.Getenv("BEAM_SWARM_BUDGET_LEDGER")
	if path == "" {
		return nil
	}
	s, err := readBudgetSnapshot(path, os.Getenv("BEAM_SWARM_BUDGET_RUN_ID"))
	if err != nil {
		return fmt.Errorf("%w: budget_unavailable: %v", errBudgetStopped, err)
	}
	if s.StopReason != "" {
		return fmt.Errorf("%w: %s", errBudgetStopped, s.StopReason)
	}
	return nil
}

func latestBudget(a, b *BudgetSnapshot) *BudgetSnapshot {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	if a.Updated == "" {
		return b
	}
	if b.Updated == "" {
		return a
	}
	at, _ := time.Parse(time.RFC3339Nano, a.Updated)
	bt, _ := time.Parse(time.RFC3339Nano, b.Updated)
	if bt.After(at) {
		return b
	}
	return a
}
