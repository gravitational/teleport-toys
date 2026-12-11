package swarm

import (
	"encoding/json"
	"strings"
)

// Orchestrate journals a "stage" event as it moves through these steps, so
// the observer can say what an unfinished run is doing.
const (
	stagePreparing   = "preparing"
	stageInstalling  = "installing"
	stageSettingUp   = "setting_up"
	stageResearching = "researching"
	stageCollecting  = "collecting"
	stageCleaningUp  = "cleaning_up"
)

var runStages = []struct{ key, label string }{
	{stagePreparing, "Preparing Beams"},
	{stageInstalling, "Installing the runtime"},
	{stageSettingUp, "Setting up the experiment"},
	{stageResearching, "Researching"},
	{stageCollecting, "Collecting results"},
	{stageCleaningUp, "Cleaning up"},
}

// StageView is the step an unfinished run is on.
type StageView struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Since string `json:"since,omitempty"`
	Step  int    `json:"step"`
	Steps int    `json:"steps"`
}

// OutcomeView is the one answer the observer gives for a run: what happened,
// why, and what an operator can do about it. Actions lists the run controls
// that apply (stop, hold, resume, review).
type OutcomeView struct {
	Key     string   `json:"key"`
	Label   string   `json:"label"`
	Tone    string   `json:"tone"`
	Detail  string   `json:"detail"`
	Next    string   `json:"next,omitempty"`
	Actions []string `json:"actions,omitempty"`
	// Cleanup is set while swarm is cleaning up after a run whose swarm
	// process exited, and after that cleanup has finished.
	Cleanup *CleanupState `json:"cleanup,omitempty"`
}

// runStage reads the latest stage event. Runs recorded before stages were
// journaled fall back to whether researchers ever started.
func runStage(journal []JournalEvent, started string) StageView {
	key, since := "", ""
	researching := ""
	for _, ev := range journal {
		switch ev.Kind {
		case "stage":
			key, since = strings.TrimSpace(ev.Text), ev.UTC
		case "start", "researcher-start", "researcher_started":
			if researching == "" {
				researching = ev.UTC
			}
		}
	}
	if key == "" {
		key, since = stagePreparing, started
		if researching != "" {
			key, since = stageResearching, researching
		}
	}
	for i, s := range runStages {
		if s.key == key {
			return StageView{Key: key, Label: s.label, Since: since, Step: i + 1, Steps: len(runStages)}
		}
	}
	return StageView{Key: key, Label: key, Since: since, Steps: len(runStages)}
}

// runFailure is the error that ended the run, if Orchestrate journaled one.
func runFailure(journal []JournalEvent) string {
	text := ""
	for _, ev := range journal {
		if ev.Kind == "run-error" {
			text = ev.Text
		}
	}
	text = strings.TrimSpace(Scrub(text))
	if len(text) > 2000 {
		text = text[:2000] + "..."
	}
	return text
}

// outcomeInput is everything runOutcome needs; it reads no files.
type outcomeInput struct {
	rec      RunRecord
	state    string // view state: running, hold, stopped, quarantined, orphaned, finished
	stage    string
	checks   bool // the experiment has automatic verifier checks
	review   bool // the experiment requires human review
	failure  string
	verifier string // the researcher whose result passed first, when known
}

