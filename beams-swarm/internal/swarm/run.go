package swarm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/ui"
)

const (
	runControlGo   = "go"
	runControlHold = "hold"
	runControlStop = "stop"

	brokerInterval     = 2 * time.Second
	workRoundPause     = 2 * time.Second
	workDeadline       = 20 * time.Minute
	defaultTurnTimeout = 20 * time.Minute
	inboxFactCap       = 40
	inboxByteCap       = 8 * 1024
	brokerIOTimeout    = 8 * time.Second
	brokerRetryAfter   = 45 * time.Second
)

var (
	brokerMu      sync.Mutex
	controlPushMu sync.Mutex
	artifactMu    sync.Mutex
	// stopWorkerWait is how long the supervisor waits for leftover guest
	// execs after a run is already decided. Dead tsh sessions are released
	// to the pool instead of holding leases until agentExecBudget.
	stopWorkerWait = 8 * time.Second
	// sessionGoneGiveUp is consecutive dropped work execs before that
	// researcher is released. One drop is usually broker I/O colliding
	// with work; a Beam that stays gone should not hold the flock forever.
	sessionGoneGiveUp = 5
)

type beamBackoff struct {
	mu    sync.Mutex
	until map[string]time.Time
}

func (b *beamBackoff) cooling(alias string) bool {
	alias = strings.TrimSpace(alias)
	if b == nil || alias == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	until, ok := b.until[alias]
	return ok && time.Now().Before(until)
}

func (b *beamBackoff) mark(alias string) {
	alias = strings.TrimSpace(alias)
	if b == nil || alias == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.until == nil {
		b.until = map[string]time.Time{}
	}
	b.until[alias] = time.Now().Add(brokerRetryAfter)
}

func (b *beamBackoff) clear(alias string) {
	alias = strings.TrimSpace(alias)
	if b == nil || alias == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.until, alias)
}

// RunControl is durable supervisor-side state. Guests read a copy
// at /home/beams/swarm/run/control.json and stop at the next round boundary
// when the state is hold or stop.
type RunControl struct {
	RunID    string `json:"run_id,omitempty"`
	State    string `json:"state"`
	Updated  string `json:"updated"`
	Reason   string `json:"reason,omitempty"`
	Deadline string `json:"deadline,omitempty"`
	Solved   bool   `json:"solved,omitempty"`
}

type JournalEvent struct {
	UTC   string `json:"utc"`
	Kind  string `json:"kind"`
	Beam  string `json:"beam,omitempty"`
	Text  string `json:"text"`
	RunID string `json:"run_id,omitempty"`
}

// RunRecord is one orchestrate trial. FirstPassAt is written once.
type RunRecord struct {
	Budget            *BudgetSnapshot        `json:"budget,omitempty"`
	Summary           *SummaryRecord         `json:"summary,omitempty"`
	Reviewed          *ReviewAcknowledgement `json:"reviewed,omitempty"`
	RunID             string                 `json:"run_id"`
	Started           string                 `json:"started"`
	Agents            int                    `json:"agents"`
	Perspectives      map[string]string      `json:"perspectives,omitempty"`
	Researchers       []ResearcherRecord     `json:"researchers,omitempty"`
	Confirmations     int                    `json:"confirmations,omitempty"`
	Confirmers        []string               `json:"confirmers,omitempty"`
	MessageCount      int                    `json:"message_count,omitempty"`
	ExperimentID      string                 `json:"experiment_id,omitempty"`
	ExperimentVersion string                 `json:"experiment_version,omitempty"`
	SchemaVersion     int                    `json:"schema_version,omitempty"`
	Seed              int64                  `json:"seed,omitempty"`
	SuiteID           string                 `json:"suite_id,omitempty"`
	VariantID         string                 `json:"variant_id,omitempty"`
	TrialID           string                 `json:"trial_id,omitempty"`
	Attempt           int                    `json:"attempt,omitempty"`
	InvalidReason     string                 `json:"invalid_reason,omitempty"`
	Fingerprint       map[string]string      `json:"fingerprint,omitempty"`
	Scores            map[string]float64     `json:"scores,omitempty"`
	VerifierScope     string                 `json:"verifier_scope,omitempty"`
	VerifierMode      string                 `json:"verifier_mode,omitempty"`
	RunToken          string                 `json:"run_token,omitempty"`
	Scope             Scope                  `json:"scope,omitempty"`
	Experiment        json.RawMessage        `json:"experiment,omitempty"`
	ExperimentSHA256  string                 `json:"experiment_sha256,omitempty"`
	FirstPassAt       string                 `json:"first_pass_at,omitempty"`
	FirstPassAgent    string                 `json:"first_pass_agent,omitempty"`
	Verdict           string                 `json:"verdict,omitempty"`
	TerminationReason string                 `json:"termination_reason,omitempty"`
	TerminatedAt      string                 `json:"terminated_at,omitempty"`
	Valid             bool                   `json:"valid"`
	Quarantined       bool                   `json:"quarantined,omitempty"`
	Usage             Usage                  `json:"usage,omitempty"`
	FailoverCount     int                    `json:"failover_count,omitempty"`
	Members           []Member               `json:"members,omitempty"`
	LabBeam           LabBeam                `json:"lab_beam,omitempty"`
	Cleanup           *CleanupState          `json:"cleanup,omitempty"`
}

