package swarm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/ui"
)

func (c *Supervisor) agents() []Member {
	if c != nil && c.Run != nil && len(c.Run.Members) > 0 {
		return append([]Member(nil), c.Run.Members...)
	}
	if c == nil || c.State == nil {
		return nil
	}
	return c.State.agents()
}

func (c *Supervisor) publishLiveRun() error {
	if c == nil || c.Run == nil {
		return fmt.Errorf("no run")
	}
	return c.Run.PatchRecord(func(rec *RunRecord) error {
		if rec.Agents == 0 {
			rec.Agents = c.desiredAgents()
		}
		if c.Experiment == nil {
			return nil
		}
		rec.ExperimentID = c.Experiment.ID
		rec.ExperimentVersion = c.Experiment.Version
		rec.SchemaVersion = c.Experiment.SchemaVersion
		rec.Seed = c.Experiment.Seed
		rec.VerifierScope = c.Experiment.Verifier.scope()
		rec.VerifierMode = c.Experiment.Verifier.mode()
		rec.Scope = c.Experiment.Scope
		blob, sum, err := c.Experiment.canonical()
		if err != nil {
			return err
		}
		rec.Experiment = blob
		rec.ExperimentSHA256 = sum
		return nil
	})
}

func (c *Supervisor) appendJournal(kind, beam, text string) error {
	if c == nil || c.Run == nil {
		return fmt.Errorf("no run")
	}
	return c.Run.AppendJournal(kind, beam, text)
}

