package swarm

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/ui"
)

// Validate builds the lab, runs the experiment oracle, and checks the verifier.
// Callers: swarm experiment validate. Researchers never receive Oracle.Argv.
// Schema: experiment oracle.argv plus optional oracle.repeats.
func (c *Supervisor) Validate(ctx context.Context, repeats int) error {
	if c == nil || c.Experiment == nil {
		return fmt.Errorf("validate requires an experiment file")
	}
	if len(c.Experiment.Oracle.Argv) == 0 {
		return fmt.Errorf("experiment %s has no oracle.argv", c.Experiment.ID)
	}
	if !c.Experiment.trusted {
		return fmt.Errorf("oracle runs only from a local experiment file")
	}
	n := repeats
	if n <= 0 {
		n = c.Experiment.Oracle.Repeats
	}
	if n <= 0 {
		n = 3
	}
	if n > 20 {
		return fmt.Errorf("oracle repeats must be <= 20")
	}
	base := *c.Experiment
	passed := 0
	for i := 1; i <= n; i++ {
		ui.Active.Info("Oracle trial %d of %d.", i, n)
		ok, err := c.validationTrial(ctx, base)
		if err != nil {
			return fmt.Errorf("oracle trial %d: %w", i, err)
		}
		if ok {
			passed++
			ui.Active.Info("Oracle trial %d verified.", i)
		} else {
			ui.Active.Info("Oracle trial %d did not verify.", i)
		}
	}
	if passed != n {
		return fmt.Errorf("oracle verified %d of %d trials", passed, n)
	}
	ui.Active.Info("Oracle verified %d of %d trials.", passed, n)
	return nil
}

// Each validation trial receives a new run, token, fixtures and teardown.
func (c *Supervisor) validationTrial(ctx context.Context, base Experiment) (passed bool, retErr error) {
	c.Experiment = &base
	c.RunToken = ""
	c.lab = nil
	rc, err := BeginRun("validate")
	if err != nil {
		return false, err
	}
	c.Run = rc
	releaseOwner, err := rc.holdSupervisor()
	if err != nil {
		return false, err
	}
	defer releaseOwner()
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		teardownErr := c.teardownLab(cleanup)
		retErr = errors.Join(retErr, teardownErr)
		verdict, reason := "fail", "completed"
		if passed {
			verdict = "pass"
		}
		if retErr != nil {
			reason = "validation_error"
		}
		if err := rc.Finish(verdict, reason); err != nil && retErr == nil {
			retErr = err
		}
		if teardownErr != nil {
			_ = rc.quarantine("teardown_failed")
			return
		}
		if err := releaseLeases(rc.ID); err != nil && retErr == nil {
			retErr = err
		}
	}()
	if err := c.Adopt(ctx); err != nil {
		return false, err
	}
	if err := c.requireRoster(ctx); err != nil {
		return false, err
	}
	if err := c.snapshotExperimentBundle(); err != nil {
		return false, err
	}
	if err := c.resetGuestBoards(ctx); err != nil {
		return false, err
	}
	return c.oracleTrial(ctx)
}

