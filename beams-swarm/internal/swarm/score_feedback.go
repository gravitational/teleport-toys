package swarm

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var guestScoreboardPath = "/home/beams/swarm/run/scoreboard.json"

type Scoreboard struct {
	RunID       string             `json:"run_id"`
	Visibility  string             `json:"visibility"`
	Collective  float64            `json:"collective"`
	Researchers map[string]float64 `json:"researchers,omitempty"`
	Updated     string             `json:"updated"`
	Basis       string             `json:"basis,omitempty"`
}

// buildScoreboard accepts only current run members. Point totals describe
// distinct verified guest passes, not effort, message volume or attribution.
func buildScoreboard(runID, visibility string, points float64, members []Member, passers map[string]struct{}, recipient string) (Scoreboard, error) {
	board := Scoreboard{RunID: runID, Visibility: visibility, Updated: time.Now().UTC().Format(time.RFC3339), Basis: "verified_guest_passes"}
	if points < 0 || math.IsNaN(points) || math.IsInf(points, 0) {
		return board, fmt.Errorf("score points must be finite and nonnegative")
	}
	scores := map[string]float64{}
	for _, m := range members {
		if _, exists := scores[m.Alias]; exists {
			continue
		}
		scores[m.Alias] = 0
		if _, passed := passers[m.Alias]; passed {
			scores[m.Alias] = points
			board.Collective += points
		}
	}
	if math.IsInf(board.Collective, 0) {
		return board, fmt.Errorf("collective score overflow")
	}
	switch visibility {
	case ScoreFeedbackCollective:
	case ScoreFeedbackPublic:
		board.Researchers = scores
	case ScoreFeedbackPrivate:
		if _, ok := scores[recipient]; !ok {
			return board, fmt.Errorf("score recipient is not a current researcher")
		}
		board.Researchers = map[string]float64{recipient: scores[recipient]}
	default:
		return board, fmt.Errorf("unknown score visibility %q", visibility)
	}
	return board, nil
}

func (c *Supervisor) publishScoreboard(ctx context.Context, passers map[string]struct{}) {
	if c == nil || c.Run == nil || c.Experiment == nil || c.Experiment.scoreVisibility() == ScoreFeedbackNone {
		return
	}
	points := c.Experiment.passPoints()
	visibility := c.Experiment.scoreVisibility()
	for _, m := range c.agents() {
		board, err := buildScoreboard(c.Run.ID, visibility, points, c.agents(), passers, m.Alias)
		if err != nil {
			_ = c.appendJournal("scoreboard-error", m.Alias, err.Error())
			continue
		}
		data, err := json.MarshalIndent(board, "", "  ")
		if err != nil {
			continue
		}
		local := filepath.Join(c.Run.Dir, "scoreboard-"+sanitizeHandle(m.Alias)+".json")
		if os.WriteFile(local, append(data, '\n'), 0o600) != nil {
			continue
		}
		_, _ = c.Client.Run(ctx, []string{"beams", "exec", m.Alias, "--", "mkdir", "-p", filepath.Dir(guestScoreboardPath)}, 15*time.Second)
		_, _ = c.Client.Run(ctx, []string{"beams", "scp", local, m.Alias + ":" + guestScoreboardPath}, 15*time.Second)
	}
}

func guestScore() error {
	data, err := os.ReadFile(guestScoreboardPath)
	if err != nil {
		if os.IsNotExist(err) {
			fmt.Println("no automatic score")
			return nil
		}
		return err
	}
	var b Scoreboard
	if err := json.Unmarshal(data, &b); err != nil {
		return err
	}
	println("collective", b.Collective)
	for name, score := range b.Researchers {
		println(strings.TrimSpace(name), score)
	}
	return nil
}