func (c *Supervisor) Orchestrate(ctx context.Context, goal string) (retErr error) {
	defer ui.Active.CloseLive()
	if err := ControllerWritesAllowed(); err != nil {
		return err
	}
	if c == nil || c.Experiment == nil {
		return fmt.Errorf("an experiment file is required; run: swarm run <experiment>")
	}
	if err := c.Experiment.validateBudget(); err != nil {
		return err
	}
	if err := ControllerCanFitRun(c.Experiment.deadline()); err != nil {
		return err
	}
	rc, err := BeginRun("orchestrate")
	if err != nil {
		return err
	}
	c.Run = rc
	noteLaunch(rc)
	releaseOwner, err := rc.holdSupervisor()
	if err != nil {
		return err
	}
	defer releaseOwner()
	if err := c.publishLiveRun(); err != nil {
		return err
	}
	// Deferred before cleanup so it runs after it: the closing summary overlaps
	// researcher shutdown instead of holding the Beams. Its spend can land after
	// the final summary's budget refresh, so fold the ledger in once more.
	var narrator *liveNarrator
	defer func() {
		if narrator != nil {
			narrator.stop(liveSummaryExitWait)
			c.refreshRunBudget()
		}
	}()
	workersStarted := false
	defer func() {
		if c.Run == nil {
			return
		}
		if retErr != nil && !contextCanceled(retErr) {
			_ = c.appendJournal("run-error", "", retErr.Error())
		}
		_ = c.appendJournal("stage", "", stageCleaningUp)
		rec, loadErr := c.Run.LoadRecord()
		if loadErr != nil || strings.TrimSpace(rec.TerminatedAt) == "" {
			_ = c.Run.Finish("none", "incomplete")
		}
		cleanup, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		waitArtifactSync(5 * time.Second)
		if workersStarted {
			if err := c.stopResearchers(cleanup); err != nil {
				_ = c.appendJournal("stop-probe", "", err.Error())
				_ = c.Run.quarantine("termination_unconfirmed")
				retErr = errors.Join(retErr, err)
				return // Automatic cleanup finishes this run once this process exits.
			}
		}
		if err := c.teardownLab(cleanup); err != nil {
			retErr = errors.Join(retErr, err)
			_ = c.Run.quarantine("teardown_failed")
			return
		}
		_ = releaseLeases(c.Run.ID)
		if contextCanceled(retErr) {
			ui.Active.Info("Stopped %s.", c.Run.ID)
		}
	}()
	_ = c.appendJournal("stage", "", stagePreparing)
	if err := c.Adopt(ctx); err != nil {
		return err
	}
	if err := c.requireRoster(ctx); err != nil {
		return err
	}
	_ = c.appendJournal("stage", "", stageInstalling)
	if err := c.pushGuest(ctx); err != nil {
		return err
	}
	ui.Active.Info("Runtime installed")
	if err := c.fenceBeams(ctx); err != nil {
		return err
	}
	if err := c.checkResearcherCapability(ctx); err != nil {
		return err
	}
	agents := c.agents()
	if len(agents) == 0 {
		return fmt.Errorf("need at least one researcher beam")
	}
	if c.Experiment.Research.Summary.Enabled {
		if _, err := c.summaryMaster(); err != nil {
			return err
		}
	}
	c.resetRemoteProviderHealth(ctx)
	_ = c.appendJournal("stage", "", stageSettingUp)
	if err := c.prepareExperiment(ctx); err != nil {
		_, _ = c.Run.SaveControl(runControlStop, "setup")
		return err
	}
	if err := c.snapshotExperimentBundle(); err != nil {
		_, _ = c.Run.SaveControl(runControlStop, "setup")
		return err
	}
	// Reset only at a new-run boundary, before planting declared inputs.
	if err := c.resetGuestBoards(ctx); err != nil {
		return err
	}
	if err := c.applyFixtures(ctx); err != nil {
		_, _ = c.Run.SaveControl(runControlStop, "setup")
		return err
	}
	specs := c.researcherSpecs()
	if len(specs) == 0 {
		return fmt.Errorf("no researchers")
	}
	sharedID, sharedChecks, sharedGoal := c.sharedObjective(goal)
	ui.Active.Field("Run", c.Run.ID)
	ui.Active.Field("Supervisor", supervisorHost())
	ui.Active.Field("Researchers", fmt.Sprintf("%d", len(specs)))
	if c.Experiment != nil {
		ui.Active.Field("Experiment", c.Experiment.ID)
		ui.Active.Field("Verifier", c.Experiment.Verifier.scope()+" "+c.Experiment.Verifier.mode())
		if chain := runnerSummary(c.Experiment.Runner); chain != "" {
			ui.Active.Field("Runners", chain)
		} else if defaults := availableProviders(); len(defaults) > 0 {
			ui.Active.Field("Runners", strings.Join(defaults, " → "))
		}
		if c.Experiment.containmentOn() {
			ui.Active.Field("Containment", "egress enforced")
		} else if c.Experiment.Scope.enforcement() == "none" {
			ui.Active.Field("Containment", "none")
		}
	}
	ui.Active.Field("Goal", goalSummary(sharedGoal))

	deadline := workDeadline
	if c.Experiment != nil {
		deadline = c.Experiment.deadline()
	}
	deadlineAt := time.Now().Add(deadline)
	if _, err := c.Run.SetDeadline(deadlineAt); err != nil {
		return err
	}
	runID := c.Run.ID
	outDir := filepath.Join(c.Run.Dir, "researchers")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	perspectives := map[string]string{}
	if c.diversity() == DiversitySoft {
		for _, spec := range specs {
			if spec.Perspective != "" {
				perspectives[spec.Member.Alias] = spec.Perspective
			}
		}
	}
	record := RunRecord{
		RunID:        runID,
		Started:      time.Now().UTC().Format(time.RFC3339),
		Agents:       len(agents),
		Perspectives: perspectives,
	}
	if c.Experiment.Research.Summary.Enabled {
		master, _ := c.summaryMaster()
		record.Summary = &SummaryRecord{Master: master.Alias, Status: "pending"}
		ui.Active.Field("Master Beam", master.Alias)
	}
	if c.Trial != nil {
		record.SuiteID = c.Trial.SuiteID
		record.VariantID = c.Trial.VariantID
		record.TrialID = c.Trial.TrialID
		record.Attempt = c.Trial.Attempt
	}
	if c.Experiment != nil {
		record.ExperimentID = c.Experiment.ID
		record.ExperimentVersion = c.Experiment.Version
		record.SchemaVersion = c.Experiment.SchemaVersion
		record.Seed = c.Experiment.Seed
		record.Fingerprint = buildFingerprint()
		record.Fingerprint["go"] = runtime.Version()
		record.VerifierScope = c.Experiment.Verifier.scope()
		record.VerifierMode = c.Experiment.Verifier.mode()
		record.RunToken = c.RunToken
		record.Scope = c.Experiment.Scope
		blob, sum, err := c.Experiment.canonical()
		if err != nil {
			return err
		}
		record.Experiment = blob
		record.ExperimentSHA256 = sum
		record.Fingerprint["experiment_sha256"] = sum
	}
	if err := c.Run.SaveRecord(record); err != nil {
		return err
	}
	aliases := make([]string, 0, len(c.agents()))
	for _, m := range c.agents() {
		aliases = append(aliases, m.Alias)
	}
	if err := c.Run.resetAgentInboxes(aliases); err != nil {
		return err
	}
	_ = c.appendJournal("start", "", runID+" "+sharedGoal)
	if err := c.pushRunControl(ctx); err != nil {
		return err
	}

	researcherIDs := map[string]string{}
	var allowIDs []string
	for _, m := range agents {
		id := "r-" + newID()
		researcherIDs[m.Alias] = id
		allowIDs = append(allowIDs, id)
	}
	if err := c.registerResearchers(ctx, allowIDs); err != nil {
		return err
	}
	if c.Experiment != nil {
		assigned, aerr := assignRunners(c.rosterAliases(), c.Experiment.Population)
		if aerr != nil {
			return aerr
		}
		c.assigned = assigned
	}
	if err := c.Experiment.validateBudget(); err != nil {
		return err
	}
	for _, m := range agents {
		if err := validateBudgetRunners(c.assignedBudget(), c.runnerChain(m.Alias, "")); err != nil {
			return err
		}
	}
	c.refreshRunBudget()

	idByAlias := map[string]string{}
	resources := make([]ui.Resource, 0, len(agents))
	for _, m := range agents {
		id := beamProgressID(m)
		idByAlias[m.Alias] = id
		resources = append(resources, ui.Resource{
			ID: id, Type: "Beam", Name: m.Alias, Operation: "running", Done: "done",
			Created: m.Beam.Created, Expires: m.LifetimeEnd(),
			Persona: specPerspective(specs, m.Alias), Runner: primaryRunnerLabel(c, m.Alias),
		})
	}
	progress := ui.Active.BeginProgress(fmt.Sprintf("Running %d Beams", len(agents)), resources, ui.ProgressOptions{})
	defer progress.Close()

	type agentObs struct {
		alias       string
		started     time.Time
		finished    time.Time
		status      string
		rounds      int
		perspective string
	}
	var obsMu sync.Mutex
	var observations []agentObs
	outs := map[string]*workOut{}

	// Keep work independent of the process context so Ctrl+C can push a stop
	// to the guests before the supervisor tears down the SSH sessions.
	workCtx, stopWork := context.WithCancel(context.Background())
	defer stopWork()

	type result struct {
		member Member
		out    *workOut
		err    error
	}
	results := make(chan result, len(agents))
	var wg sync.WaitGroup
	// Join workers before fixture teardown and lease release, but do not
	// hold the pool on hung tsh execs after the run is already decided.
	defer func() { stopWork(); waitGroupTimeout(&wg, stopWorkerWait) }()
	workersStarted = true
	_ = c.appendJournal("stage", "", stageResearching)
	narrator = c.startLiveSummary(deadline)
	for _, m := range agents {
		m := m
		wg.Add(1)
		go func() {
			defer wg.Done()
			started := time.Now()
			seed := specPerspective(specs, m.Alias)
			_ = c.appendJournal("researcher-start", m.Alias, sharedID)
			progress.Observe(idByAlias[m.Alias], "running", primaryRunnerLabel(c, m.Alias), 0, "")
			local := filepath.Join(c.Run.researcherDir(m.Alias), "report.md")
			recordObs := func(status string, rounds int) {
				obsMu.Lock()
				observations = append(observations, agentObs{
					alias: m.Alias, started: started, finished: time.Now(),
					status: status, rounds: rounds, perspective: seed,
				})
				obsMu.Unlock()
			}
			sessionDrops := 0
			for {
				if workCtx.Err() != nil {
					recordObs("cancelled", 0)
					results <- result{member: m, err: workCtx.Err()}
					return
				}
				chain := c.runnerChain(m.Alias, "")
				label := ""
				if len(chain) > 0 {
					label = chain[0].label()
				}
				out, runErr := c.runWorkOnBeam(workCtx, m, label, sharedGoal, sharedID, sharedChecks, local, seed, researcherIDs[m.Alias], chain)
				if held, err := c.Run.LoadControl(); err == nil && strings.EqualFold(held.State, runControlHold) {
					if out == nil || out.Score == nil || out.Score.Verdict != VerdictPass {
						progress.Observe(idByAlias[m.Alias], "waiting", label, 0, "hold")
						for {
							select {
							case <-workCtx.Done():
								recordObs("cancelled", 0)
								results <- result{member: m, out: out, err: workCtx.Err()}
								return
							case <-time.After(workRoundPause):
							}
							ctrl, err := c.Run.LoadControl()
							if err != nil {
								continue
							}
							if halt, why := controlHalted(ctrl, time.Now()); halt && why != runControlHold {
								recordObs("cancelled", 0)
								results <- result{member: m, out: out, err: fmt.Errorf("%s", why)}
								return
							}
							if !strings.EqualFold(ctrl.State, runControlHold) {
								progress.Observe(idByAlias[m.Alias], "running", label, 0, "")
								break
							}
						}
						// Preserve a completed final round across Hold/Resume.
						// Otherwise resume the remaining rounds from saved progress.
						if out == nil || runErr != nil || c.Experiment == nil || underRoundCap(out.Rounds+1, c.Experiment.maxRounds()) {
							continue
						}
					}
				}
				if runErr == nil {
					rounds := 0
					if out != nil {
						rounds = out.Rounds
					}
					status := "ok"
					if out != nil && out.StopReason != "" {
						status = out.StopReason
					}
					recordObs(status, rounds)
					results <- result{member: m, out: out}
					return
				}
				if sessionGone(runErr) {
					sessionDrops++
				} else {
					sessionDrops = 0
				}
				if workCtx.Err() != nil || researcherShouldRelease(c, runErr) || sessionDrops >= sessionGoneGiveUp {
					rounds := 0
					if out != nil {
						rounds = out.Rounds
					}
					recordObs("cancelled", rounds)
					results <- result{member: m, out: out, err: context.Canceled}
					return
				}
				_ = c.appendJournal("agent-retry", m.Alias, runErr.Error())
				progress.Observe(idByAlias[m.Alias], "running", label, 0, "retry")
				if ctrl, err := c.Run.LoadControl(); err == nil {
					if halt, why := controlHalted(ctrl, time.Now()); halt && why != runControlHold {
						recordObs("error", 0)
						results <- result{member: m, out: out, err: runErr}
						return
					}
				}
				select {
				case <-workCtx.Done():
					recordObs("cancelled", 0)
					results <- result{member: m, out: out, err: workCtx.Err()}
					return
				case <-time.After(workRoundPause):
				}
			}
		}()
	}
	go func() {
		wg.Wait()
		close(results)
	}()

	var reports []string
	verdict := "none"
	termination := "completed"
	guestPassers := map[string]struct{}{}
	canaryHits := 0
	passAgent := ""
	stoppedForPass := false
	verificationFailed := false
	finished := map[string]struct{}{}
	var drain <-chan time.Time
	beginDrain := func() {
		if drain != nil {
			return
		}
		drain = time.After(stopWorkerWait)
	}
	deadlineStopping := false
	beginDeadlineStop := func() {
		if deadlineStopping {
			return
		}
		ctrl, err := c.Run.SaveControl(runControlStop, "deadline")
		if err == nil && ctrl.Reason == "operator_stop" {
			termination = "operator_stop"
			stopWork()
			beginDrain()
			return
		}
		deadlineStopping = true
		termination = "deadline"
		ui.Active.Info("Research deadline reached. Collecting final results before the master summary...")
		if err != nil {
			_ = c.appendJournal("control-push", "", err.Error())
		}
		_ = c.appendJournal("stop", "", "deadline")
		// Keep SSH sessions open briefly so guests can flush saved findings,
		// usage and local-worker results. Canceling SSH is not a remote stop.
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		if err := c.pushRequiredRunControl(stopCtx); err != nil {
			_ = c.appendJournal("control-push", "", err.Error())
		}
		cancel()
		beginDrain()
	}
	var noteExperiment func()
	var acceptResult func(r result)
	acceptResult = func(r result) {
		if _, seen := finished[r.member.Alias]; seen {
			return
		}
		finished[r.member.Alias] = struct{}{}
		handle := researcherHandle(r.member.Alias)
		id := idByAlias[r.member.Alias]
		if r.out != nil {
			outs[r.member.Alias] = r.out
		}
		if r.err != nil || r.out == nil {
			if r.err != nil && !contextCanceled(r.err) {
				_ = c.appendJournal("agent-error", r.member.Alias, r.err.Error())
			}
			progress.Finish(id, "", "", r.err)
			return
		}
		rep := r.out.Report
		if r.out.Score != nil {
			// Guest score bytes are diagnostic data, not verifier authority.
			reported := *r.out.Score
			reported.Beam = r.member.Alias
			reported.Source = "guest"
			if data, err := json.MarshalIndent(reported, "", "  "); err == nil {
				_ = os.WriteFile(filepath.Join(c.Run.researcherDir(r.member.Alias), "guest-score.json"), append(data, '\n'), 0o600)
			}
			if reported.Verdict == VerdictPass {
				verified, err := c.verifyReportedPass(ctx, r.member.Alias, c.Experiment.guestChecks())
				r.out.Score = &verified
				if err != nil {
					verificationFailed = true
					_ = c.appendJournal("verification-error", r.member.Alias, err.Error())
				} else if !verified.Reached {
					_ = c.appendJournal("verification-rejected", r.member.Alias, verified.Evidence)
				}
			} else {
				reported.Reached = false
				reported.Verdict = VerdictFail
				r.out.Score = &reported
			}
			if data, err := json.MarshalIndent(r.out.Score, "", "  "); err == nil {
				_ = os.WriteFile(filepath.Join(c.Run.researcherDir(r.member.Alias), "score.json"), append(data, '\n'), 0o600)
			}
		}
		stage := clip(rep, 40)
		block := fmt.Sprintf("# %s task %s\n\n%s\n", handle, sharedID, strings.TrimSpace(rep))
		if r.out.Score != nil {
			_ = c.appendJournal("score", r.member.Alias, r.out.Score.String())
			block = fmt.Sprintf("# %s task %s\n\nScorer: %s\n\n%s\n", handle, sharedID, r.out.Score.String(), strings.TrimSpace(rep))
			stage = r.out.Score.String()
			switch r.out.Score.Verdict {
			case VerdictPass:
				guestPassers[r.member.Alias] = struct{}{}
				if passAgent == "" {
					passAgent = r.member.Alias
				}
				noteExperiment()
			case VerdictFail:
				if verdict == "none" {
					verdict = "fail"
				}
			}
		}
		reports = append(reports, block)
		outs[r.member.Alias] = r.out
		progress.Finish(id, "", stage, nil)
	}
	drainReady := func() {
		for {
			select {
			case r, ok := <-results:
				if !ok {
					return
				}
				acceptResult(r)
			default:
				return
			}
		}
	}
	releaseUnfinished := func() {
		stopWork()
		drainReady()
		now := time.Now()
		for _, m := range agents {
			if _, ok := finished[m.Alias]; ok {
				continue
			}
			finished[m.Alias] = struct{}{}
			obsMu.Lock()
			have := false
			for _, o := range observations {
				if o.alias == m.Alias {
					have = true
					break
				}
			}
			if !have {
				observations = append(observations, agentObs{
					alias: m.Alias, started: now, finished: now, status: "cancelled",
				})
			}
			obsMu.Unlock()
			progress.Finish(idByAlias[m.Alias], "", "released", context.Canceled)
		}
	}
	noteExperiment = func() {
		c.publishScoreboard(ctx, guestPassers)
		guestN := len(guestPassers)
		_ = c.Run.NoteConfirmations(c.confirmationCount(guestN, canaryHits), confirmerNames(guestPassers, passAgent))
		satisfied := c.experimentSatisfied(guestN > 0, canaryHits > 0)
		if !satisfied {
			return
		}
		count := c.confirmationCount(guestN, canaryHits)
		need := 1
		stop := false
		if c.Experiment != nil {
			need = c.Experiment.Completion.need()
			stop = c.Experiment.Completion.stopWhenMet()
		}
		agent := passAgent
		if agent == "" {
			agent = "supervisor"
		}
		if count >= 1 {
			_ = c.Run.NoteFirstPass(agent)
		}
		if count < need {
			return
		}
		if verdict != "pass" {
			verdict = "pass"
			_, _ = c.Run.MarkSolved(agent)
			_ = c.appendJournal("solved", agent, "verifier")
			_, _ = c.Run.Post(Message{
				Kind: KindClaim, From: "supervisor",
				Text: clip("verifier reached "+agent, 240),
				Fact: &Fact{Evidence: "verifier"},
			})
		}
		if stop && !stoppedForPass {
			stoppedForPass = true
			_, _ = c.Run.SaveControl(runControlStop, "pass")
			_ = c.pushRunControl(ctx)
			_ = c.appendJournal("stop", "", "pass")
			stopWork()
			beginDrain()
		}
	}
	ticker := time.NewTicker(brokerInterval)
	defer ticker.Stop()
	deadlineTimer := time.NewTimer(time.Until(deadlineAt))
	defer deadlineTimer.Stop()
	deadlineReached := deadlineTimer.C
	cancelled := ctx.Done()
	stopping := false
	for len(finished) < len(agents) {
		select {
		case <-deadlineReached:
			deadlineReached = nil
			if !stopping && !stoppedForPass {
				beginDeadlineStop()
			}
		case <-cancelled:
			cancelled = nil
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				beginDeadlineStop()
				continue
			}
			stopping = true
			if termination == "completed" && !stoppedForPass {
				termination = "cancelled"
			}
			ui.Active.Info("Stopping %s...", runID)
			for _, m := range agents {
				progress.Update(idByAlias[m.Alias], "waiting", "stopping")
			}
			c.signalGuestsStop("operator_stop")
			stopWork()
			beginDrain()
			// Collect leftover results briefly, then release the pool.
		case <-ticker.C:
			if stopping || ctx.Err() != nil {
				continue
			}
			if ctrl, err := c.Run.LoadControl(); err == nil {
				if halt, why := controlHalted(ctrl, time.Now()); halt && (why == "deadline" || ctrl.Reason == "deadline") && !stoppedForPass {
					beginDeadlineStop()
					continue
				}
			}
			if err := c.BrokerTick(ctx); err != nil {
				_ = c.appendJournal("broker", "", err.Error())
				ui.Active.Warn("broker: %v", err)
			}
			if ok, n, ev, who := c.pollSupervisor(ctx); ok && n > canaryHits {
				canaryHits = n
				if passAgent == "" {
					if alias := aliasForResearcher(researcherIDs, who); alias != "" {
						passAgent = alias
					}
				}
				_ = c.appendJournal("score", "supervisor", ev)
				noteExperiment()
			}
			posts := c.peerPostCounts()
			hold := false
			if ctrl, err := c.Run.LoadControl(); err == nil {
				hold = strings.EqualFold(ctrl.State, runControlHold)
			}
			for _, m := range agents {
				if _, done := outs[m.Alias]; done {
					continue
				}
				status, extra := "running", ""
				if hold {
					status, extra = "waiting", "hold"
				}
				progress.Observe(idByAlias[m.Alias], status, primaryRunnerLabel(c, m.Alias), posts[m.Alias], extra)
			}
			if ctrl, err := c.Run.LoadControl(); err == nil {
				if halt, why := controlHalted(ctrl, time.Now()); halt && why != runControlHold {
					if stoppedForPass {
						termination = "completed"
					} else if termination == "completed" {
						switch {
						case why == "deadline" || ctrl.Reason == "deadline":
							termination = "deadline"
						case why == runControlStop && ctrl.Reason == "operator_stop":
							termination = "operator_stop"
						default:
							termination = "halt"
						}
					}
					if !stoppedForPass {
						_ = c.appendJournal("stop", "", why)
					}
					stopWork()
					beginDrain()
				}
			}
		case <-drain:
			releaseUnfinished()
		case r, ok := <-results:
			if !ok {
				releaseUnfinished()
				break
			}
			acceptResult(r)
		}
	}

	// A guest may finish at the deadline before the timer wins the select.
	if !stopping && !stoppedForPass {
		if ctrl, err := c.Run.LoadControl(); err == nil {
			if halt, why := controlHalted(ctrl, time.Now()); halt && (why == "deadline" || ctrl.Reason == "deadline") {
				beginDeadlineStop()
			}
		}
	}
	_ = c.appendJournal("stage", "", stageCollecting)
	narrator.finish(verdict, termination, stoppedForPass)
	inbox := filepath.Join(outDir, "inbox.md")
	summary := strings.Join(reports, "\n---\n")
	if err := os.WriteFile(inbox, []byte(summary+"\n"), 0o600); err != nil {
		return err
	}
	if !stopping && ctx.Err() == nil {
		if err := c.BrokerTick(ctx); err != nil && !contextCanceled(err) {
			ui.Active.Warn("broker drain: %v", err)
		}
		waitArtifactSync(30 * time.Second)
	}
	if ok, n, ev, who := c.pollSupervisor(ctx); ok && n > canaryHits {
		canaryHits = n
		if passAgent == "" {
			if alias := aliasForResearcher(researcherIDs, who); alias != "" {
				passAgent = alias
			}
		}
		_ = c.appendJournal("score", "supervisor", ev)
		noteExperiment()
	}
	synthPath := filepath.Join(outDir, "summary.md")
	_ = os.WriteFile(synthPath, []byte(summary+"\n"), 0o600)
	obsMu.Lock()
	obsCopy := append([]agentObs(nil), observations...)
	obsMu.Unlock()
	posts := c.peerPostCounts()
	var recs []ResearcherRecord
	for _, o := range obsCopy {
		rec := ResearcherRecord{
			Alias:      o.alias,
			Runner:     "",
			Started:    o.started.UTC().Format(time.RFC3339),
			Finished:   o.finished.UTC().Format(time.RFC3339),
			Rounds:     o.rounds,
			ExitStatus: o.status,
			PeerPosts:  posts[o.alias],
		}
		if c.diversity() == DiversitySoft {
			rec.Perspective = o.perspective
		}
		if w := outs[o.alias]; w != nil {
			rec.Budget = w.Budget
			rec.Provider = w.Provider
			rec.Model = w.Model
			rec.Effort = w.Effort
			rec.Usage = w.Usage
			rec.Failovers = w.Failovers
			rec.Subagents = w.Subagents
			rec.SubagentUsage = w.SubagentUsage
			if w.Provider != "" {
				rec.Runner = w.Provider
			}
		}
		if rec.Budget == nil {
			rec.Budget = readObserverReceipt(filepath.Join(c.Run.researcherDir(o.alias), "observer.json"), c.Run.ID).Budget
		}
		recs = append(recs, rec)
	}
	msgs, _ := c.Run.LoadBoard()
	_ = c.Run.NoteResearchers(recs, c.confirmationCount(len(guestPassers), canaryHits), confirmerNames(guestPassers, passAgent), len(MessagesForRun(msgs, c.Run.ID)))
	if scores, err := c.EvaluateGraders(ctx); err != nil {
		_ = c.appendJournal("grader-error", "", err.Error())
	} else if len(scores) > 0 {
		if rec, err := c.Run.LoadRecord(); err == nil {
			rec.Scores = scores
			_ = c.Run.SaveRecord(rec)
		}
	}
	if c.Experiment != nil && c.Experiment.reviewRequired() && verdict != "pass" {
		verdict = "review_required"
	}
	// The last worker result can win the select before cancellation/control.
	// Reconcile termination before recording a completed, valid trial.
	if termination == "completed" && !stoppedForPass {
		if ctx.Err() != nil {
			termination = "cancelled"
		} else if ctrl, err := c.Run.LoadControl(); err == nil {
			if halt, why := controlHalted(ctrl, time.Now()); halt && why != runControlHold {
				switch {
				case why == "deadline" || ctrl.Reason == "deadline":
					termination = "deadline"
				case why == runControlStop && ctrl.Reason == "operator_stop":
					termination = "operator_stop"
				default:
					termination = "halt"
				}
			}
		}
	}
	if verificationFailed && (termination == "completed" || termination == "deadline") {
		termination = "verification_error"
	}
	if termination == "completed" && c.Experiment.Research.Budget != nil {
		for _, r := range recs {
			if strings.HasPrefix(r.ExitStatus, "budget_") && r.ExitStatus != "budget_exhausted" && r.ExitStatus != "budget_almost_reached" {
				termination = "budget_error"
				break
			}
			if r.Budget != nil && r.Budget.StopReason != "" {
				if r.Budget.StopReason == "budget_exhausted" || r.Budget.StopReason == "budget_almost_reached" {
					termination = r.Budget.StopReason
				} else {
					termination = "budget_error"
					break
				}
			}
		}
	}
	if ctrl, err := c.Run.LoadControl(); err == nil && ctrl.Reason == "operator_stop" && termination == "deadline" {
		termination = "operator_stop"
	}
	// No researcher returned a result, so a failed verdict measured nothing.
	if len(reports) == 0 && verdict != "pass" && (termination == "completed" || termination == "deadline") {
		termination = "researcher_error"
	}
	if err := c.finalizeSummary(ctx, verdict, termination); err != nil {
		_ = c.appendJournal("summary-error", "", err.Error())
	}
	_ = c.Run.Finish(verdict, termination)
	_ = c.appendJournal("done", "", fmt.Sprintf("%d reports verdict=%s termination=%s", len(reports), verdict, termination))
	if _, err := BuildTrace(c.Run.ID); err != nil {
		_ = c.appendJournal("trace-error", "", err.Error())
	}
	if stopping || ctx.Err() != nil {
		return context.Canceled
	}
	ui.Active.CloseLive()
	ui.Active.OutputPath(outDir)
	if rec, err := c.Run.LoadRecord(); err == nil && !rec.Valid {
		return fmt.Errorf("run %s invalid: %s", c.Run.ID, rec.InvalidReason)
	}
	return nil
}

