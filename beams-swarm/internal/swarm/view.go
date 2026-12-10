package swarm

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"text/tabwriter"
	"time"
)

const viewEventCap = 2000

var errArtifactTooLarge = errors.New("artifact exceeds the 1 MiB preview limit")

var (
	reRunTokenField = regexp.MustCompile(`(?i)"run_token"\s*:\s*"[^"]*"`)
	reResearchField = regexp.MustCompile(`(?i)"researcher(?:_id)?"\s*:\s*"[^"]*"`)
	reCanaryPath    = regexp.MustCompile(`/v1/run/[^\s"'<>]+`)
	reRunToken      = regexp.MustCompile(`rt-[0-9a-fA-F]{8,}`)
	reResearcherID  = regexp.MustCompile(`\br-[0-9a-fA-F]{16}\b`)
	reRoundNo       = regexp.MustCompile(`(?i)\brounds?\s+(\d+)`)
)

// RunStore reads .swarm. It does not start runs, post messages, or steer agents.
// Callers: cmd/swarm runs, show, tail, and ServeDashboard.
type RunStore struct {
	root string
}

// OpenStore opens the swarm data directory as a read model.
func OpenStore() (*RunStore, error) {
	root, err := SwarmDir()
	if err != nil {
		return nil, err
	}
	return &RunStore{root: root}, nil
}

// RunSummary is one row of run history.
type RunSummary struct {
	ID          string `json:"id"`
	Experiment  string `json:"experiment"`
	Agents      int    `json:"agents"`
	Verdict     string `json:"verdict,omitempty"`
	State       string `json:"state"`
	Duration    string `json:"duration"`
	FirstPass   string `json:"first_pass,omitempty"`
	Termination string `json:"termination,omitempty"`
	Started     string `json:"started,omitempty"`
	// The fields below are for the dashboard; the CLI table uses the ones above.
	ExperimentID string          `json:"experiment_id,omitempty"`
	Ended        string          `json:"ended,omitempty"`
	Outcome      OutcomeView     `json:"outcome"`
	Stage        *StageView      `json:"stage,omitempty"`
	Budget       *BudgetSnapshot `json:"budget,omitempty"`
}

// VerifierView is what an observer can say about success.
type VerifierView struct {
	Configured         bool   `json:"configured"`
	ReviewRequired     bool   `json:"review_required"`
	RequireIndependent bool   `json:"require_independent,omitempty"`
	Scope              string `json:"scope,omitempty"`
	Mode               string `json:"mode,omitempty"`
	Reached            bool   `json:"reached"`
	Confirmations      int    `json:"confirmations"`
	Needed             int    `json:"needed"`
	FirstAgent         string `json:"first_agent,omitempty"`
	FirstAt            string `json:"first_at,omitempty"`
}

// SubagentView is one local worker spawned by a root researcher.
type SubagentView struct {
	ResultHash   string        `json:"result_sha256,omitempty"`
	ParentWorker string        `json:"parent_worker,omitempty"`
	Model        string        `json:"model,omitempty"`
	Effort       string        `json:"effort,omitempty"`
	Started      string        `json:"started,omitempty"`
	Finished     string        `json:"finished,omitempty"`
	Error        string        `json:"error,omitempty"`
	Usage        Usage         `json:"usage"`
	Execution    ExecutionView `json:"execution"`
	ID           string        `json:"id"`
	State        string        `json:"state"`
	Provider     string        `json:"provider,omitempty"`
	Task         string        `json:"task,omitempty"`
	Result       string        `json:"result,omitempty"`
}

// AgentView is derived from the journal, the board, and score files.
type AgentView struct {
	Budget          *BudgetSnapshot `json:"budget,omitempty"`
	Report          string          `json:"report,omitempty"`
	ReportHash      string          `json:"report_sha256,omitempty"`
	ReportTruncated bool            `json:"report_truncated,omitempty"`
	Execution       ExecutionView   `json:"execution"`
	Connection      ConnectionView  `json:"connection"`
	Usage           Usage           `json:"usage"`
	RootUsage       Usage           `json:"root_usage"`
	WorkerUsage     Usage           `json:"worker_usage"`
	TokenStatus     string          `json:"token_status"`
	CostStatus      string          `json:"cost_status"`
	ResultSequence  string          `json:"result_sequence,omitempty"`
	Alias           string          `json:"alias"`
	State           string          `json:"state"`
	Round           int             `json:"round,omitempty"`
	StartedAt       string          `json:"started_at,omitempty"`
	FinishedAt      string          `json:"finished_at,omitempty"`
	LastSeen        string          `json:"last_seen,omitempty"`
	LastKind        string          `json:"last_kind,omitempty"`
	LastText        string          `json:"last_text,omitempty"`
	PeerPosts       int             `json:"peer_posts"`
	Score           string          `json:"score,omitempty"`
	ExitStatus      string          `json:"exit_status,omitempty"`
	Provider        string          `json:"provider,omitempty"`
	Model           string          `json:"model,omitempty"`
	Effort          string          `json:"effort,omitempty"`
	Recent          []string        `json:"recent,omitempty"`
	Activity        []ActivityEvent `json:"activity,omitempty"`
	Subagents       []SubagentView  `json:"subagents,omitempty"`
	SubagentCount   int             `json:"subagent_count,omitempty"`
}

// ActivityEvent is one timestamped researcher action (tool, board post, or journal).
type ActivityEvent struct {
	UTC  string `json:"utc,omitempty"`
	Kind string `json:"kind"`
	Text string `json:"text,omitempty"`
}

// OverviewView is the verifier's live reading of the experiment.
type OverviewView struct {
	Headline      string      `json:"headline"`
	Working       int         `json:"working"`
	Verified      int         `json:"verified"`
	Idle          int         `json:"idle"`
	Errored       int         `json:"errored,omitempty"`
	Discoveries   int         `json:"discoveries"`
	Hypotheses    int         `json:"hypotheses"`
	Candidates    int         `json:"candidates"`
	Claims        int         `json:"claims"`
	Questions     int         `json:"questions"`
	Replies       int         `json:"replies"`
	Challenges    int         `json:"challenges"`
	Handoffs      int         `json:"handoffs"`
	Agreements    int         `json:"agreements"`
	Broadcasts    int         `json:"broadcasts"`
	Confirmations int         `json:"confirmations"`
	Needed        int         `json:"needed"`
	Reached       bool        `json:"reached"`
	FirstAgent    string      `json:"first_agent,omitempty"`
	Findings      []BoardLine `json:"findings,omitempty"`
}