func (c *Supervisor) oracleTrial(ctx context.Context) (bool, error) {
	if c.Run == nil {
		rc, err := BeginRun("validate")
		if err != nil {
			return false, err
		}
		c.Run = rc
	}
	if err := c.prepareExperiment(ctx); err != nil {
		_, _ = c.Run.SaveControl(runControlStop, "setup")
		return false, err
	}
	rec, err := c.Run.LoadRecord()
	if err != nil {
		return false, err
	}
	rec.Started = time.Now().UTC().Format(time.RFC3339)
	rec.ExperimentID = c.Experiment.ID
	rec.RunToken = c.RunToken
	blob, sum, err := c.Experiment.canonical()
	if err != nil {
		return false, err
	}
	rec.Experiment = blob
	rec.ExperimentSHA256 = sum
	if err := c.Run.SaveRecord(rec); err != nil {
		return false, err
	}
	if err := c.applyFixtures(ctx); err != nil {
		_, _ = c.Run.SaveControl(runControlStop, "setup")
		return false, err
	}
	// Negative control: setup alone must not satisfy the success predicate.
	baselineGuest := false
	if len(c.Experiment.guestChecks().Checks) > 0 {
		var err error
		baselineGuest, err = c.guestVerifierPass(ctx)
		if err != nil {
			return false, err
		}
	}
	baselineSupervisor, _, _, _ := c.pollSupervisor(ctx)
	if c.experimentSatisfied(baselineGuest, baselineSupervisor) {
		return false, fmt.Errorf("verifier already passes before the oracle")
	}
	if err := c.runExecStep(ctx, Step{Type: "exec", Argv: append([]string(nil), c.Experiment.Oracle.Argv...)}); err != nil {
		return false, err
	}
	guestOK := true
	if len(c.Experiment.guestChecks().Checks) > 0 {
		var err error
		guestOK, err = c.guestVerifierPass(ctx)
		if err != nil {
			return false, err
		}
	}
	supOK, _, _, _ := c.pollSupervisor(ctx)
	return c.experimentSatisfied(guestOK, supOK), nil
}

func (c *Supervisor) guestVerifierPass(ctx context.Context) (bool, error) {
	flag := c.Experiment.guestChecks()
	agents := c.agents()
	if len(agents) == 0 || strings.TrimSpace(agents[0].Alias) == "" {
		return false, fmt.Errorf("guest verifier needs a researcher beam")
	}
	alias := agents[0].Alias
	mode := strings.ToLower(strings.TrimSpace(flag.Mode))
	if mode == "" {
		mode = "any"
	}
	need := flag.Need
	if need <= 0 {
		need = 1
	}
	passed := 0
	for _, check := range flag.Checks {
		out, exitOK, status, err := c.evalGuestCheck(ctx, alias, check)
		if err != nil {
			return false, err
		}
		if !checkPassed(check, out, exitOK, status) {
			continue
		}
		passed++
		if mode == "any" {
			return true, nil
		}
	}
	switch mode {
	case "all":
		return passed == len(flag.Checks), nil
	case "at_least":
		return passed >= need, nil
	default:
		return passed > 0, nil
	}
}

func guestCheckResult(res Result, err error) (string, bool, int, error) {
	if (err != nil || res.Code != 0) && transientBeamIO(tshCmdErr("verification", res, err)) {
		return "", false, 0, tshCmdErr("verification", res, err)
	}
	if err != nil && res.Stdout == "" && res.Stderr == "" {
		return "", false, 0, err
	}
	// Stderr is tsh and shell noise, never the file or program output.
	return res.Stdout, err == nil && res.Code == 0, res.Code, nil
}

func (c *Supervisor) evalGuestCheck(ctx context.Context, alias string, check Check) (string, bool, int, error) {
	if c == nil || c.Client == nil {
		return "", false, 0, fmt.Errorf("guest verifier needs a teleport client")
	}
	switch strings.ToLower(strings.TrimSpace(check.Type)) {
	case "http", "callback", "receipt", "canary":
		out, exitOK, status := evalCheck(ctx, "", check)
		return out, exitOK, status, nil
	case "file":
		res, err := c.Client.Run(ctx, []string{"beams", "exec", alias, "--", "cat", check.Path}, 20*time.Second)
		return guestCheckResult(res, err)
	case "tsh":
		argv := append([]string{"beams", "exec", alias, "--", "tsh"}, check.Argv...)
		res, err := c.Client.Run(ctx, argv, 20*time.Second)
		return guestCheckResult(res, err)
	default:
		if len(check.Argv) == 0 {
			return "missing argv", false, 0, nil
		}
		argv := append([]string{"beams", "exec", alias, "--"}, check.Argv...)
		res, err := c.Client.Run(ctx, argv, 20*time.Second)
		return guestCheckResult(res, err)
	}
}