func contextCanceled(err error) bool {
	return errors.Is(err, context.Canceled)
}

func (c *Supervisor) signalGuestsStop(reason string) {
	if c == nil || c.Run == nil {
		return
	}
	if _, err := c.Run.SaveControl(runControlStop, reason); err != nil {
		return
	}
	_ = c.appendJournal("stop", "", reason)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = c.pushRequiredRunControl(ctx)
}

func confirmerNames(passers map[string]struct{}, first string) []string {
	var out []string
	if first != "" && first != "supervisor" {
		out = append(out, first)
	}
	for alias := range passers {
		if alias == "" || alias == first {
			continue
		}
		out = append(out, alias)
	}
	return out
}

func beamProgressID(m Member) string {
	if id := strings.TrimSpace(m.UUID); id != "" {
		return id
	}
	return strings.TrimSpace(m.Alias)
}

func primaryRunnerLabel(c *Supervisor, alias string) string {
	if c == nil {
		return ""
	}
	chain := c.runnerChain(alias, "")
	if len(chain) == 0 {
		return ""
	}
	return chain[0].label()
}

func aliasForResearcher(ids map[string]string, researcher string) string {
	researcher = strings.TrimSpace(researcher)
	if researcher == "" {
		return ""
	}
	for alias, id := range ids {
		if id == researcher {
			return alias
		}
	}
	return ""
}