// BoardLine is one peer-visible post.
type BoardLine struct {
	ID    string `json:"id"`
	UTC   string `json:"utc"`
	From  string `json:"from"`
	Alias string `json:"alias"`
	To    string `json:"to,omitempty"`
	Kind  string `json:"kind"`
	Text  string `json:"text"`
}

// Artifact is a file the run left in work-out.
type Artifact struct {
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
}

// RunView is the observer's picture of one experiment.
type RunView struct {
	Budget       *BudgetSnapshot    `json:"budget,omitempty"`
	Summary      *SummaryRecord     `json:"summary,omitempty"`
	LiveSummary  *LiveSummaryRecord `json:"live_summary,omitempty"`
	Observed     string             `json:"observed"`
	Usage        Usage              `json:"usage"`
	TokenStatus  string             `json:"token_status"`
	CostStatus   string             `json:"cost_status"`
	Fingerprint  map[string]string  `json:"fingerprint,omitempty"`
	Window       EventWindow        `json:"event_window"`
	Deliveries   []DeliveryView     `json:"deliveries,omitempty"`
	ID           string             `json:"id"`
	ExperimentID string             `json:"experiment_id,omitempty"`
	LaunchedBy   string             `json:"launched_by,omitempty"`
	Goal         string             `json:"goal,omitempty"`
	Experiment   *ExperimentView    `json:"experiment,omitempty"`
	State        string             `json:"state"`
	Outcome      OutcomeView        `json:"outcome"`
	Stage        *StageView         `json:"stage,omitempty"`
	Failure      string             `json:"failure,omitempty"`
	Started      string             `json:"started,omitempty"`
	Ended        string             `json:"ended,omitempty"`
	Elapsed      string             `json:"elapsed,omitempty"`
	Deadline     string             `json:"deadline,omitempty"`
	Limit        string             `json:"limit,omitempty"`
	Agents       int                `json:"agents"`
	Verdict      string             `json:"verdict,omitempty"`
	Termination  string             `json:"termination,omitempty"`
	Valid        bool               `json:"valid"`
	Verifier     VerifierView       `json:"verifier"`
	Researchers  []AgentView        `json:"researchers"`
	Overview     OverviewView       `json:"overview"`
	Messages     []BoardLine        `json:"messages"`
	Journal      []JournalEvent     `json:"journal"`
	Artifacts    []Artifact         `json:"artifacts"`
	Blockers     []Annotation       `json:"blockers,omitempty"`
}

// Scrub removes run tokens, researcher ids, and canary URLs from observer text.
func Scrub(s string) string {
	s = reRunTokenField.ReplaceAllString(s, `"run_token":"[redacted]"`)
	s = reResearchField.ReplaceAllString(s, `"researcher_id":"[redacted]"`)
	s = reCanaryPath.ReplaceAllString(s, `/v1/run/[redacted]`)
	s = reRunToken.ReplaceAllString(s, `[redacted]`)
	s = reResearcherID.ReplaceAllString(s, `[redacted]`)
	return s
}

func (s *RunStore) List() ([]RunSummary, error) {
	dir := filepath.Join(s.root, "runs")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []RunSummary
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() || !safeRunID(name) {
			continue
		}
		rec, err := s.readRecord(name)
		if err != nil || strings.TrimSpace(rec.RunID) == "" {
			continue
		}
		row := summaryOf(rec, s.readControl(name))
		var journal []JournalEvent
		if runOpen(rec) || rec.TerminationReason == "incomplete" {
			journal = s.readJournal(name)
		}
		row.Outcome, row.Stage, _ = s.outcomeOf(rec, row.State, journal)
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool {
		ti, tj := parseUTC(out[i].Started), parseUTC(out[j].Started)
		if ti.Equal(tj) {
			return out[i].ID > out[j].ID
		}
		return ti.After(tj)
	})
	return out, nil
}

// Resolve turns latest, current, or a run id into a stored id.
func (s *RunStore) Resolve(ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	switch ref {
	case "", "latest":
		list, err := s.List()
		if err != nil {
			return "", err
		}
		if len(list) == 0 {
			return "", fmt.Errorf("no runs")
		}
		return list[0].ID, nil
	case "current":
		id, err := s.onlyOpenRun()
		if err != nil {
			return "", err
		}
		return id, nil
	default:
		if !safeName(ref) {
			return "", fmt.Errorf("bad run id")
		}
		if _, err := s.readRecord(ref); err != nil {
			return "", err
		}
		return ref, nil
	}
}

// Live returns every experiment that has not finished, newest first.
func (s *RunStore) Live() []RunView {
	rows, err := s.List()
	if err != nil {
		return nil
	}
	var out []RunView
	for _, row := range rows {
		rec, err := s.readRecord(row.ID)
		if err != nil || !runOpen(rec) {
			continue
		}
		ctrl := s.readControl(row.ID)
		v := s.viewRecord(rec)
		v.State = openRunState(rec, ctrl)
		out = append(out, v)
	}
	return out
}

func runOpen(rec RunRecord) bool {
	return strings.TrimSpace(rec.TerminatedAt) == ""
}

func openRunState(rec RunRecord, ctrl RunControl) string {
	if rec.Quarantined {
		return "quarantined"
	}
	if dir, err := runDirFor(rec.RunID); err == nil && supervisorLost(dir) {
		return "orphaned"
	}
	if ctrl.RunID == rec.RunID && strings.EqualFold(ctrl.State, runControlHold) {
		return "hold"
	}
	if ctrl.RunID == rec.RunID && strings.EqualFold(ctrl.State, runControlStop) {
		return "stopped"
	}
	return "running"
}

