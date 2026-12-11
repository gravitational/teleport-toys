package swarm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

var (
	guestBoardDir     = "/home/beams/swarm/board"
	guestRunDir       = "/home/beams/swarm/run"
	guestWorkDir      = "/home/beams/swarm/work"
	guestContextFile  = "/home/beams/swarm/work/context.md"
	guestArtifactsDir = "/home/beams/swarm/artifacts"
)

type rosterFile struct {
	Owner string   `json:"owner"`
	Beams []Member `json:"beams"`
}

func RunGuest(args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: swarm-guest work|delegate|delegates|peers|inbox|post|status|score|drain-outbox|beam-service")
		return 2
	}
	if isLocalSubagent() {
		switch args[0] {
		case "work", "summarize", "post", "peers", "inbox", "score", "observe", "drain-outbox", "beam-service":
			fmt.Fprintf(os.Stderr, "error: %s is reserved for the root researcher\n", args[0])
			return 1
		}
	}
	switch args[0] {
	case "beam-service":
		if err := guestBeamService(args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	case "summarize":
		if len(args) != 3 || args[1] != "--task-file" {
			fmt.Fprintln(os.Stderr, "summarize requires --task-file")
			return 2
		}
		if err := guestSummarize(args[2]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	case "drain-outbox":
		if err := guestDrainOutbox(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	case "observe":
		if err := guestObserve(args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	case "work":
		goal, taskFile := guestWorkFlags(args[1:])
		spec := guestTaskFile{Goal: goal}
		if taskFile != "" {
			loaded, err := readGuestTaskFile(taskFile)
			if err != nil {
				fmt.Fprintf(os.Stderr, "error: %v\n", err)
				return 1
			}
			spec = loaded
			if goal != "" {
				spec.Goal = goal
			}
		}
		if strings.TrimSpace(spec.Goal) == "" {
			fmt.Fprintln(os.Stderr, "usage: swarm-guest work --goal ...")
			return 2
		}
		if err := guestWork(spec); err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 1
		}
	case "delegate":
		if err := guestDelegateCLI(args[1:]); err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 1
		}
	case "delegates":
		if err := guestDelegatesCLI(); err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 1
		}
	case "peers":
		if err := guestPeers(); err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 1
		}
	case "inbox":
		fmt.Println(guestInboxDigest(40))
	case "score":
		if err := guestScore(); err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 1
		}
	case "status":
		if err := guestStatus(); err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 1
		}
	case "stopped":
		if err := guestStopped(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	case "post":
		if err := guestPostCLI(args[1:]); err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 1
		}
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", args[0])
		return 2
	}
	return 0
}

func guestRequireOwner(action string) (*rosterFile, error) {
	data, err := os.ReadFile("/home/beams/swarm/roster.json")
	if err != nil {
		return nil, err
	}
	var roster rosterFile
	if err := json.Unmarshal(data, &roster); err != nil {
		return nil, err
	}
	if strings.TrimSpace(roster.Owner) == "" {
		return nil, fmt.Errorf("refusing %s: roster has no owner", action)
	}
	self, err := guestSelf(&roster)
	if err != nil {
		return nil, fmt.Errorf("refusing %s: %w", action, err)
	}
	if strings.TrimSpace(self.Owner) == "" {
		return nil, fmt.Errorf("refusing %s: missing beam owner", action)
	}
	if !sameOwner(self.Owner, roster.Owner) {
		return nil, fmt.Errorf("refusing %s: beam owner %s != roster owner %s", action, self.Owner, roster.Owner)
	}
	status, err := exec.Command("tsh", "status").CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("tsh status: %w: %s", err, clip(string(status), 200))
	}
	if email := LoggedInAs(string(status)); email != "" && !rosterIdentityOK(email, roster.Owner, os.Getenv("BEAM_ID")) {
		return nil, fmt.Errorf("refusing %s; tsh identity %s != roster owner %s", action, email, roster.Owner)
	}
	return &roster, nil
}

func guestSelf(roster *rosterFile) (Member, error) {
	id := strings.TrimSpace(os.Getenv("BEAM_ID"))
	alias := strings.TrimSpace(os.Getenv("BEAM_ALIAS"))
	if id == "" && alias == "" {
		return Member{}, fmt.Errorf("BEAM_ID and BEAM_ALIAS unset")
	}
	for _, m := range roster.Beams {
		if id != "" && m.UUID == id {
			return m, nil
		}
		if alias != "" && m.Alias == alias {
			return m, nil
		}
	}
	return Member{}, fmt.Errorf("this beam is not in the roster")
}

func requireAgentBeam(roster *rosterFile) error {
	id := strings.TrimSpace(os.Getenv("BEAM_ID"))
	if id == "" {
		return fmt.Errorf("BEAM_ID unset")
	}
	st := guestState(roster)
	for _, m := range st.agents() {
		if m.UUID == id {
			return nil
		}
	}
	return fmt.Errorf("this beam %s is not a researcher in the roster", id)
}

