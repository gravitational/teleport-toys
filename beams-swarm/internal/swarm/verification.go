package swarm

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// verifyReportedPass rechecks a guest's claimed success using the supervisor's
// recorded check definitions. It never executes the guest runtime to grade it.
// Remote state is still guest-controlled; external checks are the stronger
// boundary when researchers can tamper with their entire machine.
func (c *Supervisor) verifyReportedPass(ctx context.Context, alias string) (Score, error) {
	score := Score{Beam: alias, Verdict: VerdictFail, Source: "supervisor"}
	if c == nil || c.Experiment == nil {
		return score, fmt.Errorf("verification requires an experiment")
	}
	set := c.Experiment.guestChecks()
	if len(set.Checks) == 0 {
		score.Evidence = "no guest checks configured"
		return score, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	passed := 0
	var evidence []string
	for i, check := range set.Checks {
		if err := ctx.Err(); err != nil {
			return score, fmt.Errorf("verification interrupted: %w", err)
		}
		out, ok, status, err := c.evalGuestCheck(ctx, alias, check)
		if err != nil {
			return score, fmt.Errorf("verification check %d: %w", i+1, err)
		}
		if err := ctx.Err(); err != nil {
			return score, fmt.Errorf("verification interrupted: %w", err)
		}
		if checkPassed(check, out, ok, status) {
			passed++
			evidence = append(evidence, fmt.Sprintf("%s %d", check.Type, i+1))
		}
		if set.Mode == "any" && passed > 0 {
			break
		}
	}
	switch set.Mode {
	case "all":
		score.Reached = passed == len(set.Checks)
	case "at_least":
		score.Reached = passed >= max(set.Need, 1)
	default:
		score.Reached = passed > 0
	}
	score.Evidence = fmt.Sprintf("supervisor recheck: %d/%d checks passed", passed, len(set.Checks))
	if score.Reached {
		score.Verdict = VerdictPass
		score.Evidence += "; " + strings.Join(evidence, ", ")
	}
	return score, nil
}