func (s *RunStore) liveStamp() string {
	rows, err := s.List()
	if err != nil {
		return ""
	}
	var b strings.Builder
	// Pool and catalog changes also refresh the observer when no run is active.
	for _, path := range []string{filepath.Join(s.root, "state.json"), filepath.Join(s.root, "leases.json")} {
		if info, err := os.Stat(path); err == nil {
			fmt.Fprintf(&b, "%s:%d:%d;", path, info.Size(), info.ModTime().UnixNano())
		}
	}
	for _, catalog := range []string{filepath.Join(s.root, experimentsDir), experimentsDir} {
		if entries, err := os.ReadDir(catalog); err == nil {
			for _, entry := range entries {
				path := filepath.Join(catalog, entry.Name())
				if entry.IsDir() {
					path = filepath.Join(path, "experiment.yaml")
				}
				if info, err := os.Stat(path); err == nil {
					fmt.Fprintf(&b, "%s:%d:%d;", path, info.Size(), info.ModTime().UnixNano())
				}
			}
		}
	}
	for _, row := range rows {
		rec, err := s.readRecord(row.ID)
		if err != nil || !runOpen(rec) {
			continue
		}
		ctrl := s.readControl(row.ID)
		fmt.Fprintf(&b, "%s:%s;", row.ID, openRunState(rec, ctrl))
		dir := filepath.Join(s.root, "runs", row.ID)
		paths := []string{"run.json", "control.json", "journal.ndjson", "board.ndjson", "annotations.ndjson", liveSummaryFile}
		entries, _ := os.ReadDir(filepath.Join(dir, "researchers"))
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			for _, name := range []string{"events.ndjson", "score.json", "report.md"} {
				paths = append(paths, filepath.Join("researchers", entry.Name(), name))
			}
		}
		for _, path := range paths {
			if info, err := os.Stat(filepath.Join(dir, path)); err == nil {
				fmt.Fprintf(&b, "%s:%d:%d;", path, info.Size(), info.ModTime().UnixNano())
			}
		}
	}
	return b.String()
}

// Current is the live run, or an idle view when nothing is in progress.
func (s *RunStore) onlyOpenRun() (string, error) {
	rows, err := s.List()
	if err != nil {
		return "", err
	}
	var open []string
	for _, row := range rows {
		if row.State == "running" || row.State == "hold" {
			open = append(open, row.ID)
		}
	}
	if len(open) == 0 {
		return "", fmt.Errorf("no current run")
	}
	if len(open) > 1 {
		return "", fmt.Errorf("multiple runs are active")
	}
	return open[0], nil
}

func (s *RunStore) Current() (RunView, error) {
	id, err := s.onlyOpenRun()
	if err != nil {
		return RunView{State: "idle"}, nil
	}
	v, err := s.View(id)
	if err != nil {
		return RunView{ID: id, State: "running"}, nil
	}
	return v, nil
}

// View loads one run. Tokens and researcher ids are scrubbed.
func (s *RunStore) View(id string) (RunView, error) {
	if !safeName(id) {
		return RunView{}, fmt.Errorf("bad run id")
	}
	rec, err := s.readRecord(id)
	if err != nil {
		return RunView{}, err
	}
	return s.viewRecord(rec), nil
}

// RawRecord returns the run JSON as stored, including the run token.
func (s *RunStore) RawRecord(id string) ([]byte, error) {
	if !safeName(id) {
		return nil, fmt.Errorf("bad run id")
	}
	return os.ReadFile(filepath.Join(s.root, "runs", id, "run.json"))
}

// Artifact reads one work-out file and scrubs it.
func (s *RunStore) Artifact(id, name string) ([]byte, error) {
	if !safeName(id) || !safeRel(name) {
		return nil, fmt.Errorf("bad artifact")
	}
	root, err := filepath.EvalSymlinks(filepath.Join(s.root, "runs", id, "researchers"))
	if err != nil {
		return nil, err
	}
	path, err := filepath.EvalSymlinks(filepath.Join(root, name))
	if err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || !safeRel(rel) {
		return nil, fmt.Errorf("artifact leaves researcher directory")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("artifact is not a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, (1<<20)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > 1<<20 {
		return nil, errArtifactTooLarge
	}
	return []byte(Scrub(string(data))), nil
}

// Follow prints the event stream for a run until ctx ends.
func (s *RunStore) Follow(ctx context.Context, w io.Writer, id string, fromStart bool) error {
	if !safeName(id) {
		return fmt.Errorf("bad run id")
	}
	journal, board := s.readJournal(id), s.readBoard(id)
	jAt, bAt := 0, 0
	if fromStart {
		for _, ev := range journal {
			fmt.Fprint(w, formatJournalLine(ev))
		}
		for _, m := range board {
			fmt.Fprint(w, formatBoardLine(m))
		}
		jAt, bAt = len(journal), len(board)
	} else {
		lines := mergeRecent(journal, board, 40)
		for _, line := range lines {
			fmt.Fprint(w, line)
		}
		jAt, bAt = len(journal), len(board)
	}
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
			journal, board = s.readJournal(id), s.readBoard(id)
			if jAt > len(journal) {
				jAt = 0
			}
			if bAt > len(board) {
				bAt = 0
			}
			for _, ev := range journal[jAt:] {
				fmt.Fprint(w, formatJournalLine(ev))
			}
			for _, m := range board[bAt:] {
				fmt.Fprint(w, formatBoardLine(m))
			}
			jAt, bAt = len(journal), len(board)
		}
	}
}