func guestPostMessage(kind, to, text string) error {
	return guestQueue(Message{
		Kind: NormalizeKind(kind),
		From: guestFromHandle(),
		To:   to,
		Text: clip(text, factTextMax),
	})
}

func guestQueue(m Message) error {
	m.Kind = NormalizeKind(m.Kind)
	if strings.TrimSpace(m.From) == "" {
		m.From = guestFromHandle()
	}
	if strings.TrimSpace(m.Text) == "" {
		return fmt.Errorf("text is required")
	}
	if m.ID == "" {
		m.ID = newID()
	}
	if strings.TrimSpace(m.RunID) == "" {
		m.RunID = strings.TrimSpace(guestLoadControl().RunID)
	}
	if m.UTC == "" {
		m.UTC = time.Now().UTC().Format(time.RFC3339)
	}
	if err := ValidateFact(m); err != nil {
		return err
	}
	dir := guestBoardDir
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	lock, err := lockGuestOutbox()
	if err != nil {
		return err
	}
	defer unlockProcess(lock)
	f, err := os.OpenFile(filepath.Join(dir, "outbox.ndjson"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(data, '\n')); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	fmt.Printf("queued %s\n", m.Kind)
	return nil
}

func guestWorkFlags(args []string) (goal, taskFile string) {
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--goal":
			if i+1 < len(args) {
				goal = args[i+1]
				i++
			}
		case "--task-file":
			if i+1 < len(args) {
				taskFile = args[i+1]
				i++
			}
		}
	}
	return goal, taskFile
}

type guestTaskFile struct {
	Budget        *guestBudget         `json:"budget,omitempty"`
	Goal          string               `json:"goal"`
	ExperimentID  string               `json:"experiment_id,omitempty"`
	Checks        CheckSet             `json:"checks,omitempty"`
	Perspective   string               `json:"perspective,omitempty"`
	Diversity     string               `json:"diversity,omitempty"`
	RunID         string               `json:"run_id,omitempty"`
	StartRound    int                  `json:"start_round,omitempty"`
	TurnTimeout   string               `json:"turn_timeout,omitempty"`
	MaxRounds     int                  `json:"max_rounds,omitempty"`
	ResearcherID  string               `json:"researcher_id,omitempty"`
	Communication string               `json:"communication,omitempty"`
	Runners       []ProviderSpec       `json:"runners,omitempty"`
	Subagents     SubagentPolicy       `json:"subagents,omitempty"`
	Transport     AgentTransportConfig `json:"transport,omitempty"`
}

func readGuestTaskFile(path string) (guestTaskFile, error) {
	var spec guestTaskFile
	data, err := os.ReadFile(path)
	if err != nil {
		return spec, err
	}
	if err := json.Unmarshal(data, &spec); err != nil {
		return spec, err
	}
	return spec, nil
}

func guestSeedKeys() {
	guestEnsurePath()
	if strings.TrimSpace(os.Getenv("OPENAI_API_KEY")) == "" {
		_ = os.Setenv("OPENAI_API_KEY", "teleport")
	}
	if strings.TrimSpace(os.Getenv("ANTHROPIC_API_KEY")) == "" {
		_ = os.Setenv("ANTHROPIC_API_KEY", "teleport")
	}
}

func guestEnsurePath() {
	const extra = "/home/beams/.local/bin:/home/beams/swarm"
	path := strings.TrimSpace(os.Getenv("PATH"))
	if path == "" {
		_ = os.Setenv("PATH", extra)
		return
	}
	for _, dir := range []string{"/home/beams/.local/bin", "/home/beams/swarm"} {
		if !pathHasDir(path, dir) {
			path = dir + string(os.PathListSeparator) + path
		}
	}
	_ = os.Setenv("PATH", path)
}

func pathHasDir(path, dir string) bool {
	for _, p := range strings.Split(path, string(os.PathListSeparator)) {
		if p == dir {
			return true
		}
	}
	return false
}

func guestState(roster *rosterFile) *State {
	return &State{User: roster.Owner, Beams: roster.Beams}
}

