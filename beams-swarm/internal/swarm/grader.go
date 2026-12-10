package swarm

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// EvaluateGraders computes auxiliary objective scores. These scores are
// descriptive and never override the primary verifier verdict.
func (c *Supervisor) EvaluateGraders(ctx context.Context) (map[string]float64, error) {
	out := map[string]float64{}
	if c == nil || c.Experiment == nil {
		return out, nil
	}
	for _, g := range c.Experiment.Graders {
		id := strings.TrimSpace(g.ID)
		v := Verifier{Scope: g.Scope, Mode: g.Mode, Required: g.Required, Checks: g.Checks}
		set := CheckSet{Checks: append([]Check(nil), g.Checks...), Mode: v.mode(), Need: v.need()}
		if len(set.Checks) == 0 {
			out[id] = 0
			continue
		}
		scope := v.scope()
		var reached bool
		switch scope {
		case "guest":
			agents := c.agents()
			if len(agents) == 0 {
				return out, fmt.Errorf("grader %s needs a researcher beam", id)
			}
			passed := 0
			for _, check := range set.Checks {
				text, ok, status, err := c.evalGuestCheck(ctx, agents[0].Alias, check)
				if err != nil {
					return out, err
				}
				if checkPassed(check, text, ok, status) {
					passed++
				}
			}
			switch set.Mode {
			case "all":
				reached = passed == len(set.Checks)
			case "at_least":
				reached = passed >= set.Need
			default:
				reached = passed > 0
			}
		default:
			gctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			res := runChecks(gctx, "", set)
			cancel()
			reached = res.Reached
		}
		if reached {
			out[id] = 1
		} else {
			out[id] = 0
		}
	}
	return out, nil
}