func (s *RunStore) viewRecord(rec RunRecord) RunView {
	rec = recordBudgetAccounting(rec)
	id := rec.RunID
	ctrl := s.readControl(id)
	snap := experimentSnap{}
	if len(rec.Experiment) > 0 {
		_ = json.Unmarshal(rec.Experiment, &snap)
	}
	live := strings.TrimSpace(rec.TerminatedAt) == "" && ctrl.RunID == id && strings.EqualFold(ctrl.State, runControlGo)
	hold := ctrl.RunID == id && strings.EqualFold(ctrl.State, runControlHold) && strings.TrimSpace(rec.TerminatedAt) == ""
	goal := strings.TrimSpace(snap.Goal)
	confirmations := rec.Confirmations
	needed := snap.Completion.need()
	// Confirmation counts alone do not establish the full verifier predicate
	// (for example, all mode may still be missing the guest scope).
	reached := strings.EqualFold(rec.Verdict, "pass") || (rec.TerminatedAt == "" && ctrl.RunID == id && ctrl.Solved)
	// Lifetime state and counters must not depend on the displayed tail window.
	journal := s.readJournal(id)
	messages := s.readBoard(id)
	agents := deriveAgents(rec, journal, messages, s.readScores(id), live || hold)
	// An open run has no control file until research starts, so it is still
	// running (or orphaned) rather than finished.
	state := "finished"
	if runOpen(rec) {
		state = openRunState(rec, ctrl)
	} else if rec.Quarantined {
		state = "quarantined"
	}
	now := time.Now()
	elapsed := durationBetween(rec.Started, rec.TerminatedAt, now)
	deadline := ""
	if ctrl.RunID == id {
		deadline = strings.TrimSpace(ctrl.Deadline)
	}
	experimentID := strings.TrimSpace(rec.ExperimentID)
	if experimentID == "" {
		experimentID = strings.TrimSpace(snap.ID)
	}
	v := RunView{
		Budget:       rec.Budget,
		Summary:      rec.Summary,
		Observed:     time.Now().UTC().Format(time.RFC3339Nano),
		Fingerprint:  scrubFingerprint(rec.Fingerprint),
		Window:       EventWindow{Total: len(messages), Shown: min(len(messages), viewEventCap)},
		Deliveries:   deliveryViews(journal),
		ID:           id,
		ExperimentID: Scrub(experimentID),
		LaunchedBy:   launchedBy(journal),
		Goal:         Scrub(goal),
		Experiment:   experimentViewOf(snap, rec),
		State:        state,
		Started:      rec.Started,
		Ended:        rec.TerminatedAt,
		Elapsed:      formatDurShort(elapsed),
		Deadline:     deadline,
		Limit:        strings.TrimSpace(snap.Limits.Deadline),
		Agents:       rec.Agents,
		Verdict:      rec.Verdict,
		Termination:  Scrub(rec.TerminationReason),
		Valid:        rec.Valid,
		Verifier: VerifierView{
			Configured:         len(snap.Verifier.Checks) > 0,
			ReviewRequired:     snap.Review.Required,
			RequireIndependent: snap.Verifier.RequireIndependent,
			Scope:              snap.Verifier.Scope,
			Mode:               snap.Verifier.Mode,
			Reached:            reached,
			Confirmations:      confirmations,
			Needed:             needed,
			FirstAgent:         Scrub(rec.FirstPassAgent),
			FirstAt:            rec.FirstPassAt,
		},
		Researchers: agents,
		Messages:    messages,
		Journal:     scrubJournal(journal),
		Artifacts:   s.evidenceArtifacts(id),
	}
	s.attachObserverTelemetry(&v, rec, live || hold)
	v.Usage = aggregateViewUsage(v.Researchers)
	if v.Summary != nil {
		copy := *v.Summary
		copy.Report, copy.Error, copy.Master = Scrub(copy.Report), Scrub(copy.Error), Scrub(copy.Master)
		if copy.Budget != nil && copy.Budget.UntrackedInvocations > 0 && !strings.Contains(copy.Report, "Untracked invocations:") {
			copy.Report = "Budget accounting correction: model invocations bypassed the gateway. The original zero-dollar ledger does not represent total spend; actual spend and remaining allowance are unknown. Harness-reported costs are available separately.\n\n" + copy.Report
		}
		v.Summary = &copy
		v.Usage = v.Usage.add(copy.Usage)
	}
	dir := filepath.Join(s.root, "runs", id)
	if live := readLiveSummary(dir); live != nil {
		// Only the supervisor updates the record; once it is gone, a live status
		// is stale.
		if live.live() && !supervisorHeld(dir) {
			live.Status, live.Detail, live.RetryAt = "stopped", "The run ended before a closing update.", ""
		}
		if live.Status == "stopped" || live.Status == "final" {
			live.Updating = false
		}
		live.Detail = Scrub(live.Detail)
		v.LiveSummary = live
		v.Usage = v.Usage.add(live.Usage)
	}
	v.TokenStatus, v.CostStatus = v.Usage.TokenStatus(), v.Usage.CostStatus()
	if v.Agents == 0 {
		v.Agents = len(agents)
	}
	v.Overview = buildOverview(v.Researchers, v.Messages, v.Verifier)
	// These are operator observations, kept separate from verifier truth.
	if observations, err := readAnnotations(filepath.Join(s.root, "runs", id), id); err == nil {
		v.Blockers = activeBlockers(observations)
	}
	if len(rec.Experiment) > 0 && !v.Verifier.Configured {
		v.Overview.Headline = "No automatic verifier is configured."
		if v.Verifier.ReviewRequired {
			v.Overview.Headline += " Results require human review."
		}
	}
	v.Outcome, v.Stage, v.Failure = s.outcomeOf(rec, state, journal)
	if len(v.Messages) > viewEventCap {
		v.Messages = v.Messages[len(v.Messages)-viewEventCap:]
	}
	if len(v.Journal) > viewEventCap {
		v.Journal = v.Journal[len(v.Journal)-viewEventCap:]
	}
	return v
}

// readLeases reads leases.json without the lease lock. loadLeases rewrites
// the file, which a read model must not do; writers rename into place, so a
// plain read sees a whole book.
func (s *RunStore) readLeases() leaseBook {
	var book leaseBook
	if data, err := os.ReadFile(filepath.Join(s.root, "leases.json")); err == nil {
		_ = json.Unmarshal(data, &book)
	}
	return book
}

// outcomeOf needs the journal only for open runs (stage) and runs that
// failed to start (error text).
func (s *RunStore) outcomeOf(rec RunRecord, state string, journal []JournalEvent) (OutcomeView, *StageView, string) {
	checks, review := judgingOf(rec.Experiment)
	in := outcomeInput{
		rec:      rec,
		state:    state,
		checks:   checks,
		review:   review,
		failure:  runFailure(journal),
		verifier: Scrub(rec.FirstPassAgent),
	}
	var stage *StageView
	if runOpen(rec) {
		st := runStage(journal, rec.Started)
		stage = &st
		in.stage = st.Key
	}
	return runOutcome(in), stage, in.failure
}