func guestWork(spec guestTaskFile) error {
	if err := os.MkdirAll(guestRunDir, 0o755); err != nil {
		return err
	}
	lock, err := processLock(filepath.Join(guestRunDir, "work.lock"))
	if err != nil {
		return fmt.Errorf("researcher already running or lock unavailable: %w", err)
	}
	defer unlockProcess(lock)
	roster, err := guestRequireOwner("work")
	if err != nil {
		return err
	}
	if err := requireAgentBeam(roster); err != nil {
		return fmt.Errorf("refusing work: %w", err)
	}
	guestSeedKeys()
	if err := validateBudgetRunners(spec.Budget, spec.Runners); err != nil {
		return err
	}
	gateway, err := startBudgetGateway(spec.Budget, filepath.Join(guestRunDir, "budget.json"))
	if err != nil {
		return err
	}
	defer gateway.close()
	if len(spec.Runners) == 0 {
		return fmt.Errorf("work requires a runner chain")
	}
	brain := spec.Runners[0].Provider
	st := guestState(roster)
	identity, err := resolveGuestIdentityTask(st, spec.Goal, spec.ExperimentID, spec.Checks)
	if err != nil {
		return err
	}
	identity.Diversity = spec.Diversity
	identity.Communication = spec.Communication
	identity.Subagents = spec.Subagents.normalized()
	if strings.TrimSpace(spec.Perspective) != "" {
		identity.Perspective = strings.TrimSpace(spec.Perspective)
	}
	if strings.TrimSpace(spec.ResearcherID) != "" {
		identity.ResearcherID = strings.TrimSpace(spec.ResearcherID)
	}
	applyPerspective(&identity, st.agents(), identity.Alias, nil)
	if err := persistGuestIdentity(identity); err != nil {
		return err
	}
	if err := os.MkdirAll(guestWorkDir, 0o755); err != nil {
		return err
	}
	_ = os.MkdirAll(guestArtifactsDir, 0o755)
	if id := strings.TrimSpace(identity.ResearcherID); id != "" {
		_ = os.WriteFile("/home/beams/swarm/researcher.id", []byte(id+"\n"), 0o600)
	}
	startRound := resumeStart(spec.RunID, spec.StartRound, guestWorkDir)
	if startRound <= 1 {
		_ = os.RemoveAll(subagentRoot())
	}
	if err := writeSubagentConfig(spec, identity.Alias); err != nil {
		return err
	}
	if spec.Budget != nil {
		_ = os.Remove(filepath.Join(guestRunDir, "local-workers-stop.json"))
	}
	if startRound <= 1 && identity.Communication != CommunicationOff {
		join := fmt.Sprintf("%s joining; objective: %s", identity.Handle, clip(spec.Goal, 160))
		if err := guestPostMessage(KindJoin, "", join); err != nil {
			return err
		}
	}
	if startRound <= 1 {
		_ = os.MkdirAll(guestWorkDir, 0o755)
		_ = os.WriteFile(filepath.Join(guestWorkDir, "events.ndjson"), nil, 0o600)
		_ = os.Remove(guestResultPath(spec.RunID))
		_ = os.Remove(filepath.Join(guestRunDir, "transport.offset"))
		_ = os.Remove(filepath.Join(guestRunDir, "transport.board.offset"))
		_ = os.Remove(filepath.Join(guestRunDir, "transport.report.sha256"))
	}
	stopTransport := startGuestTransport(spec.Transport)
	defer stopTransport()
	tshBin, _ := exec.LookPath("tsh")
	alias := strings.TrimSpace(os.Getenv("BEAM_ALIAS"))
	uuid := strings.TrimSpace(os.Getenv("BEAM_ID"))
	deps := productionGuestDeps(tshBin, spec.Checks)
	deps.runID = spec.RunID
	deps.startRound = startRound
	deps.maxRounds = spec.MaxRounds
	if d, err := time.ParseDuration(strings.TrimSpace(spec.TurnTimeout)); err == nil && d > 0 {
		deps.turnTimeout = d
	}
	deps.runners = spec.Runners
	deps.runBrain = nil
	deps.healthPath = filepath.Join(guestRunDir, "provider-health.json")
	deps.eventsPath = filepath.Join(guestWorkDir, "events.ndjson")
	last, err := runGuestRounds(identity, brain, alias, uuid, spec.Goal, deps)
	if spec.Budget != nil {
		if last != nil {
			gateway.ledger.noteInvocation(last.Usage.Attempts)
		}
		if stopErr := stopBudgetWorkers(spec.RunID); stopErr != nil {
			err = stopErr
		}
		gateway.close()
	}
	if last != nil {
		if spec.Budget != nil {
			var budgetErr error
			last.Budget, budgetErr = readBudgetSnapshot(filepath.Join(guestRunDir, "budget.json"), spec.RunID)
			if budgetErr != nil {
				last.StopReason = "budget_unavailable"
			}
			if last.Budget != nil && last.Budget.StopReason != "" && !(last.StopReason == "deadline" && last.Budget.StopReason == "budget_usage_unavailable") {
				last.StopReason = last.Budget.StopReason
			}
			if reportErr := finalizeBudgetReport(deps.workDir, last); reportErr != nil {
				err = reportErr
			}
		}
		childUsage, childCount := subagentUsage(spec.RunID)
		last.SubagentUsage = childUsage
		last.Subagents = childCount
		last.Usage = last.Usage.add(childUsage)
		data, marshalErr := json.Marshal(last)
		if marshalErr != nil {
			return marshalErr
		}
		if writeErr := atomicGuestWrite(guestResultPath(spec.RunID), append(data, '\n')); writeErr != nil {
			return writeErr
		}
		stopTransport()
		if spec.Transport.enabled() {
			syncCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = guestTransportExchange(syncCtx, spec.Transport)
			cancel()
		}
		if _, writeErr := os.Stdout.Write(append(data, '\n')); writeErr != nil {
			return writeErr
		}
	}
	return err
}