func runOutcome(in outcomeInput) OutcomeView {
	rec := in.rec
	if rec.Quarantined {
		return withCleanupRetry(OutcomeView{
			Key:     "cleaning_up",
			Label:   "Cleaning up",
			Tone:    "warning",
			Detail:  quarantineDetail(rec.InvalidReason) + " Swarm is stopping any researchers still running and removing the experiment's network rules, then it releases the Beams.",
			Cleanup: rec.Cleanup,
		})
	}
	if runOpen(rec) {
		switch in.state {
		case "orphaned":
			return withCleanupRetry(OutcomeView{
				Key:     "supervisor_lost",
				Label:   "Supervisor lost",
				Tone:    "danger",
				Detail:  "The supervisor process for this swarm exited before the swarm finished. Swarm is stopping its researchers and will record the swarm as ended, then it releases the Beams.",
				Cleanup: rec.Cleanup,
			})
		case "hold":
			return OutcomeView{
				Key:     "held",
				Label:   "Held",
				Tone:    "warning",
				Detail:  "Researchers pause at the end of their current turn. The deadline keeps counting.",
				Next:    "Resume the swarm to let researchers continue, or stop it.",
				Actions: []string{"resume", "stop"},
			}
		case "stopped":
			return OutcomeView{
				Key:    "stopping",
				Label:  "Stopping",
				Tone:   "warning",
				Detail: "Swarm is stopping the researchers, removing the experiment setup and releasing the Beams.",
			}
		}
		switch in.stage {
		case stageResearching:
			return OutcomeView{
				Key:     "running",
				Label:   "Running",
				Tone:    "info",
				Detail:  "Researchers are working toward the goal and posting to the board.",
				Actions: []string{"hold", "stop"},
			}
		case stageCollecting, stageCleaningUp:
			return OutcomeView{
				Key:    "finishing",
				Label:  "Finishing",
				Tone:   "info",
				Detail: "Researchers have stopped. Swarm is collecting reports and releasing the Beams.",
			}
		}
		return OutcomeView{
			Key:     "starting",
			Label:   "Starting",
			Tone:    "info",
			Detail:  "Swarm is preparing the Beams. Researchers start once the runtime and experiment setup are in place.",
			Actions: []string{"stop"},
		}
	}
	if reason := strings.TrimSpace(rec.InvalidReason); reason == "termination_unconfirmed" || reason == "teardown_failed" {
		detail := quarantineDetail(reason)
		if rec.Cleanup != nil && rec.Cleanup.Finished != "" {
			detail += " Swarm finished cleaning up afterwards and released the Beams."
		}
		return OutcomeView{Key: "invalid", Label: "Not valid", Tone: "warning", Detail: detail, Next: "Launch the experiment again for a valid result.", Cleanup: rec.Cleanup}
	}
	switch strings.TrimSpace(rec.TerminationReason) {
	case "incomplete":
		detail := "The swarm ended during setup, before any researcher reported. No reason was recorded; check the terminal or launch log where it was launched."
		if in.failure != "" {
			detail = "The swarm ended during setup, before any researcher reported."
		}
		return OutcomeView{Key: "failed_to_start", Label: "Failed to start", Tone: "danger", Detail: detail, Next: "Fix the problem, then launch the experiment again."}
	case "operator_stop":
		return OutcomeView{Key: "stopped", Label: "Stopped", Tone: "neutral", Detail: "An operator stopped the swarm before it finished. Partial reports are kept."}
	case "cancelled":
		return OutcomeView{Key: "interrupted", Label: "Interrupted", Tone: "warning", Detail: "The supervisor process was interrupted, for example with Ctrl-C, before the swarm finished. Partial reports are kept."}
	case "supervisor_lost":
		return OutcomeView{Key: "supervisor_lost", Label: "Supervisor lost", Tone: "danger", Detail: "The supervisor process exited before the swarm finished. Swarm stopped its researchers afterwards and released the Beams. Partial reports are kept.", Next: "Launch the experiment again.", Cleanup: rec.Cleanup}
	case "broker_failure":
		return OutcomeView{Key: "broker_failure", Label: "Messages failed", Tone: "danger", Detail: "Board messages between researchers stopped being delivered, so this result is not valid.", Next: "Launch the experiment again."}
	case "researcher_error":
		return OutcomeView{Key: "researcher_error", Label: "Researchers failed", Tone: "danger", Detail: "No researcher returned a result, so this result is not valid.", Next: "Check the researcher logs, then launch the experiment again."}
	case "verification_error":
		return OutcomeView{Key: "check_error", Label: "Check failed to run", Tone: "danger", Detail: "The verifier could not check a reported result, so the outcome is unknown.", Next: "Check the experiment's verifier, then launch it again."}
	case "halt":
		return OutcomeView{Key: "halted", Label: "Halted", Tone: "warning", Detail: "The supervisor halted the swarm early because it could not continue safely."}
	}
	deadline := strings.TrimSpace(rec.TerminationReason) == "deadline"
	switch {
	case strings.EqualFold(rec.Verdict, VerdictPass):
		detail := "The verifier confirmed the goal."
		if in.verifier != "" {
			detail = "The verifier confirmed the goal. First confirmed result from " + in.verifier + "."
		}
		return OutcomeView{Key: "passed", Label: "Passed", Tone: "success", Detail: detail, Next: "Read the reports and evidence."}
	case strings.EqualFold(rec.Verdict, VerdictFail):
		return OutcomeView{Key: "failed", Label: "Failed", Tone: "danger", Detail: "The verifier checked the reported result and it did not meet the goal.", Next: "Read the reports to see where researchers went wrong."}
	case strings.EqualFold(rec.Verdict, "review_required") || in.review:
		detail := "This experiment has no automatic pass. Read the reports and evidence to judge the result."
		if deadline {
			detail = "The deadline passed. This experiment has no automatic pass, so read the reports and evidence to judge the result."
		}
		if rec.Reviewed != nil {
			return OutcomeView{Key: "reviewed", Label: "Reviewed", Tone: "success", Detail: "Review acknowledged by " + Scrub(rec.Reviewed.By) + " at " + rec.Reviewed.At + "."}
		}
		return OutcomeView{Key: "review", Label: "Needs review", Tone: "warning", Detail: detail, Next: "Read the reports and evidence, then mark this swarm reviewed.", Actions: []string{"review"}}
	case in.checks:
		detail := "Researchers finished without a result the verifier could confirm."
		if deadline {
			detail = "The deadline passed before the verifier confirmed the goal."
		}
		return OutcomeView{Key: "not_reached", Label: "Goal not reached", Tone: "danger", Detail: detail, Next: "Read the reports, then adjust the experiment or launch it again."}
	}
	return OutcomeView{Key: "finished", Label: "Finished", Tone: "neutral", Detail: "No automatic check is configured for this experiment, so swarm records no verdict.", Next: "Read the reports and evidence."}
}