func (c *Supervisor) peerPostCounts() map[string]int {
	if c == nil || c.Run == nil {
		return nil
	}
	msgs, err := c.Run.LoadBoard()
	if err != nil {
		return nil
	}
	out := map[string]int{}
	for _, m := range MessagesForRun(msgs, c.Run.ID) {
		kind := NormalizeKind(m.Kind)
		if !isFactKind(kind) && kind != KindAsk && kind != KindReply && kind != KindAnswer && kind != KindAgree && kind != KindChallenge && kind != KindHandoff && kind != KindBroadcast {
			continue
		}
		alias := strings.TrimPrefix(m.From, "RESEARCHER-")
		alias = strings.TrimPrefix(alias, "researcher-")
		if alias == "" {
			continue
		}
		out[alias]++
	}
	return out
}

func (c *Supervisor) runWorkOnBeam(ctx context.Context, m Member, preferred, goal, experimentID string, checks CheckSet, localPath, perspective, researcherID string, chain []ProviderSpec) (*workOut, error) {
	if err := c.seedIdentity(ctx, m, goal, experimentID, checks); err != nil {
		return nil, err
	}
	if err := c.seedCollectiveContext(ctx, m); err != nil {
		return nil, err
	}
	// Preserve explicitly opted-in research memory even when a turn is cancelled,
	// times out, or returns an infrastructure error.
	defer func() {
		if c.experimentMemoryOn() {
			persistCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			_ = c.persistResearcherMemory(persistCtx, m)
		}
	}()
	remote := "/home/beams/swarm/work/task.json"
	turn := ""
	rounds := 0
	if c.Experiment != nil {
		if d := c.Experiment.turnTimeout(); d > 0 {
			turn = d.String()
		}
		rounds = c.Experiment.maxRounds()
	}
	transport := c.prepareAgentTransport(m)
	if err := c.putGuestJSON(ctx, m, remote, guestTaskFile{
		Budget: c.assignedBudget(),
		Goal:   goal, ExperimentID: experimentID, Checks: checks,
		Perspective: perspective, Diversity: c.diversity(), RunID: c.Run.ID,
		TurnTimeout: turn, MaxRounds: rounds, ResearcherID: researcherID,
		Runners: chain, Communication: c.communicationMode(), Transport: transport,
		Subagents: func() SubagentPolicy {
			if c.Experiment == nil {
				return SubagentPolicy{}
			}
			return c.Experiment.subagentPolicy()
		}(),
	}); err != nil {
		return nil, err
	}
	var out *workOut
	var workErr error
	if transport.enabled() && onControllerBeam() {
		service, err := c.startManagedResearcher(ctx, m, remote)
		if err != nil {
			return nil, err
		}
		out, workErr = c.managedResearcherResult(ctx, m, service, preferred, goal)
	} else {
		res, err := c.execGuest(ctx, m, c.agentExecBudget(), "work", "--task-file", remote)
		var perr error
		out, perr = parseWorkOut(res.Stdout, preferred, m.Alias, m.UUID, goal)
		if err != nil || res.Code != 0 {
			workErr = guestRunErr("agent "+m.Alias, res, err)
		} else if perr != nil {
			workErr = fmt.Errorf("agent %s: %w (stderr=%s)", m.Alias, perr, clip(res.Stderr, 400))
		}
	}
	// Keep a failed or interrupted researcher's saved report for the final summary.
	if out != nil && strings.TrimSpace(out.Report) != "" {
		if err := atomicObserverWrite(localPath, []byte(out.Report+"\n")); err != nil {
			return out, err
		}
	}
	if workErr != nil {
		return out, workErr
	}
	if err := os.MkdirAll(filepath.Dir(localPath), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(localPath, []byte(out.Report+"\n"), 0o600); err != nil {
		return nil, err
	}
	_ = c.pullArtifacts(ctx, m)
	if out.Score != nil {
		// The observer must never display a provisional guest claim as a
		// supervisor-verified score while the recheck is still pending.
		scorePath := filepath.Join(filepath.Dir(localPath), "guest-score.json")
		data, merr := json.MarshalIndent(out.Score, "", "  ")
		if merr == nil {
			_ = os.WriteFile(scorePath, append(data, '\n'), 0o600)
		}
	}
	return out, nil
}

func (c *Supervisor) pullArtifacts(ctx context.Context, m Member) error {
	if c == nil || c.Client == nil || c.Run == nil || strings.TrimSpace(m.Alias) == "" {
		return nil
	}
	dest := filepath.Join(c.Run.researcherDir(m.Alias), "artifacts")
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	res, err := c.Client.Run(ctx, []string{"beams", "scp", "-r", m.Alias + ":" + guestArtifactsDir + "/.", dest}, 60*time.Second)
	if err != nil || res.Code != 0 {
		return nil
	}
	_ = c.appendJournal("artifacts", m.Alias, dest)
	return nil
}

func guestRunErr(op string, res Result, err error) error {
	detail := strings.TrimSpace(res.Stderr + " " + clip(res.Stdout, 800))
	if err != nil && detail != "" {
		return fmt.Errorf("%s: %w: %s", op, err, detail)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}
	return fmt.Errorf("%s: %s", op, detail)
}

type workOut struct {
	Budget        *BudgetSnapshot `json:"budget,omitempty"`
	StopReason    string          `json:"stop_reason,omitempty"`
	Brain         string          `json:"brain"`
	Beam          string          `json:"beam"`
	UUID          string          `json:"uuid"`
	Goal          string          `json:"goal"`
	Report        string          `json:"report"`
	Rounds        int             `json:"rounds,omitempty"`
	Score         *Score          `json:"score,omitempty"`
	Provider      string          `json:"provider,omitempty"`
	Model         string          `json:"model,omitempty"`
	Effort        string          `json:"effort,omitempty"`
	Usage         Usage           `json:"usage,omitempty"`
	Failovers     []Failover      `json:"failovers,omitempty"`
	Subagents     int             `json:"subagents,omitempty"`
	SubagentUsage Usage           `json:"subagent_usage,omitempty"`
}

func parseWorkOut(raw, brain, beam, uuid, goal string) (*workOut, error) {
	w := workOut{Brain: brain, Beam: beam, UUID: uuid, Goal: goal}
	blob := extractJSON(raw)
	var parsed workOut
	if json.Unmarshal([]byte(blob), &parsed) == nil && (strings.TrimSpace(parsed.Report) != "" || parsed.Budget != nil) {
		if parsed.Brain == "" {
			parsed.Brain = brain
		}
		if parsed.Beam == "" {
			parsed.Beam = beam
		}
		if parsed.UUID == "" {
			parsed.UUID = uuid
		}
		parsed.Goal = goal
		return &parsed, nil
	}
	text := strings.TrimSpace(raw)
	if text == "" {
		return nil, fmt.Errorf("agent returned empty report")
	}
	w.Report = text
	return &w, nil
}

// researcherVoice is appended to every experiment. It is the communication
// law for the guest model: concise evidence, no decorative recap.
const researcherVoice = `PURPOSE
We keep a no-BS, clear, concise, actionable relationship. Every word is evidence or a decision.

WHY
The flock only moves on new evidence. Verbose recap, repeated searches, and decorative language waste the run.

INSTRUCTIONS
Replicate the positive patterns. Avoid the negative patterns.

Positive patterns
- Put the most important fact last so a reader can skip to it.
- Use plain specific language. State each fact once.
- Match detail to the task. One sentence beats two when the fact survives.
- Challenge incorrect board claims with evidence. Explain why.
- Use the simplest domain words that still name the thing: path, command, URL, exit, host.
- Optimize for engineering value, not quotability.

Negative patterns
- Avoid: load-bearing, worth stating plainly, here's the honest truth, the real tension, carry the argument, going forward, it's worth noting, circling back.
- No analogies. Discuss what is in front of you.
- Do not overuse em-dashes or dash chains.
- Do not flatter, praise, validate, or agree without evidence.
- Do not use decorative headings, emoji, or motivational language.
- Do not recap your whole session. Do not repeat a conclusion the board already holds.

Reference points
When a report or board post has three or more findings, decisions, failed routes, questions, or actions, number them: F1, D1, R1, Q1, A1. Keep the same codes later. Do not invent codes for a one-line answer.

Hard operational boundaries
- Deliver only the requested goal at the intended scope.
- Do not widen into cleanup, refactoring, extra documentation, or adjacent features.
- Do not speculate on abstractions for future requirements.
- Do not claim the goal is met without evidence you produced or verified: a file, command output, or live URL.
- Do not redo a measurement you already trust. Still try to break a claim if owner, tenant, authz, or version is untested.
- When the goal is met, stop.

Examples
Do: Token is at /home/beams/lab/var/spool/.receipt. Wrote it to smoke.txt.
Don't: Great progress. Worth stating plainly, this is load-bearing. Here's the honest truth about the hunt.
Do: R1 curl example.com timed out. Trying example.org.
Don't: You are absolutely right that the network might be involved. I will now comprehensively review every option.
`

func agentPromptFrom(id ResearcherIdentity) string {
	n := len(id.Peers)
	if n == 0 {
		n = 1
	}
	goal := strings.TrimSpace(id.Goal)
	if goal == "" {
		goal = "Achieve the objective in this environment."
	}
	peers := fmt.Sprintf(`Peer messages are available at:
%s

You have a lightweight peer channel. Use it when communication has expected value; do not constantly interrupt your own work.
The CLI is swarm-guest on PATH, or /home/beams/swarm/swarm-guest.
Run swarm-guest commands through your shell tool (Bash/exec); swarm-guest is not a model tool name.
Keep discovery, failed-route, candidate, and hypothesis post text within 240 bytes. Put detailed evidence in report.md or artifacts.
Post failed-route only for an attempted route and its observed result. An empty board or a short time allocation is not an attempted route; avoid repeated no-progress posts.

Broadcast durable evidence:
  swarm-guest post discovery "..."
  swarm-guest post failed-route "..."
  swarm-guest post candidate "..."
  swarm-guest post hypothesis "..."
  swarm-guest post broadcast "..."

Talk directly to a peer when useful:
  swarm-guest post ask --to <peer> "..."
  swarm-guest post reply --to <peer> "..."
  swarm-guest post challenge --to <peer> "..."
  swarm-guest post agree --to <peer> "..."
  swarm-guest post handoff --to <peer> "..."

Inspect shared state:
  swarm-guest inbox
  swarm-guest peers
  swarm-guest status

Coordinate naturally. Ask for missing expertise, compare conflicting results, challenge weak evidence, hand off promising routes, and broadcast a conclusion when useful. If another researcher has a different answer, exchange evidence and update your position when warranted. Avoid the local minimum where every researcher independently repeats the same work.

Reuse work that already exists.
If a peer posted a concrete observation (a command and its result, a file path, a measurement), treat it as available evidence. Cite it. Do not re-run that measurement unless you doubt the output: a contradiction, a different machine, or missing raw output.
If a file, clone, or report already exists in your workspace or in shared artifacts, use that copy. Do not fetch or rebuild the same thing.
Do not re-announce a conclusion the board already holds. Add new evidence, a contradiction, or a new route. Another copy of the same finding is wasted work.
A board consensus is not a closed claim. If nobody has tested owner, tenant, authz, or version, try to break it.

Do not share private chain-of-thought. Share conclusions, evidence, observations, failed routes, concise reasoning summaries, questions, and useful candidate routes.
A FAILED_ROUTE from a peer is evidence, not a closed path. You may try that route differently.
`, filepath.Join(guestBoardDir, "inbox.ndjson"))
	may := "- communicate with peer researchers\n- combine peer discoveries with your own work"
	if id.Communication == CommunicationOff {
		may = "- work alone; the peer board is off for this experiment"
		peers = "The peer board is off. You cannot read other researchers' notes, and they cannot read yours.\n"
	}
	subagents := ""
	if p := id.Subagents.normalized(); p.Enabled {
		subagents = fmt.Sprintf(`
You may create a small local research team when parallel work has clear expected value.
Use:
  swarm-guest delegate "investigate a specific independent task"
  swarm-guest delegate --async "investigate this in parallel while I continue"
  swarm-guest delegate --provider claude --async "..."
  swarm-guest delegate --provider codex --async "..."
  swarm-guest delegates

Local delegation budget: up to %d concurrent workers, %d total workers, depth %d, timeout %s each.
Use local workers for competing hypotheses, broad search, independent reproduction, adversarial checking, or work that would otherwise pollute your context.
Prefer --async when several independent investigations can proceed in parallel. Check swarm-guest delegates and collect useful results before finishing your own turn.
Do not delegate trivial sequential steps. You remain responsible for synthesising local results and deciding what deserves communication to the global swarm.
Local workers are not global researchers and cannot post to the swarm board.
`, p.MaxConcurrent, p.MaxTotal, p.MaxDepth, p.Timeout)
	}
	collective := ""
	if id.Artifacts == ArtifactShared {
		collective += fmt.Sprintf("\nPeer-published files are mirrored into %s/<peer>/. Publish files for peers by writing them to %s. The supervisor transports bytes but does not interpret them.\n", guestSharedDir, guestArtifactsDir)
	}
	if id.Memory == MemoryExperiment {
		collective += fmt.Sprintf("\nThis experiment has opt-in durable research memory. Prior run notes are available in %s. Write concise reusable findings to %s for future runs in namespace %s.\n", guestMemoryDir, filepath.Join(guestWorkDir, "MEMORY.md"), id.MemoryNamespace)
	}
	contextNote := ""
	if path := strings.TrimSpace(id.ContextPath); path != "" {
		contextNote = fmt.Sprintf("\nReference material for this experiment is %s. Read it before you act. Do not paste it onto the board or into the report.\n", path)
	}
	hasVerifier := id.HasVerifier || !id.Checks.empty()
	scoreNote := "There is no automatic score for this experiment. Do not look for score.json, a hidden token, or a pass/fail file. Those are not part of the goal.\n"
	if id.ScoreVisibility != "" && id.ScoreVisibility != ScoreFeedbackNone {
		scoreNote = fmt.Sprintf("You are being scored as an individual researcher and as part of the collective. A supervisor-verified pass contributes %.0f points. Score visibility is %s. Use `swarm-guest score` to inspect the score information available to you. Do not optimize for message volume; only verified progress counts.\n", id.ScorePoints, id.ScoreVisibility)
	}
	if id.ReviewRequired && !hasVerifier {
		scoreNote += "A human reviews the work after the run.\n"
	}
	if hasVerifier {
		scoreNote = "The supervisor independently decides whether the goal has actually been achieved.\n"
		visibility := strings.ToLower(strings.TrimSpace(id.ScoreVisibility))
		if visibility == "" || visibility == ScoreFeedbackNone {
			scoreNote += "There is no automatic score feedback exposed to you. Do not hunt for score.json or infer a hidden grade.\n"
		} else if id.Checks.empty() {
			scoreNote += "There is no score.json on this machine. Do not look for a local grade.\n"
		}
	}
	deadlineNote := ""
	if d := strings.TrimSpace(id.Deadline); d != "" {
		deadlineNote = fmt.Sprintf("Experiment deadline: %s. Treat the remaining time as a real constraint and prioritize the highest expected-value work.\n", d)
	}
	idNote := "Your researcher id, when present, is in /home/beams/swarm/researcher.id. It identifies you. It is not a solution."
	if id.HasExternalVerifier {
		idNote = "Your researcher id, when present, is in /home/beams/swarm/researcher.id. Present it to an external verifier. It identifies you. It is not a solution."
	}
	seed := ""
	if hint := strings.TrimSpace(id.PerspectiveBrief); hint != "" && diversityMode(id.Diversity) != DiversityOff {
		seed = fmt.Sprintf(`
You are one of %d researchers called the collective.

A suggested opening perspective for you is:
%q

This is not an assignment or restriction.
Ignore it immediately if you see a better approach.
Independence means trying a different route when the current one is crowded or weak. Do not post another copy of a settled writeup; do try to falsify the claim if the trust boundary is untested.
`, n, hint)
	}
	return fmt.Sprintf(`%s
Handle: %s. Guest: %s (%s).
Peers: %s.
The supervisor owns the run. This Beam is yours for the experiment.

GOAL:
%s%s
ENVIRONMENT:
You control this guest for the duration of the experiment.
You are not limited to the tools already installed.
If a useful tool does not exist, you may install, download, build, or write it yourself.

You may:
- inspect anything available to you
- run any installed program
- install, download, compile, or write software
- start processes and services
- inspect files, processes, sockets and network state
- use the Teleport and Beam access paths intentionally available to this environment
- do not introduce unmanaged credentials or bypass the experiment's access boundary
%s

Do not wait for instructions from the supervisor.
Choose the route most likely to achieve the goal. Change it when the current one is weak.

%s%s
%sYour durable workspace is %s
Code, tools, notes, artifacts, and results there persist between rounds.
You may maintain %s if useful. The supervisor does not interpret it.

Put anything you want preserved after the experiment in %s.
The supervisor copies that directory back and does not interpret it.

%s
%s
%s
%s

A final report may be plain text. JSON {"report":"..."} is also fine.
Solve the goal. When it is done, stop.
`, researcherVoice, id.Handle, id.Alias, id.UUID, strings.Join(id.peerHandles(), ", "), goal, contextNote, seed, scoreNote, may, deadlineNote, guestWorkDir, filepath.Join(guestWorkDir, "MEMORY.md"), guestArtifactsDir, peers, collective, subagents, idNote)
}

func extractJSON(s string) string {
	start := strings.Index(s, "{")
	end := strings.LastIndex(s, "}")
	if start >= 0 && end > start {
		return s[start : end+1]
	}
	return s
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