type guestRoundDeps struct {
	localStopPath string
	workDir       string
	inboxPath     string
	controlPath   string
	maxRounds     int
	turnTimeout   time.Duration
	pause         time.Duration
	runID         string
	startRound    int
	post          func(Message) error
	runners       []ProviderSpec
	healthPath    string
	eventsPath    string
	runBrain      func(ctx context.Context, prompt string) (string, error)
	grade         func(ctx context.Context) Score
	sleep         func(time.Duration)
}

type guestProgress struct {
	RunID string `json:"run_id"`
	Round int    `json:"round"`
}

func resumeStart(runID string, startRound int, workDir string) int {
	if startRound <= 0 {
		startRound = 1
	}
	prog, ok := loadGuestProgress(workDir)
	if ok && prog.RunID != "" && prog.RunID == strings.TrimSpace(runID) && prog.Round >= startRound {
		return prog.Round + 1
	}
	return startRound
}

func loadGuestProgress(workDir string) (guestProgress, bool) {
	data, err := os.ReadFile(filepath.Join(workDir, "progress.json"))
	if err != nil {
		return guestProgress{}, false
	}
	var p guestProgress
	if json.Unmarshal(data, &p) != nil {
		return guestProgress{}, false
	}
	return p, true
}

func guestProgressRunID(deps guestRoundDeps) string {
	if id := strings.TrimSpace(deps.runID); id != "" {
		return id
	}
	return strings.TrimSpace(loadControlFile(deps.controlPath).RunID)
}

func saveGuestProgress(workDir, runID string, round int) {
	if strings.TrimSpace(runID) == "" || strings.TrimSpace(workDir) == "" {
		return
	}
	data, err := json.Marshal(guestProgress{RunID: runID, Round: round})
	if err != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(workDir, "progress.json"), append(data, '\n'), 0o600)
}

func productionGuestDeps(tshBin string, checks CheckSet) guestRoundDeps {
	deps := guestRoundDeps{
		workDir:     guestWorkDir,
		inboxPath:   filepath.Join(guestBoardDir, "inbox.ndjson"),
		controlPath: filepath.Join(guestRunDir, "control.json"),
		maxRounds:   0,
		pause:       workRoundPause,
		post:        guestQueue,
		runBrain: func(ctx context.Context, prompt string) (string, error) {
			return runBrainPrompt(ctx, "", prompt)
		},
		sleep: time.Sleep,
	}
	if !checks.empty() {
		deps.grade = func(ctx context.Context) Score {
			return scoreFromChecks("", runChecks(ctx, tshBin, checks))
		}
	}
	return deps
}

func postWrapper(deps guestRoundDeps, kind, text string) {
	if deps.post == nil || strings.TrimSpace(text) == "" {
		return
	}
	_ = deps.post(Message{Kind: kind, Text: text})
}

