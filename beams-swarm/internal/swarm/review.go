package swarm

import (
	"fmt"
	"strings"
	"time"
)

// ReviewAcknowledgement records human review independently of verifier results.
type ReviewAcknowledgement struct {
	By string `json:"by"`
	At string `json:"at"`
}

func (rc *RunContext) acknowledgeReview(actor string) error {
	actor = strings.TrimSpace(actor)
	if actor == "" {
		return fmt.Errorf("reviewer identity required")
	}
	changed := false
	err := rc.PatchRecord(func(rec *RunRecord) error {
		_, review := judgingOf(rec.Experiment)
		outcome := runOutcome(outcomeInput{rec: *rec, review: review})
		if outcome.Key == "reviewed" {
			return nil // Retried clicks preserve the first acknowledgement.
		}
		if outcome.Key != "review" {
			return fmt.Errorf("only a completed swarm needing review can be marked reviewed")
		}
		rec.Reviewed = &ReviewAcknowledgement{By: actor, At: time.Now().UTC().Format(time.RFC3339Nano)}
		changed = true
		return nil
	})
	if err == nil && changed {
		err = rc.AppendJournal("operator", "", actor+" marked the swarm reviewed from the dashboard")
	}
	return err
}
