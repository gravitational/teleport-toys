package swarm

import (
	"fmt"
	"strings"
)

const (
	VerdictPass = "pass"
	VerdictFail = "fail"
)

// Score is the verifier's grade for one researcher. The researcher's prose
// is not an input.
type Score struct {
	Beam     string `json:"beam"`
	Reached  bool   `json:"reached"`
	Verdict  string `json:"verdict"`
	Evidence string `json:"evidence,omitempty"`
	Source   string `json:"source,omitempty"`
}

func (s Score) String() string {
	return fmt.Sprintf("%s reached=%v", s.Verdict, s.Reached)
}

func scoreFromChecks(beam string, res checkResult) Score {
	s := Score{
		Beam:     beam,
		Reached:  res.Reached,
		Evidence: clip(strings.TrimSpace(res.Evidence), 240),
	}
	if s.Reached {
		s.Verdict = VerdictPass
	} else {
		s.Verdict = VerdictFail
	}
	return s
}