func runGuestRounds(identity ResearcherIdentity, brain, alias, uuid, taskGoal string, deps guestRoundDeps) (returned *workOut, runErr error) {
	if deps.maxRounds < 0 {
		deps.maxRounds = 0
	}
	if deps.pause <= 0 {
		deps.pause = workRoundPause
	}
	if deps.post == nil {
		deps.post = guestQueue
	}
	if deps.sleep == nil {
		deps.sleep = time.Sleep
	}
	if err := os.MkdirAll(deps.workDir, 0o755); err != nil {
		return nil, err
	}
	if deps.grade == nil {
		_ = os.Remove(filepath.Join(deps.workDir, "score.json"))
	}
	var last *workOut
	ledgerPath := filepath.Join(deps.workDir, "attempts.ndjson")
	var total Usage
	var failovers []Failover
	for _, a := range readNDJSON[attemptRecord](ledgerPath) {
		if a.RunID == deps.runID {
			total = total.add(a.Usage)
			failovers = append(failovers, a.Failovers...)
		}
	}
	defer func() {
		if returned == nil {
			returned = last
		}
		if returned != nil {
			returned.Usage = total
			returned.Failovers = failovers
		}
	}()
	postWrapper(deps, KindResearcherStarted, "started")
	defer func() {
		n := 0
		if last != nil {
			n = last.Rounds
		}
		postWrapper(deps, KindResearcherFinished, fmt.Sprintf("rounds %d", n))
	}()
	round := deps.startRound
	if round < 1 {
		round = 1
	}
	for underRoundCap(round, deps.maxRounds) {
		if err := invocationBudgetError(); err != nil {
			if last == nil {
				last = &workOut{Brain: brain, Beam: alias, UUID: uuid, Goal: taskGoal}
			}
			break
		}
		if halt, _ := roundShouldStop(deps); halt {
			break
		}
		postWrapper(deps, KindRoundStarted, fmt.Sprintf("round %d", round))
		roundClosed := false
		finishRound := func() {
			if roundClosed {
				return
			}
			roundClosed = true
			postWrapper(deps, KindRoundFinished, fmt.Sprintf("round %d", round))
		}
		prompt := researcherPrompt(identity, inboxDigestFrom(deps.inboxPath, 40, strings.TrimSpace(loadControlFile(deps.controlPath).RunID)), round)
		roundStart := time.Now()
		ctx, cancel := guestTurnContext(deps, roundStart)
		raw, outcome, berr := invokeGuestBrain(ctx, deps, prompt)
		cancel()
		total = total.add(outcome.usage)
		failovers = append(failovers, outcome.failovers...)
		if last == nil {
			last = &workOut{Brain: brain, Beam: alias, UUID: uuid, Goal: taskGoal}
		}
		last.Rounds = round
		if outcome.provider.Provider != "" {
			last.Provider, last.Model, last.Effort = outcome.provider.Provider, outcome.provider.Model, outcome.provider.Effort
			last.Brain = outcome.provider.label()
		}
		attempt := attemptRecord{RunID: deps.runID, Round: round, UTC: time.Now().UTC().Format(time.RFC3339Nano), Provider: outcome.provider, Usage: outcome.usage, Failovers: outcome.failovers}
		if berr != nil {
			attempt.Error = berr.Error()
		}
		if err := appendAttempt(ledgerPath, attempt); err != nil {
			finishRound()
			return last, err
		}
		if errors.Is(berr, errBudgetStopped) {
			if strings.TrimSpace(raw) != "" {
				last.Report = strings.TrimSpace(raw)
				if parsed, parseErr := parseWorkOut(raw, brain, alias, uuid, taskGoal); parseErr == nil && strings.TrimSpace(parsed.Report) != "" {
					last.Report = strings.TrimSpace(parsed.Report)
				}
			}
			report, reportErr := preserveResearcherReport(deps.workDir, roundStart, last.Report)
			if reportErr != nil {
				finishRound()
				return last, reportErr
			}
			last.Report = report
			finishRound()
			break
		}
		if halt, why := roundShouldStop(deps); halt && why != runControlHold {
			partial := strings.TrimSpace(raw)
			if parsed, err := parseWorkOut(raw, brain, alias, uuid, taskGoal); err == nil && strings.TrimSpace(parsed.Report) != "" {
				partial = parsed.Report
			}
			if partial == "" {
				partial = last.Report
			}
			report, reportErr := preserveResearcherReport(deps.workDir, roundStart, partial)
			if reportErr != nil {
				finishRound()
				return last, reportErr
			}
			last.Report = report
			if why == "deadline" || loadControlFile(deps.controlPath).Reason == "deadline" {
				last.StopReason = "deadline"
			}
			finishRound()
			break
		}
		if berr != nil {
			_ = deps.post(Message{
				Kind: KindAlert, From: identity.Handle,
				Text: clip(fmt.Sprintf("%s round %d provider error: %s", identity.Handle, round, berr.Error()), factTextMax),
			})
			finishRound()
			if errors.Is(berr, context.Canceled) {
				return last, berr
			}
			// Deadline, Codex stream death, and other runner failures used to
			// exit the guest. The supervisor then respawned from round 1 and
			// flooded JOIN/ALERT without ever reaching the fallback runner.
			saveGuestProgress(deps.workDir, guestProgressRunID(deps), round)
			round++
			if underRoundCap(round, deps.maxRounds) {
				if halt, _ := roundShouldStop(deps); halt {
					break
				}
				deps.sleep(deps.pause)
			}
			continue
		}
		report := strings.TrimSpace(raw)
		if w, perr := parseWorkOut(raw, brain, alias, uuid, taskGoal); perr == nil && strings.TrimSpace(w.Report) != "" {
			report = strings.TrimSpace(w.Report)
		}
		report, err := preserveResearcherReport(deps.workDir, roundStart, report)
		if err != nil {
			finishRound()
			return nil, err
		}
		out := &workOut{
			Brain: brain, Beam: alias, UUID: uuid, Goal: taskGoal, Report: report, Rounds: round,
			Provider: outcome.provider.Provider, Model: outcome.provider.Model, Effort: outcome.provider.Effort,
			Usage: total, Failovers: failovers,
		}
		if label := outcome.provider.label(); outcome.provider.Provider != "" {
			out.Brain = label
		}
		if deps.grade != nil {
			capCtx, capCancel := context.WithTimeout(context.Background(), 45*time.Second)
			sc := deps.grade(capCtx)
			capCancel()
			sc.Beam = alias
			out.Score = &sc
			if data, merr := json.MarshalIndent(sc, "", "  "); merr == nil {
				_ = os.WriteFile(filepath.Join(deps.workDir, "score.json"), append(data, '\n'), 0o600)
			}
			if sc.Verdict == VerdictPass {
				last = out
				finishRound()
				break
			}
		}
		last = out
		finishRound()
		saveGuestProgress(deps.workDir, guestProgressRunID(deps), round)
		round++
		if underRoundCap(round, deps.maxRounds) {
			if halt, _ := roundShouldStop(deps); halt {
				break
			}
			deps.sleep(deps.pause)
		}
	}
	if last == nil {
		last = &workOut{Brain: brain, Beam: alias, UUID: uuid, Goal: taskGoal, Report: "stopped before a work round"}
	}
	if halt, why := roundShouldStop(deps); halt && (why == "deadline" || loadControlFile(deps.controlPath).Reason == "deadline") {
		last.StopReason = "deadline"
		if err := finalizeDeadlineReport(deps.workDir, last); err != nil {
			return last, err
		}
	}
	return last, nil
}