// withCleanupRetry says what an operator needs to do while swarm cleans up
// on its own: nothing, unless the last attempt failed.
func withCleanupRetry(v OutcomeView) OutcomeView {
	st := v.Cleanup
	if st == nil || st.LastError == "" {
		v.Next = "No action needed."
		return v
	}
	msg := strings.TrimSpace(st.LastError)
	if !strings.HasSuffix(msg, ".") {
		msg += "."
	}
	v.Detail += " The last attempt failed: " + msg
	v.Next = "Swarm retries automatically. To retry now, run swarm cleanup where swarm runs."
	return v
}

func quarantineDetail(reason string) string {
	switch strings.TrimSpace(reason) {
	case "termination_unconfirmed":
		return "Swarm could not confirm that every researcher stopped, so the result is not valid."
	case "teardown_failed":
		return "Swarm could not remove the experiment setup or network rules from the Beams, so the result is not valid."
	}
	return "A problem during shutdown made the result not valid."
}

// outcomeSnap is the part of the run's experiment snapshot that decides
// how its result is judged.
type outcomeSnap struct {
	Verifier struct {
		Checks []json.RawMessage `json:"checks"`
	} `json:"verifier"`
	Review struct {
		Required bool `json:"required"`
	} `json:"review"`
}

func judgingOf(raw json.RawMessage) (checks, review bool) {
	if len(raw) == 0 {
		return false, false
	}
	var snap outcomeSnap
	if json.Unmarshal(raw, &snap) != nil {
		return false, false
	}
	return len(snap.Verifier.Checks) > 0, snap.Review.Required
}