func buildOverview(agents []AgentView, messages []BoardLine, ver VerifierView) OverviewView {
	o := OverviewView{
		Confirmations: ver.Confirmations,
		Needed:        ver.Needed,
		Reached:       ver.Reached,
		FirstAgent:    ver.FirstAgent,
	}
	if o.Needed <= 0 {
		o.Needed = 1
	}
	for _, a := range agents {
		switch a.State {
		case "verified":
			o.Verified++
		case "running", "hold":
			o.Working++
		case "error":
			o.Errored++
		default:
			o.Idle++
		}
	}
	for _, m := range messages {
		switch NormalizeKind(m.Kind) {
		case KindDiscovery:
			o.Discoveries++
			o.Findings = append(o.Findings, m)
		case KindHypothesis:
			o.Hypotheses++
			o.Findings = append(o.Findings, m)
		case KindCandidate:
			o.Candidates++
			o.Findings = append(o.Findings, m)
		case KindClaim:
			o.Claims++
			o.Findings = append(o.Findings, m)
		case KindAsk:
			o.Questions++
		case KindReply, KindAnswer:
			o.Replies++
		case KindChallenge:
			o.Challenges++
		case KindHandoff:
			o.Handoffs++
		case KindAgree:
			o.Agreements++
		case KindBroadcast:
			o.Broadcasts++
		}
	}
	if len(o.Findings) > 8 {
		o.Findings = o.Findings[len(o.Findings)-8:]
	}
	o.Headline = overviewHeadline(o)
	return o
}

func overviewHeadline(o OverviewView) string {
	switch {
	case o.Reached:
		who := ""
		if o.FirstAgent != "" {
			who = " First confirmation from " + o.FirstAgent + "."
		}
		return fmt.Sprintf("Goal reached. %d/%d confirmations.%s", o.Confirmations, o.Needed, who)
	case o.Claims > 0:
		return fmt.Sprintf("%s on the board. Verifier has %d/%d confirmations. %d researchers still working.",
			counted(o.Claims, "claim", "claims"), o.Confirmations, o.Needed, o.Working)
	case o.Discoveries > 0 || o.Candidates > 0 || o.Hypotheses > 0:
		parts := make([]string, 0, 3)
		if o.Discoveries > 0 {
			parts = append(parts, counted(o.Discoveries, "discovery", "discoveries"))
		}
		if o.Candidates > 0 {
			parts = append(parts, counted(o.Candidates, "candidate", "candidates"))
		}
		if o.Hypotheses > 0 {
			parts = append(parts, counted(o.Hypotheses, "hypothesis", "hypotheses"))
		}
		return strings.Join(parts, ", ") + fmt.Sprintf(". Verifier waiting for a confirmed claim (%d/%d).", o.Confirmations, o.Needed)
	case o.Verified > 0:
		return fmt.Sprintf("%d researchers already have a guest report. Experiment confirmations %d/%d. %d still working.", o.Verified, o.Confirmations, o.Needed, o.Working)
	case o.Working > 0:
		return fmt.Sprintf("%d researchers working. Verifier is watching for an in-scope, reproducible finding.", o.Working)
	default:
		return "Verifier is watching for an in-scope, reproducible finding."
	}
}

func counted(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

func summaryOf(rec RunRecord, ctrl RunControl) RunSummary {
	rec = recordBudgetAccounting(rec)
	experiment := strings.TrimSpace(rec.ExperimentID)
	if experiment == "" {
		experiment = "-"
	}
	state := "finished"
	verdict := strings.TrimSpace(rec.Verdict)
	if runOpen(rec) {
		state = openRunState(rec, ctrl)
		if verdict == "" {
			verdict = state
		}
	} else if verdict == "" {
		verdict = strings.TrimSpace(rec.TerminationReason)
		if verdict == "" {
			verdict = "done"
		}
	}
	return RunSummary{
		ID:          rec.RunID,
		Experiment:  experiment,
		Agents:      rec.Agents,
		Verdict:     verdict,
		State:       state,
		Duration:    formatDurShort(durationBetween(rec.Started, rec.TerminatedAt, time.Now())),
		FirstPass:   rec.FirstPassAt,
		Termination: rec.TerminationReason,
		Started:     rec.Started,

		ExperimentID: strings.TrimSpace(rec.ExperimentID),
		Ended:        rec.TerminatedAt,
		Budget:       rec.Budget,
	}
}

func deriveAgents(rec RunRecord, journal []JournalEvent, messages []BoardLine, scores map[string]Score, live bool) []AgentView {
	order := []string{}
	by := map[string]*agentAcc{}
	touch := func(alias string) *agentAcc {
		alias = aliasKey(alias)
		if alias == "" {
			return nil
		}
		a, ok := by[alias]
		if !ok {
			a = &agentAcc{alias: alias, state: "idle"}
			by[alias] = a
			order = append(order, alias)
		}
		return a
	}
	for _, m := range rec.Members {
		if m.Alias != "" && !sameLabBeam(m.UUID, m.Alias, rec.LabBeam) {
			touch(m.Alias)
		}
	}
	for _, r := range rec.Researchers {
		a := touch(r.Alias)
		if a == nil {
			continue
		}
		a.started = parseUTC(r.Started)
		a.finished = parseUTC(r.Finished)
		a.round = r.Rounds
		a.recorded = r.PeerPosts
		a.subagents = r.Subagents
		a.exit = r.ExitStatus
		a.provider = r.Provider
		a.model = r.Model
		a.effort = r.Effort
		switch r.ExitStatus {
		case "error":
			a.state = "error"
		case "ok", "cancelled":
			a.state = "finished"
		}
	}
	for _, ev := range journal {
		a := touch(ev.Beam)
		if a == nil {
			continue
		}
		when := parseUTC(ev.UTC)
		if when.After(a.last) {
			a.last = when
		}
		switch ev.Kind {
		case "researcher-start", "researcher_started":
			a.state = "running"
			if a.started.IsZero() {
				a.started = when
			}
		case "round_started", "round_finished":
			if a.state != "verified" && a.state != "error" {
				a.state = "running"
			}
			if n := roundOf(ev.Text); n > a.round {
				a.round = n
			}
		case "researcher_finished":
			if a.state != "verified" && a.state != "error" {
				a.state = "finished"
			}
			a.finished = when
			if n := roundOf(ev.Text); n > a.round {
				a.round = n
			}
		case "agent-error":
			a.state = "error"
			a.finished = when
			a.exit = "error"
		case "score":
			a.score = ev.Text
			if strings.HasPrefix(ev.Text, "pass") {
				a.state = "verified"
			} else if a.state != "verified" {
				a.state = "finished"
			}
			a.finished = when
		case "solved":
			a.state = "verified"
			if a.finished.IsZero() {
				a.finished = when
			}
		}
	}
	for _, m := range messages {
		a := touch(m.Alias)
		if a == nil {
			a = touch(m.From)
		}
		if a == nil {
			continue
		}
		when := parseUTC(m.UTC)
		if when.After(a.last) || a.lastKind == "" {
			a.last = when
			a.lastKind = m.Kind
			a.lastText = m.Text
		}
		if peerKind(m.Kind) {
			a.peers++
		}
		if m.Kind == KindClaim {
			a.state = "verified"
		}
	}
	for alias, sc := range scores {
		a := touch(alias)
		if a == nil {
			continue
		}
		a.score = sc.String()
		if sc.Verdict == VerdictPass {
			a.state = "verified"
		}
	}
	var out []AgentView
	for _, alias := range order {
		a := by[alias]
		if !live && a.state == "running" {
			a.state = "finished"
		}
		if a.peers < a.recorded {
			a.peers = a.recorded
		}
		act := researcherActivity(rec.RunID, a.alias, journal, messages)
		subs := subagentViews(rec.RunID, a.alias)
		if !live || (a.state != "running" && a.state != "hold") {
			for i := range subs {
				if subs[i].State == "running" {
					subs[i].State = "stopped"
				}
			}
		}
		out = append(out, AgentView{
			Alias:         a.alias,
			State:         a.state,
			Round:         a.round,
			StartedAt:     stamp(a.started),
			FinishedAt:    stamp(a.finished),
			LastSeen:      stamp(a.last),
			LastKind:      a.lastKind,
			LastText:      Scrub(a.lastText),
			PeerPosts:     a.peers,
			Score:         Scrub(a.score),
			ExitStatus:    a.exit,
			Provider:      a.provider,
			Model:         a.model,
			Effort:        a.effort,
			Recent:        recentFromActivity(act),
			Activity:      act,
			Subagents:     subs,
			SubagentCount: max(a.subagents, len(subs)),
		})
	}
	return out
}

type agentAcc struct {
	alias     string
	state     string
	provider  string
	model     string
	effort    string
	round     int
	peers     int
	recorded  int
	subagents int
	exit      string
	score     string
	lastKind  string
	lastText  string
	started   time.Time
	finished  time.Time
	last      time.Time
}

func (s *RunStore) readRecord(id string) (RunRecord, error) {
	data, err := os.ReadFile(filepath.Join(s.root, "runs", id, "run.json"))
	if err != nil {
		return RunRecord{}, err
	}
	var rec RunRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return RunRecord{}, err
	}
	if strings.TrimSpace(rec.RunID) == "" {
		rec.RunID = id
	}
	return rec, nil
}