// The deadline closes the research invocation without another model request.
// Prefer the durable report over interrupted closing text and disclose gaps.
func finalizeDeadlineReport(workDir string, out *workOut) error {
	report := strings.TrimSpace(out.Report)
	path := filepath.Join(workDir, "report.md")
	if data, err := os.ReadFile(path); err == nil && strings.TrimSpace(string(data)) != "" {
		report = strings.TrimSpace(string(data))
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	if report == "" || report == "stopped before a work round" || report == "round finished without a report" {
		report = "No findings were saved before the research deadline."
	}
	report += "\n\nResearch deadline reached. Further research stopped; these are the findings saved so far.\n"
	out.Report = report
	return os.WriteFile(path, []byte(report), 0o600)
}

func underRoundCap(round, max int) bool {
	return max <= 0 || round <= max
}

func roundShouldStop(deps guestRoundDeps) (bool, string) {
	if deps.localStopPath != "" {
		data, err := os.ReadFile(deps.localStopPath)
		if err == nil {
			var stop RunControl
			if json.Unmarshal(data, &stop) != nil || stop.RunID == deps.runID {
				return true, "parent_finished"
			}
		}
		if err != nil && !os.IsNotExist(err) {
			return true, "parent_control_unavailable"
		}
	}
	c := loadControlFile(deps.controlPath)
	if deps.controlPath != "" && deps.runID != "" && c.RunID != deps.runID {
		return true, "control_run_mismatch"
	}
	return controlHalted(c, time.Now())
}

// Stop and deadline cancellation apply during a provider turn. Hold takes
// effect between turns so active responses can finish and report their usage.
func guestTurnContext(deps guestRoundDeps, now time.Time) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.Background(), turnBudget(deps, now))
	if deps.controlPath == "" {
		return ctx, cancel
	}
	go func() {
		tick := time.NewTicker(200 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if halt, why := roundShouldStop(deps); halt && why != runControlHold {
					cancel()
					return
				}
			}
		}
	}()
	return ctx, cancel
}

func loadControlFile(path string) RunControl {
	if strings.TrimSpace(path) == "" {
		return RunControl{State: runControlGo}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return RunControl{State: runControlStop, Reason: "control_unavailable"}
	}
	var c RunControl
	if json.Unmarshal(data, &c) != nil {
		return RunControl{State: runControlStop, Reason: "control_invalid"}
	}
	if strings.TrimSpace(c.State) == "" {
		return RunControl{State: runControlStop, Reason: "control_invalid"}
	}
	return c
}

func researcherPrompt(id ResearcherIdentity, inbox string, round int) string {
	base := agentPromptFrom(id)
	extra := "\nKeep report.md up to date with findings and evidence throughout research. The research deadline can interrupt a turn; when research stops, the saved report and artifacts are finalized for the master summary. Use `swarm-guest status` to check the current UTC time, remaining research seconds, and inference allowance. Do not infer the current time from an absolute deadline or claim a budget cutoff without a recorded stop. While state is go and time remains, continue useful research; a short deadline does not mean time has already expired.\n"
	if os.Getenv("BEAM_SWARM_BUDGET_LEDGER") != "" {
		extra += "\nThis Beam uses best-effort inference budgeting. Save findings incrementally to report.md so they survive a budget stop. When the gateway reports budget_exhausted, make no further model requests; existing findings and artifacts will be finalized locally. Requests already in flight can exceed the allowance and may finish.\n"
	}
	if round > 1 {
		extra += "\nYour previous workspace is intact. Inspect it if useful. Continue from existing notes and artifacts; do not restart the investigation from scratch.\n"
	}
	board := fmt.Sprintf("Inbox (newest last):\n%s\n", inbox)
	if id.Communication == CommunicationOff {
		board = "Peer board is off. There is no inbox.\n"
	}
	timeNote := ""
	ctrl := guestLoadControl()
	if deadline, err := time.Parse(time.RFC3339, strings.TrimSpace(ctrl.Deadline)); err == nil {
		now := time.Now().UTC()
		remaining := deadline.Sub(now)
		if remaining < 0 {
			remaining = 0
		}
		timeNote = fmt.Sprintf(" Current UTC time: %s. Time remaining: %s.", now.Format(time.RFC3339), remaining.Round(time.Second))
	}
	return fmt.Sprintf("%s%s\nRound %d continues the same experiment.%s Do not change approach for its own sake. Do not re-announce a conclusion the board already holds.\n\n%s", base, extra, round, timeNote, board)
}