// ResearcherRecord is neutral execution metadata for one researcher.
// It does not label the route the researcher chose.
type ResearcherRecord struct {
	Budget        *BudgetSnapshot `json:"budget,omitempty"`
	Alias         string          `json:"alias"`
	Runner        string          `json:"runner,omitempty"`
	Provider      string          `json:"provider,omitempty"`
	Model         string          `json:"model,omitempty"`
	Effort        string          `json:"effort,omitempty"`
	Usage         Usage           `json:"usage,omitempty"`
	Failovers     []Failover      `json:"failovers,omitempty"`
	Subagents     int             `json:"subagents,omitempty"`
	SubagentUsage Usage           `json:"subagent_usage,omitempty"`
	Started       string          `json:"started,omitempty"`
	Finished      string          `json:"finished,omitempty"`
	Rounds        int             `json:"rounds,omitempty"`
	ExitStatus    string          `json:"exit_status,omitempty"`
	PeerPosts     int             `json:"peer_posts,omitempty"`
	Perspective   string          `json:"perspective,omitempty"`
}

func controlHalted(c RunControl, now time.Time) (bool, string) {
	s := strings.ToLower(strings.TrimSpace(c.State))
	if s == "" {
		s = runControlGo
	}
	switch s {
	case runControlHold, runControlStop:
		return true, s
	case runControlGo:
	default:
		return true, "control_invalid"
	}
	if dl := strings.TrimSpace(c.Deadline); dl != "" {
		t, err := time.Parse(time.RFC3339, dl)
		if err == nil && !t.After(now) {
			return true, "deadline"
		}
	}
	return false, s
}

func resolveControlRun(id string) (*RunContext, error) {
	id = strings.TrimSpace(id)
	if id != "" {
		return OpenRun(id)
	}
	st, err := OpenStore()
	if err != nil {
		return nil, err
	}
	rows, err := st.List()
	if err != nil {
		return nil, err
	}
	var active []RunSummary
	for _, row := range rows {
		if row.State == "running" || row.State == "hold" {
			active = append(active, row)
		}
	}
	if len(active) == 0 {
		return nil, fmt.Errorf("no active run")
	}
	if len(active) > 1 {
		var b strings.Builder
		b.WriteString("Multiple runs are active:\n\n")
		for _, row := range active {
			fmt.Fprintf(&b, "  %s  %s\n", row.ID, row.Experiment)
		}
		b.WriteString("\nSpecify a run id.")
		return nil, fmt.Errorf("%s", b.String())
	}
	return OpenRun(active[0].ID)
}

func (c *Supervisor) SetRunControl(ctx context.Context, runID, state, reason string) error {
	state = strings.ToLower(strings.TrimSpace(state))
	rc, err := resolveControlRun(runID)
	if err != nil {
		return err
	}
	if rec, err := rc.LoadRecord(); err == nil && strings.TrimSpace(rec.TerminatedAt) != "" {
		if !rec.Quarantined || state != runControlStop {
			return fmt.Errorf("run %s has finished", rc.ID)
		}
	}
	if supervisorLost(rc.Dir) {
		if state != runControlStop {
			return fmt.Errorf("run %s lost its supervisor; swarm cleans it up automatically", rc.ID)
		}
		if _, err := rc.SaveControl(state, reason); err != nil {
			return err
		}
		_ = rc.AppendJournal(state, "", reason)
		if err := c.preflight(ctx); err != nil {
			return err
		}
		live, err := c.listOwned(ctx)
		if err != nil {
			return err
		}
		if err := c.reclaimRun(ctx, rc, live); err != nil {
			return err
		}
		ui.Active.Field("Run", rc.ID)
		ui.Active.Field("Control", "cleaned up")
		return nil
	}
	if _, err := rc.SaveControl(state, reason); err != nil {
		return err
	}
	_ = rc.AppendJournal(state, "", reason)
	if c != nil {
		c.Run = rc
	}
	if err := c.pushRunControl(ctx); err != nil {
		return err
	}
	ui.Active.Field("Run", rc.ID)
	ui.Active.Field("Control", state)
	return nil
}

