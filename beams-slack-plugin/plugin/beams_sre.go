/*
 * Teleport
 * Copyright (C) 2026  Gravitational, Inc.
 *
 * This program is free software: you can redistribute it and/or modify
 * it under the terms of the GNU Affero General Public License as published by
 * the Free Software Foundation, either version 3 of the License, or
 * (at your option) any later version.
 *
 * This program is distributed in the hope that it will be useful,
 * but WITHOUT ANY WARRANTY; without even the implied warranty of
 * MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
 * GNU Affero General Public License for more details.
 *
 * You should have received a copy of the GNU Affero General Public License
 * along with this program.  If not, see <http://www.gnu.org/licenses/>.
 */

package slack

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/gravitational/trace"
)

// On-call thread commands. An engineer replies to an Alertmanager alert in
// Slack with investigate, submit, run and done, and the bot runs the on-call
// CLI (beams-oncall) for each in the thread's beam, as that engineer. The bot
// itself uses no model here.

var (
	// alertFingerprint finds the fingerprints an Alertmanager template writes
	// as "Fingerprint: <16 hex digits>".
	alertFingerprint = regexp.MustCompile(`(?i)\bfingerprint\b\W*([0-9a-f]{16})\b`)
	fingerprintArg   = regexp.MustCompile(`^[0-9a-f]{16}$`)
)

// sreTimeout bounds one on-call command. investigate can take 20 minutes, and
// run waits up to 15 for approval before it runs any steps. A tsh beams exec
// outlives its certificate on clusters with disconnect_expired_cert off, the
// Beams default.
const sreTimeout = time.Hour

// parseSRECommand returns the on-call command a message is, and the
// fingerprint an investigate names.
func parseSRECommand(text string) (command, fingerprint string, ok bool) {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return "", "", false
	}
	command = strings.ToLower(fields[0])
	switch {
	case len(fields) == 1 && slices.Contains([]string{"investigate", "submit", "run", "done"}, command):
		return command, "", true
	case len(fields) == 2 && command == "investigate":
		return command, strings.ToLower(trimSlackCode(fields[1])), true
	}
	return "", "", false
}

// alertFingerprints returns the distinct fingerprints in an alert message,
// sorted.
func alertFingerprints(text string) []string {
	seen := map[string]bool{}
	for _, m := range alertFingerprint.FindAllStringSubmatch(text, -1) {
		seen[strings.ToLower(m[1])] = true
	}
	return slices.Sorted(maps.Keys(seen))
}

// sreState is a thread's on-call work, kept in <thread>.sre.
type sreState struct {
	// Beam is the thread's beam, started from the SRE phase.
	Beam        string `json:"beam"`
	Fingerprint string `json:"fingerprint,omitempty"`
	// Outcome is investigate's result. Empty with a fingerprint means the bot
	// has no result, and the investigation may still be running.
	Outcome string `json:"outcome,omitempty"`
	// Investigator is the UUID of the beam the investigation ran in.
	Investigator string `json:"investigator,omitempty"`
	// Draft is the draft change request's path in the thread's beam.
	Draft     string `json:"draft,omitempty"`
	RequestID string `json:"request_id,omitempty"`
}

func readSREState(path string) (sreState, error) {
	var st sreState
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return st, nil
	}
	if err != nil {
		return st, trace.Wrap(err)
	}
	return st, trace.Wrap(json.Unmarshal(data, &st))
}

func writeSREState(path string, st sreState) error {
	data, err := json.Marshal(st)
	if err != nil {
		return trace.Wrap(err)
	}
	return trace.Wrap(os.WriteFile(path, data, 0o600))
}

// sre runs one on-call command for the thread. beams are the user's beams.
func (s beamsSession) sre(ctx context.Context, command, fingerprint, channel, threadTS string, beams []map[string]any, threadPath string) (string, error) {
	statePath := threadPath + ".sre"
	st, err := readSREState(statePath)
	if err != nil {
		return "", trace.Wrap(err)
	}
	if st.Beam == "" {
		// State is per user, so someone else's investigation here is in their beam.
		others, _ := filepath.Glob(filepath.Join(s.runner.Config.ProfilesDir, s.teamID, "*", "threads", filepath.Base(statePath)))
		for _, other := range others {
			if user := filepath.Base(filepath.Dir(filepath.Dir(other))); user != s.slackUserID {
				return fmt.Sprintf("<@%s> already has an investigation in this thread. It runs in their beam, so only they can `submit`, `run` or `done` it.", user), nil
			}
		}
		if command != "investigate" {
			return "There's no investigation in this thread yet. Start one with `investigate`.", nil
		}
	}
	switch command {
	case "investigate":
		return s.sreInvestigate(ctx, fingerprint, channel, threadTS, beams, statePath, st)
	case "submit":
		return s.sreSubmit(ctx, statePath, st)
	case "run":
		return s.sreRun(ctx, st)
	default:
		return s.sreDone(ctx, beams, statePath, st)
	}
}

