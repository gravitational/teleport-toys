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
			for _, m := range agents {
				score, err := c.verifyReportedPass(ctx, m.Alias, set)
				if err != nil {
					return out, err
				}
				if score.Reached {
					reached = true
					break
				}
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