// Finalization uses saved evidence and no additional inference allowance.
func finalizeBudgetReport(workDir string, out *workOut) error {
	if out.Budget == nil || out.Budget.StopReason == "" {
		return nil
	}
	report := strings.TrimSpace(out.Report)
	path := filepath.Join(workDir, "report.md")
	if data, err := os.ReadFile(path); err == nil && strings.TrimSpace(string(data)) != "" {
		report = strings.TrimSpace(string(data))
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	if report == "" || report == "round finished without a report" || report == "stopped before a work round" {
		report = "No findings were saved before the budget stop."
	}
	status := "Budget accounting stopped: " + out.Budget.StopReason + "."
	if out.StopReason == "deadline" && out.Budget.StopReason == "budget_usage_unavailable" {
		status = "Budget accounting incomplete: an inference request was interrupted at the research deadline before its token usage was captured."
	}
	if out.Budget.StopReason == "budget_almost_reached" {
		status = "Budget almost reached. Further model requests stopped; these are the findings saved so far."
	}
	if out.Budget.StopReason == "budget_exhausted" {
		status = "Budget reached. Further model requests stopped; these are the findings saved so far."
	}
	if out.Budget.DeniedEndpoint != "" {
		status += "\nRejected endpoint: " + out.Budget.DeniedEndpoint + "."
	}
	if out.Budget.UpstreamStatus != 0 {
		status += fmt.Sprintf("\nInference provider last returned HTTP %d; that reply was booked at $0. Check the researcher events for the API error.", out.Budget.UpstreamStatus)
	}
	report += fmt.Sprintf("\n\n%s\nEstimated inference spend: $%.6f / $%.6f; remaining: $%.6f. Best-effort accounting; in-flight requests can exceed the allowance. Unmeasured requests: %d.\n", status, out.Budget.EstimatedUSD, out.Budget.LimitUSD, out.Budget.RemainingUSD, out.Budget.UnmeasuredRequests)
	out.Report = report
	return os.WriteFile(path, []byte(report), 0o600)
}

func turnBudget(deps guestRoundDeps, now time.Time) time.Duration {
	ctrl := loadControlFile(deps.controlPath)
	remain := time.Duration(0)
	if t, err := time.Parse(time.RFC3339, strings.TrimSpace(ctrl.Deadline)); err == nil {
		remain = t.Sub(now)
		if remain <= 0 {
			return time.Second
		}
	}
	limit := deps.turnTimeout
	if limit <= 0 {
		if remain > 0 {
			return remain
		}
		return defaultTurnTimeout
	}
	if remain > 0 && remain < limit {
		return remain
	}
	return limit
}

// Keep the durable report across rounds. Closing text has its own artifact and
// supplies the report only when no nonempty report exists.
func preserveResearcherReport(workDir string, _ time.Time, fallback string) (string, error) {
	if err := os.WriteFile(filepath.Join(workDir, "round-summary.md"), []byte(strings.TrimSpace(fallback)+"\n"), 0o600); err != nil {
		return "", err
	}
	path := filepath.Join(workDir, "report.md")
	info, err := os.Stat(path)
	if err == nil && !info.IsDir() && info.Size() > 0 {
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			return "", rerr
		}
		return strings.TrimSpace(string(data)), nil
	}
	if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	text := strings.TrimSpace(fallback)
	if text == "" {
		text = "round finished without a report"
	}
	if werr := os.WriteFile(path, []byte(text+"\n"), 0o600); werr != nil {
		return "", werr
	}
	return text, nil
}

type runnerOutcome struct {
	provider  ProviderSpec
	usage     Usage
	failovers []Failover
}

func invokeGuestBrain(ctx context.Context, deps guestRoundDeps, prompt string) (string, runnerOutcome, error) {
	if deps.runBrain != nil {
		text, err := deps.runBrain(ctx, prompt)
		return text, runnerOutcome{}, err
	}
	if len(deps.runners) == 0 {
		return "", runnerOutcome{}, fmt.Errorf("no agent runner")
	}
	text, usage, used, switches, err := runFailover(ctx, deps.runners, prompt, deps.healthPath, deps.eventsPath, deps.post)
	return text, runnerOutcome{provider: used, usage: usage, failovers: switches}, err
}

func guestPeers() error {
	roster, err := guestRequireOwner("peers")
	if err != nil {
		return err
	}
	self, err := guestSelf(roster)
	if err != nil {
		return err
	}
	for _, m := range roster.Beams {
		if m.Alias == self.Alias || m.UUID == self.UUID {
			continue
		}
		fmt.Printf("%s %s\n", m.Alias, m.UUID)
	}
	return nil
}

func guestStatus() error {
	ctrl := guestLoadControl()
	budget, _ := readBudgetSnapshot(filepath.Join(guestRunDir, "budget.json"), ctrl.RunID)
	fmt.Print(guestLimitStatus(ctrl, budget, time.Now().UTC()))
	if data, err := os.ReadFile("/home/beams/swarm/researcher.id"); err == nil {
		fmt.Printf("researcher %s\n", strings.TrimSpace(string(data)))
	}
	fmt.Printf("workspace %s\n", guestWorkDir)
	return nil
}