func (s beamsSession) sreInvestigate(ctx context.Context, fingerprint, channel, threadTS string, beams []map[string]any, statePath string, st sreState) (string, error) {
	if st.Investigator != "" || st.RequestID != "" || st.Fingerprint != "" && st.Outcome == "" {
		return "This thread already has an investigation. Say `done` to clean it up, then `investigate` again.", nil
	}
	if fingerprint == "" {
		if s.runner.ThreadParent == nil {
			return "", trace.BadParameter("reading Slack threads is not configured")
		}
		text, err := s.runner.ThreadParent(ctx, channel, threadTS)
		if err != nil {
			return "", trace.Wrap(err, "reading the alert at the top of this thread")
		}
		switch found := alertFingerprints(text); len(found) {
		case 0:
			return "I couldn't find an alert fingerprint at the top of this thread. Reply in the alert's thread, or say `investigate <fingerprint>`.", nil
		case 1:
			fingerprint = found[0]
		default:
			return fmt.Sprintf("This message has %d alerts: `%s`. Say which one to look at: `investigate <fingerprint>`.", len(found), strings.Join(found, "`, `")), nil
		}
	} else if !fingerprintArg.MatchString(fingerprint) {
		return "That isn't an alert fingerprint. A fingerprint is 16 hexadecimal characters, as in the alert's `Fingerprint:` line.", nil
	}

	reportProgress(ctx, fmt.Sprintf("Investigating alert `%s`. This can take 20 minutes or more.", fingerprint))
	if !slices.ContainsFunc(beams, func(b map[string]any) bool { return b["id"] == st.Beam }) {
		args := []string{"--phase=" + s.runner.Config.SRE.Phase}
		if roles := s.runner.Config.SRE.Roles; roles != "" {
			args = append(args, "--roles="+roles)
		}
		_, beam, err := s.createBeam(ctx, args)
		if err != nil {
			return "", trace.Wrap(err, "creating a beam for this thread")
		}
		st.Beam = beam
	}
	st = sreState{Beam: st.Beam, Fingerprint: fingerprint}
	if err := writeSREState(statePath, st); err != nil {
		return "", trace.Wrap(err)
	}

	out, runErr := s.oncall(ctx, st.Beam, "investigate", "--fingerprint", fingerprint, "--json")
	var result struct {
		Outcome      string `json:"outcome"`
		Summary      string `json:"summary"`
		Draft        string `json:"draft"`
		Conclusion   string `json:"conclusion"`
		Investigator string `json:"investigator"`
		Error        string `json:"error"`
	}
	if err := json.Unmarshal([]byte(lastLine(out)), &result); err != nil {
		if runErr != nil {
			return "", trace.Wrap(runErr, "investigating alert %s", fingerprint)
		}
		return "", trace.BadParameter("oncall investigate printed no result")
	}
	st.Outcome, st.Investigator = result.Outcome, result.Investigator
	if result.Outcome == "drafted" {
		st.Draft = result.Draft
	}
	if err := writeSREState(statePath, st); err != nil {
		return "", trace.Wrap(err)
	}

	var file, next string
	switch result.Outcome {
	case "drafted":
		file, next = result.Draft, "Say `submit` to file it for approval, or `done` to drop it."
	case "no-change":
		file, next = result.Conclusion, "Say `done` to clean up."
	default:
		reply := fmt.Sprintf("The investigation of alert `%s` failed.", fingerprint)
		if result.Error != "" {
			reply = fmt.Sprintf("The investigation of alert `%s` failed: %s", fingerprint, result.Error)
		}
		if st.Investigator != "" {
			return reply + "\n\nSay `done` to clean up, then `investigate` to try again.", nil
		}
		return reply + "\n\nSay `investigate` to try again.", nil
	}
	content, err := s.target(ctx, []string{"exec", st.Beam, shellQuoteJoin([]string{"cat", file})})
	if err != nil {
		return "", trace.Wrap(err, "reading %s", file)
	}
	return fmt.Sprintf("%s\n```%s```\n%s", result.Summary, content, next), nil
}

func (s beamsSession) sreSubmit(ctx context.Context, statePath string, st sreState) (string, error) {
	if st.RequestID != "" {
		return fmt.Sprintf("Change request `%s` is already filed. Once a reviewer approves it, say `run`.", st.RequestID), nil
	}
	if st.Draft == "" {
		return "There's no draft change request in this thread to submit.", nil
	}
	reportProgress(ctx, "Filing the change request. Starting the beam that will run it takes a few minutes.")
	out, err := s.oncall(ctx, st.Beam, "submit", st.Draft, "--parent", st.Investigator, "--json")
	if err != nil {
		return "", trace.Wrap(err, "submitting the change request")
	}
	var result struct {
		RequestID string `json:"requestId"`
	}
	if json.Unmarshal([]byte(lastLine(out)), &result) != nil || result.RequestID == "" {
		return "", trace.BadParameter("oncall submit printed no request ID")
	}
	st.RequestID = result.RequestID
	if err := writeSREState(statePath, st); err != nil {
		return "", trace.Wrap(err)
	}
	return fmt.Sprintf("Filed change request `%s` for approval. Once a reviewer approves it, say `run`.", st.RequestID), nil
}