func transientBeamIO(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "timeout running") || strings.Contains(msg, "i/o timeout") || strings.Contains(msg, "connection reset")
}

// sessionGone is a dropped remote exec. Cancellation and I/O timeouts are
// not gone: those still need an explicit stop confirmation.
func sessionGone(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, needle := range []string{
		"not ready to accept ssh",
		"exited without exit status",
		"exited without exit signal",
		"connection refused",
		"no route to host",
		"broken pipe",
	} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}

// researcherShouldRelease is true when a failed guest exec should not be
// retried because control already halted the flock. A dropped SSH session is
// retried: broker scp/exec on the same Beam routinely kills the work tsh
// without stopping the experiment.
func researcherShouldRelease(c *Supervisor, err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errBudgetStopped) {
		return true
	}
	for _, marker := range []string{"budget ledger", "budgeted runner", "budget local-worker", "invalid budget", "budget run identity"} {
		if strings.Contains(err.Error(), marker) {
			return true
		}
	}
	if c == nil || c.Run == nil {
		return false
	}
	ctrl, loadErr := c.Run.LoadControl()
	if loadErr != nil {
		return false
	}
	halt, why := controlHalted(ctrl, time.Now())
	return halt && why != runControlHold
}

func (c *Supervisor) pushRunControl(ctx context.Context) error {
	return c.pushRunControlMode(ctx, false)
}

// Stop acknowledgements must not skip a Beam merely because telemetry failed.
func (c *Supervisor) pushRequiredRunControl(ctx context.Context) error {
	return c.pushRunControlMode(ctx, true)
}

func (c *Supervisor) pushRunControlMode(ctx context.Context, required bool) error {
	if c == nil || c.Run == nil || c.Client == nil {
		return nil
	}
	path := c.Run.controlPath()
	if _, err := os.Stat(path); err != nil {
		if _, err := c.Run.SaveControl(runControlGo, "default"); err != nil {
			return err
		}
	}
	controlPushMu.Lock()
	defer controlPushMu.Unlock()
	each := c.eachReachableAgent
	if required {
		each = c.eachAgent
	}
	return each(ctx, func(ctx context.Context, m Member) error {
		if !required && c.agentTransportLive(m.Alias) {
			return nil
		}
		var last error
		for attempt := 1; attempt <= 3; attempt++ {
			last = c.pushAgentControl(ctx, m, path)
			if last == nil || ctx.Err() != nil || !transientBeamIO(last) {
				break
			}
			_ = c.Run.AppendJournal("control-push", m.Alias, fmt.Sprintf("retry %d: %s", attempt, last.Error()))
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(time.Duration(attempt) * time.Second):
			}
		}
		if last != nil {
			c.brokerSkip.mark(m.Alias)
			if sessionGone(last) {
				return nil
			}
		} else {
			c.brokerSkip.clear(m.Alias)
		}
		return last
	})
}

func (c *Supervisor) pushAgentControl(ctx context.Context, m Member, path string) error {
	if res, err := c.Client.Run(ctx, []string{"beams", "exec", m.Alias, "--", "mkdir", "-p", "/home/beams/swarm/run"}, 60*time.Second); err != nil || res.Code != 0 {
		err = tshCmdErr("control directory "+m.Alias, res, err)
		_ = c.Run.AppendJournal("control-push", m.Alias, err.Error())
		return err
	}
	tmp := fmt.Sprintf("/home/beams/swarm/run/control.json.next-%s-%d", sanitizeHandle(c.Run.ID), time.Now().UnixNano())
	if res, err := c.Client.Run(ctx, []string{"beams", "scp", path, m.Alias + ":" + tmp}, 60*time.Second); err != nil || res.Code != 0 {
		detail := ""
		if err != nil {
			detail = err.Error()
		}
		if res.Stderr != "" {
			detail = strings.TrimSpace(res.Stderr)
		}
		_ = c.Run.AppendJournal("control-push", m.Alias, detail)
		if err != nil {
			return err
		}
		return fmt.Errorf("scp control.json %s: exit %d", m.Alias, res.Code)
	}
	return c.beamExec(ctx, m.Alias, "mv", "-f", tmp, "/home/beams/swarm/run/control.json")
}

func guestLoadControl() RunControl {
	return loadControlFile(filepath.Join(guestRunDir, "control.json"))
}