func (s *RunStore) readControl(runID string) RunControl {
	data, err := os.ReadFile(filepath.Join(s.root, "runs", runID, "control.json"))
	if err != nil {
		return RunControl{}
	}
	var c RunControl
	if json.Unmarshal(data, &c) != nil {
		return RunControl{}
	}
	return c
}

func (s *RunStore) readJournal(runID string) []JournalEvent {
	var out []JournalEvent
	for _, ev := range readNDJSON[JournalEvent](filepath.Join(s.root, "runs", runID, "journal.ndjson")) {
		if runID == "" || ev.RunID == runID {
			out = append(out, ev)
		}
	}
	return out
}

func (s *RunStore) readBoard(runID string) []BoardLine {
	return boardLinesForRun(readNDJSON[Message](filepath.Join(s.root, "runs", runID, "board.ndjson")), runID)
}

func boardLinesForRun(messages []Message, runID string) []BoardLine {
	var out []BoardLine
	for _, m := range messages {
		if runID != "" && strings.TrimSpace(m.RunID) != runID {
			continue
		}
		out = append(out, BoardLine{
			ID:    m.ID,
			UTC:   m.UTC,
			From:  m.From,
			Alias: aliasKey(m.From),
			To:    Scrub(m.To),
			Kind:  NormalizeKind(m.Kind),
			Text:  Scrub(m.Text),
		})
	}
	return out
}

func (s *RunStore) readScores(runID string) map[string]Score {
	dir := filepath.Join(s.root, "runs", runID, "researchers")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	out := map[string]Score{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name(), "score.json"))
		if err != nil {
			continue
		}
		var sc Score
		if json.Unmarshal(data, &sc) != nil {
			continue
		}
		out[e.Name()] = sc
	}
	return out
}

type experimentSnap struct {
	Review     Review     `json:"review"`
	ID         string     `json:"id"`
	Version    string     `json:"version,omitempty"`
	Seed       int64      `json:"seed,omitempty"`
	Goal       string     `json:"goal"`
	Verifier   Verifier   `json:"verifier"`
	Completion Completion `json:"completion"`
	Limits     Limits     `json:"limits"`
	Research   Research   `json:"research"`
	Scope      Scope      `json:"scope"`
	Runner     RunnerSpec `json:"runner"`
	Context    string     `json:"context,omitempty"`
}

// ExperimentView is the observer's YAML summary. The full goal stays in RunView.Goal.
type ExperimentView struct {
	Budget             *BudgetPolicyView     `json:"budget,omitempty"`
	FinalSummary       *SummaryPolicy        `json:"final_summary,omitempty"`
	LiveSummary        LiveSummaryPolicyView `json:"live_summary"`
	ID                 string                `json:"id,omitempty"`
	Summary            string                `json:"summary,omitempty"`
	Communication      string                `json:"communication,omitempty"`
	Artifacts          string                `json:"artifacts,omitempty"`
	Memory             string                `json:"memory,omitempty"`
	MemoryNamespace    string                `json:"memory_namespace,omitempty"`
	Subagents          bool                  `json:"subagents,omitempty"`
	SubagentConcurrent int                   `json:"subagent_concurrent,omitempty"`
	SubagentTotal      int                   `json:"subagent_total,omitempty"`
	SubagentDepth      int                   `json:"subagent_depth,omitempty"`
	Agents             int                   `json:"agents,omitempty"`
	Deadline           string                `json:"deadline,omitempty"`
	TurnTimeout        string                `json:"turn_timeout,omitempty"`
	Runner             string                `json:"runner,omitempty"`
	AllowedDomains     []string              `json:"allowed_domains,omitempty"`
	DeniedDomains      []string              `json:"denied_domains,omitempty"`
	Context            string                `json:"context,omitempty"`
	Version            string                `json:"version,omitempty"`
	Seed               int64                 `json:"seed,omitempty"`
	Provider           string                `json:"provider,omitempty"`
	Model              string                `json:"model,omitempty"`
	FallbackProvider   string                `json:"fallback_provider,omitempty"`
	FallbackModel      string                `json:"fallback_model,omitempty"`
}