func (s beamsSession) sreRun(ctx context.Context, st sreState) (string, error) {
	if st.RequestID == "" {
		return "There's no change request in this thread to run. Say `submit` first.", nil
	}
	reportProgress(ctx, fmt.Sprintf("Running change request `%s`. If it isn't approved yet, I'll wait up to 15 minutes for a reviewer.", st.RequestID))
	out, err := s.oncall(ctx, st.Beam, "run", st.RequestID)
	if err != nil {
		return "", trace.Wrap(err, "running change request %s", st.RequestID)
	}
	return codeBlock(outputEnd(out)) + "\n\nSay `done` to clean up.", nil
}

// sreDone tears down the change request's executor, then deletes the
// investigator and the thread's beam. Each finished step is saved, so after a
// failure the next done picks up where this one stopped.
func (s beamsSession) sreDone(ctx context.Context, beams []map[string]any, statePath string, st sreState) (string, error) {
	// threadBeamUUID stays empty when the thread's beam is gone.
	threadBeamUUID := ""
	for _, b := range beams {
		if b["id"] == st.Beam {
			threadBeamUUID, _ = b["uuid"].(string)
		}
	}
	var notes, deleted []string
	if st.RequestID != "" {
		if threadBeamUUID == "" {
			notes = append(notes, fmt.Sprintf("This thread's beam is gone, so I couldn't tear down change request `%s`. The beam that runs it expires on its own.", st.RequestID))
		} else {
			out, err := s.oncall(ctx, st.Beam, "teardown", st.RequestID)
			if err != nil {
				return "", trace.Wrap(err, "tearing down change request %s", st.RequestID)
			}
			// The step summary, posted now so a later failure here can't lose it.
			reportProgress(ctx, truncateSlackOutput(out))
		}
		st.RequestID = ""
		if err := writeSREState(statePath, st); err != nil {
			return "", trace.Wrap(err)
		}
	}
	// Beams the thread's beam started, which include investigators the bot lost
	// track of, have owner bot-beam-<its UUID>.
	for _, b := range beams {
		if uuid, _ := b["uuid"].(string); uuid != "" && (uuid == st.Investigator || threadBeamUUID != "" && b["owner"] == "bot-beam-"+threadBeamUUID) {
			if _, err := s.target(ctx, []string{"rm", uuid}); err != nil {
				return "", trace.Wrap(err, "deleting the investigation's beam")
			}
			deleted = append(deleted, fmt.Sprintf("the investigation's beam `%s`", b["id"]))
		}
	}
	st.Investigator = ""
	if err := writeSREState(statePath, st); err != nil {
		return "", trace.Wrap(err)
	}
	if threadBeamUUID != "" {
		if _, err := s.target(ctx, []string{"rm", st.Beam}); err != nil {
			return "", trace.Wrap(err, "deleting beam %s", st.Beam)
		}
		deleted = append(deleted, fmt.Sprintf("this thread's beam `%s`", st.Beam))
	}
	if err := os.Remove(statePath); err != nil {
		return "", trace.Wrap(err)
	}
	if len(deleted) > 0 {
		notes = append(notes, "Deleted "+strings.Join(deleted, " and ")+".")
	}
	return cmp.Or(strings.Join(notes, "\n\n"), "Nothing left to clean up."), nil
}

// oncall runs the on-call CLI in the thread's beam with the configured CR_*
// settings. It returns stdout even when the command fails.
func (s beamsSession) oncall(ctx context.Context, beam string, args ...string) (string, error) {
	command := []string{"env"}
	for _, key := range slices.Sorted(maps.Keys(s.runner.Config.SRE.Env)) {
		command = append(command, key+"="+s.runner.Config.SRE.Env[key])
	}
	command = append(append(command, "oncall"), args...)
	s.timeout = sreTimeout
	// No stdin, so the CLI reports missing settings instead of prompting.
	out, err := s.userTSH(ctx, "beams", "exec", beam, shellQuoteJoin(command)+" < /dev/null")
	if trace.IsLimitExceeded(err) {
		// Killing tsh leaves the command running in the beam.
		err = trace.LimitExceeded("oncall %s didn't finish within %s and may still be running in beam %s", args[0], sreTimeout, beam)
	}
	return out, err
}

func lastLine(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	return lines[len(lines)-1]
}

// outputEnd keeps the end of a long run output, where its result is, to the
// same 2,800 bytes as truncateSlackOutput.
func outputEnd(out string) string {
	out = strings.TrimSpace(out)
	if len(out) > 2800 {
		out = "…" + strings.ToValidUTF8(out[len(out)-2800:], "")
	}
	return out
}