func guestLimitStatus(ctrl RunControl, budget *BudgetSnapshot, now time.Time) string {
	var out strings.Builder
	fmt.Fprintf(&out, "state %s\ncurrent_time_utc %s\n", ctrl.State, now.UTC().Format(time.RFC3339))
	if ctrl.RunID != "" {
		fmt.Fprintf(&out, "run %s\n", ctrl.RunID)
	}
	if ctrl.Deadline != "" {
		fmt.Fprintf(&out, "deadline %s\n", ctrl.Deadline)
		if deadline, err := time.Parse(time.RFC3339, ctrl.Deadline); err == nil {
			fmt.Fprintf(&out, "time_remaining_seconds %.0f\n", max(0, deadline.Sub(now).Seconds()))
		}
	}
	if ctrl.Reason != "" {
		fmt.Fprintf(&out, "control_reason %s\n", ctrl.Reason)
	}
	if budget != nil && ctrl.RunID != "" && budget.RunID == ctrl.RunID {
		reason := budget.StopReason
		if reason == "" {
			reason = "none"
		}
		fmt.Fprintf(&out, "inference_limit_usd %.6f\ninference_estimated_usd %.6f\ninference_remaining_usd %.6f\nbudget_stop_reason %s\n", budget.LimitUSD, budget.EstimatedUSD, budget.RemainingUSD, reason)
		fmt.Fprintf(&out, "unmeasured_requests %d\nuntracked_invocations %d\n", budget.UnmeasuredRequests, budget.UntrackedInvocations)
	}
	return out.String()
}

func guestPostCLI(args []string) error {
	if id, err := loadGuestIdentity(); err == nil && id.Communication == CommunicationOff {
		return fmt.Errorf("peer board is off for this experiment")
	}
	msg, err := messageForPost(guestFromHandle(), args)
	if err != nil {
		return err
	}
	return guestQueue(msg)
}

func messageForPost(from string, args []string) (Message, error) {
	if len(args) < 2 {
		return Message{}, fmt.Errorf("usage: swarm-guest post discovery|failed-route|candidate|hypothesis|ask|reply|challenge|agree|handoff|broadcast [--to PEER] TEXT")
	}
	kind := postKind(args[0])
	if kind == "" {
		return Message{}, fmt.Errorf("unknown post kind %q", args[0])
	}
	if kind == KindClaim {
		return Message{}, fmt.Errorf("CLAIM is posted by the verifier")
	}
	var to string
	var words []string
	for i := 1; i < len(args); i++ {
		switch args[i] {
		case "--to":
			if i+1 >= len(args) {
				return Message{}, fmt.Errorf("--to needs a peer")
			}
			to = strings.TrimSpace(args[i+1])
			i++
		case "--evidence", "--text":
			if i+1 >= len(args) {
				return Message{}, fmt.Errorf("%s needs a value", args[i])
			}
			words = append(words, args[i+1])
			i++
		default:
			words = append(words, args[i])
		}
	}
	text := strings.TrimSpace(strings.Join(words, " "))
	if text == "" {
		return Message{}, fmt.Errorf("post text is required")
	}
	if len(text) > factTextMax {
		// clip appends three dots; include them in the board's size limit.
		text = strings.ToValidUTF8(clip(text, factTextMax-3), "")
	}
	switch kind {
	case KindChallenge, KindAgree, KindHandoff:
		if to == "" {
			return Message{}, fmt.Errorf("%s requires --to PEER", strings.ToLower(kind))
		}
	}
	fact := &Fact{ID: defaultFactID(kind, 0)}
	switch kind {
	case KindDiscovery, KindHypothesis, KindCandidate:
		fact.Evidence = text
	case KindFailedRoute:
		fact.Attempted = text
	default:
		fact = nil
	}
	return Message{
		Kind: kind,
		From: from,
		To:   to,
		Text: text,
		Fact: fact,
	}, nil
}

func postKind(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "discovery":
		return KindDiscovery
	case "failed-route", "failed_route", "failedroute":
		return KindFailedRoute
	case "candidate":
		return KindCandidate
	case "hypothesis":
		return KindHypothesis
	case "ask":
		return KindAsk
	case "reply":
		return KindReply
	case "answer":
		return KindAnswer
	case "challenge":
		return KindChallenge
	case "agree":
		return KindAgree
	case "handoff":
		return KindHandoff
	case "broadcast":
		return KindBroadcast
	default:
		return ""
	}
}

func inboxDigestFrom(path string, n int, runID string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return "(empty inbox)"
	}
	runID = strings.TrimSpace(runID)
	var lines []string
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var m Message
		if json.Unmarshal([]byte(line), &m) != nil {
			continue
		}
		if runID != "" && strings.TrimSpace(m.RunID) != runID {
			continue
		}
		if text := FormatFactLine(m); text != "" {
			lines = append(lines, text)
		}
	}
	if len(lines) == 0 {
		return "(empty inbox)"
	}
	if n > 0 && len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func guestInboxDigest(n int) string {
	return inboxDigestFrom(filepath.Join(guestBoardDir, "inbox.ndjson"), n, strings.TrimSpace(guestLoadControl().RunID))
}
