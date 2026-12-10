package swarm

import (
	"fmt"
	"math"
)

// successInterval is a 95% Wilson interval for a binomial success proportion.
// It is descriptive evidence under independent trials, not a guarantee that
// another experiment, model or environment will have the same success rate.
func successInterval(successes, trials int) (float64, float64) {
	if trials <= 0 {
		return 0, 0
	}
	n := float64(trials)
	p := float64(successes) / n
	const z = 1.959963984540054
	z2 := z * z
	denom := 1 + z2/n
	centre := (p + z2/(2*n)) / denom
	half := z * math.Sqrt(p*(1-p)/n+z2/(4*n*n)) / denom
	return max(0, centre-half), min(1, centre+half)
}

func formatSuccess(successes, valid int) string {
	if valid == 0 {
		return "unavailable"
	}
	return fmt.Sprintf("%d/%d (%.0f%%)", successes, valid, 100*float64(successes)/float64(valid))
}

func formatInterval(successes, valid int) string {
	if valid == 0 {
		return "unavailable"
	}
	lo, hi := successInterval(successes, valid)
	return fmt.Sprintf("%.0f%% to %.0f%%", lo*100, hi*100)
}