func experimentViewOf(snap experimentSnap, rec RunRecord) *ExperimentView {
	if experimentSnapEmpty(snap) {
		return nil
	}
	ch := Experiment{ID: snap.ID, Research: snap.Research}
	mem := ch.memoryMode()
	ns := ""
	if mem == MemoryExperiment {
		ns = ch.memoryNamespace()
	}
	agents := rec.Agents
	if agents == 0 {
		agents = snap.Limits.Agents
	}
	sub := snap.Research.Subagents.normalized()
	return &ExperimentView{
		Budget:             budgetPolicyView(snap.Research.Budget),
		FinalSummary:       summaryPolicyView(snap.Research.Summary),
		LiveSummary:        liveSummaryPolicyView(snap.Research.LiveSummary, Experiment{Limits: snap.Limits}.deadline()),
		ID:                 Scrub(strings.TrimSpace(snap.ID)),
		Summary:            Scrub(goalSummary(snap.Goal)),
		Communication:      ch.communication(),
		Artifacts:          ch.artifactSharing(),
		Memory:             mem,
		MemoryNamespace:    ns,
		Subagents:          sub.Enabled,
		SubagentConcurrent: sub.MaxConcurrent,
		SubagentTotal:      sub.MaxTotal,
		SubagentDepth:      sub.MaxDepth,
		Agents:             agents,
		Deadline:           strings.TrimSpace(snap.Limits.Deadline),
		TurnTimeout:        strings.TrimSpace(snap.Limits.TurnTimeout),
		Runner:             runnerSummary(snap.Runner),
		Provider:           strings.TrimSpace(snap.Runner.Primary.Provider),
		Model:              strings.TrimSpace(snap.Runner.Primary.Model),
		FallbackProvider:   firstFallbackProvider(snap.Runner),
		FallbackModel:      firstFallbackModel(snap.Runner),
		AllowedDomains:     append([]string(nil), snap.Scope.AllowedDomains...),
		DeniedDomains:      append([]string(nil), snap.Scope.DeniedDomains...),
		Context:            strings.TrimSpace(snap.Context),
		Version:            strings.TrimSpace(snap.Version),
		Seed:               snap.Seed,
	}
}

func experimentSnapEmpty(s experimentSnap) bool {
	return strings.TrimSpace(s.ID) == "" &&
		strings.TrimSpace(s.Goal) == "" &&
		strings.TrimSpace(s.Version) == "" &&
		s.Seed == 0 &&
		s.Limits == (Limits{}) &&
		researchEmpty(s.Research) &&
		len(s.Scope.AllowedDomains) == 0 &&
		len(s.Scope.DeniedDomains) == 0 &&
		len(s.Scope.AllowedCIDRs) == 0 &&
		strings.TrimSpace(s.Scope.Enforcement) == "" &&
		strings.TrimSpace(s.Runner.Primary.Provider) == "" &&
		len(s.Runner.Argv) == 0 &&
		len(s.Runner.Fallback) == 0 &&
		strings.TrimSpace(s.Context) == ""
}

func researchEmpty(r Research) bool {
	return r.Budget == nil && r.Summary == (SummaryPolicy{}) && r.LiveSummary == (LiveSummaryPolicy{}) &&
		strings.TrimSpace(r.Diversity) == "" &&
		strings.TrimSpace(r.Communication) == "" &&
		strings.TrimSpace(r.Artifacts) == "" &&
		strings.TrimSpace(r.Memory) == "" &&
		strings.TrimSpace(r.MemoryNamespace) == "" &&
		r.Subagents == (SubagentPolicy{}) &&
		len(r.Perspectives) == 0
}

func goalSummary(goal string) string {
	goal = strings.TrimSpace(goal)
	if goal == "" {
		return ""
	}
	if i := strings.IndexByte(goal, '\n'); i >= 0 {
		return strings.TrimSpace(goal[:i])
	}
	return goal
}

func firstFallbackProvider(r RunnerSpec) string {
	for _, fallback := range r.Fallback {
		if provider := strings.TrimSpace(fallback.Provider); provider != "" {
			return provider
		}
	}
	return ""
}

func firstFallbackModel(r RunnerSpec) string {
	for _, fallback := range r.Fallback {
		if strings.TrimSpace(fallback.Provider) == "" {
			continue
		}
		return strings.TrimSpace(fallback.Model)
	}
	return ""
}

func runnerSummary(r RunnerSpec) string {
	primary := strings.TrimSpace(r.Primary.Provider)
	if primary == "" && len(r.Argv) > 0 {
		primary = "exec"
	}
	if primary == "" {
		return ""
	}
	parts := []string{primary}
	for _, f := range r.Fallback {
		if p := strings.TrimSpace(f.Provider); p != "" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, " → ")
}

func readNDJSON[T any](path string) []T {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []T
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var item T
		if json.Unmarshal([]byte(line), &item) != nil {
			continue
		}
		out = append(out, item)
	}
	return out
}

func aliasKey(name string) string {
	name = strings.TrimSpace(name)
	if name == "" || strings.EqualFold(name, "supervisor") {
		return ""
	}
	up := strings.ToUpper(name)
	for _, p := range []string{"RESEARCHER-"} {
		if strings.HasPrefix(up, p) {
			rest := strings.TrimSpace(name[len(p):])
			if rest == "" {
				return ""
			}
			return rest
		}
	}
	return name
}

func peerKind(kind string) bool {
	switch NormalizeKind(kind) {
	case KindDiscovery, KindFailedRoute, KindCandidate, KindHypothesis, KindAsk, KindReply, KindAnswer, KindAgree, KindChallenge, KindHandoff, KindBroadcast:
		return true
	default:
		return false
	}
}

func roundOf(text string) int {
	m := reRoundNo.FindStringSubmatch(text)
	if len(m) != 2 {
		return 0
	}
	n := 0
	fmt.Sscanf(m[1], "%d", &n)
	return n
}

func parseUTC(s string) time.Time {
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(s))
	if err != nil {
		return time.Time{}
	}
	return t
}

func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func durationBetween(start, end string, now time.Time) time.Duration {
	a := parseUTC(start)
	if a.IsZero() {
		return 0
	}
	b := parseUTC(end)
	if b.IsZero() {
		b = now
	}
	d := b.Sub(a)
	if d < 0 {
		return 0
	}
	return d
}

func formatDurShort(d time.Duration) string {
	d = d.Round(time.Second)
	h := int(d.Hours())
	m := int(d.Minutes()) % 60
	sec := int(d.Seconds()) % 60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, sec)
	}
	return fmt.Sprintf("%02d:%02d", m, sec)
}

func clockOf(s string) string {
	t := parseUTC(s)
	if t.IsZero() {
		return "--:--:--"
	}
	return t.UTC().Format("15:04:05")
}

func scrubJournal(in []JournalEvent) []JournalEvent {
	out := make([]JournalEvent, len(in))
	for i, ev := range in {
		ev.Text = Scrub(ev.Text)
		ev.Beam = Scrub(ev.Beam)
		out[i] = ev
	}
	return out
}

func safeRel(name string) bool {
	if name == "" || strings.Contains(name, "..") || strings.HasPrefix(name, "/") {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if !safeName(part) {
			return false
		}
	}
	return true
}

func safeName(name string) bool {
	if name == "" || name != filepath.Base(name) || strings.Contains(name, "..") {
		return false
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
		default:
			return false
		}
	}
	return true
}

// FormatRuns renders the history table.
func FormatRuns(rows []RunSummary) string {
	var b strings.Builder
	w := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "RUN\tEXPERIMENT\tAGENTS\tVERDICT\tTIME")
	if len(rows) == 0 {
		fmt.Fprintln(w, "-\t-\t-\tno runs\t-")
	}
	for _, r := range rows {
		fmt.Fprintf(w, "%s\t%s\t%d\t%s\t%s\n", r.ID, r.Experiment, r.Agents, r.Verdict, r.Duration)
	}
	_ = w.Flush()
	return b.String()
}

// FormatRun renders one observer view for the terminal.
func FormatRun(v RunView) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n", v.ID)
	fmt.Fprintf(&b, "experiment %s\n", emptyDash(v.ExperimentID))
	fmt.Fprintf(&b, "state      %s\n", emptyDash(v.State))
	fmt.Fprintf(&b, "verdict    %s\n", emptyDash(v.Verdict))
	fmt.Fprintf(&b, "elapsed    %s", v.Elapsed)
	if v.Limit != "" {
		fmt.Fprintf(&b, " / %s", v.Limit)
	}
	fmt.Fprintln(&b)
	fmt.Fprintf(&b, "agents     %d\n", v.Agents)
	fmt.Fprintf(&b, "verifier   %s %s  %d/%d", emptyDash(v.Verifier.Scope), emptyDash(v.Verifier.Mode), v.Verifier.Confirmations, v.Verifier.Needed)
	if v.Verifier.Reached {
		fmt.Fprint(&b, "  reached")
	}
	fmt.Fprintln(&b)
	if v.Verifier.FirstAgent != "" {
		fmt.Fprintf(&b, "first      %s  %s\n", v.Verifier.FirstAgent, clockOf(v.Verifier.FirstAt))
	}
	if v.Termination != "" {
		fmt.Fprintf(&b, "stopped    %s\n", v.Termination)
	}
	fmt.Fprintf(&b, "goal       %s\n", emptyDash(func() string {
		if v.Experiment != nil {
			if s := strings.TrimSpace(v.Experiment.Summary); s != "" {
				return oneLine(s)
			}
		}
		return oneLine(v.Goal)
	}()))
	if len(v.Blockers) > 0 {
		fmt.Fprintln(&b, "OPERATOR-REPORTED BLOCKERS")
		for _, a := range v.Blockers {
			fmt.Fprintf(&b, "  %s  %s  %s  %s\n", a.ID, a.Blocker, emptyDash(a.Researcher), oneLine(a.Note))
		}
	}
	fmt.Fprintln(&b, "RESEARCHERS")
	if len(v.Researchers) == 0 {
		fmt.Fprintln(&b, "  (none)")
	}
	for _, a := range v.Researchers {
		extra := ""
		if a.Round > 0 {
			extra = fmt.Sprintf("  round %d", a.Round)
		}
		if a.LastKind != "" {
			extra += "  " + a.LastKind
		}
		fmt.Fprintf(&b, "  %-16s  %-10s%s\n", a.Alias, strings.ToUpper(a.State), extra)
	}
	fmt.Fprintln(&b, "BOARD")
	msgs := v.Messages
	if len(msgs) > 15 {
		msgs = msgs[len(msgs)-15:]
	}
	if len(msgs) == 0 {
		fmt.Fprintln(&b, "  (empty)")
	}
	for _, m := range msgs {
		who := m.Alias
		if who == "" {
			who = m.From
		}
		fmt.Fprintf(&b, "  %s  %-16s  %-12s  %s\n", clockOf(m.UTC), who, m.Kind, oneLine(m.Text))
	}
	if len(v.Artifacts) > 0 {
		fmt.Fprintln(&b, "ARTIFACTS")
		for _, a := range v.Artifacts {
			fmt.Fprintf(&b, "  %s\n", a.Name)
		}
	}
	return b.String()
}

func formatJournalLine(ev JournalEvent) string {
	who := aliasKey(ev.Beam)
	if who == "" {
		who = ev.Beam
	}
	return fmt.Sprintf("%s  journal   %-16s  %-16s  %s\n", clockOf(ev.UTC), ev.Kind, emptyDash(who), oneLine(Scrub(ev.Text)))
}

func formatBoardLine(m BoardLine) string {
	who := m.Alias
	if who == "" {
		who = m.From
	}
	return fmt.Sprintf("%s  board     %-16s  %-16s  %s\n", clockOf(m.UTC), m.Kind, emptyDash(who), oneLine(m.Text))
}

func mergeRecent(journal []JournalEvent, board []BoardLine, n int) []string {
	type row struct {
		t    time.Time
		line string
	}
	var rows []row
	for _, ev := range journal {
		rows = append(rows, row{parseUTC(ev.UTC), formatJournalLine(ev)})
	}
	for _, m := range board {
		rows = append(rows, row{parseUTC(m.UTC), formatBoardLine(m)})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].t.Before(rows[j].t) })
	if n > 0 && len(rows) > n {
		rows = rows[len(rows)-n:]
	}
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.line
	}
	return out
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 160 {
		return s[:160]
	}
	return s
}

func emptyDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}
