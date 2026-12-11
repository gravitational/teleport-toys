package swarm

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

var errNoExperiment = errors.New("experiment not found")

// ExperimentDetail describes one definition in plain words. It never carries
// expected values, fixture templates, command arguments, or runner settings
// beyond the provider chain, so a researcher-visible page cannot leak the
// answer.
type ExperimentDetail struct {
	Revision    string           `json:"revision,omitempty"`
	Runner      RunnerChoiceView `json:"runner"`
	Name        string           `json:"name"`
	ID          string           `json:"id"`
	File        string           `json:"file"`
	Goal        string           `json:"goal,omitempty"`
	Agents      int              `json:"agents,omitempty"`
	Deadline    string           `json:"deadline"`
	TurnTimeout string           `json:"turn_timeout,omitempty"`
	MaxRounds   int              `json:"max_rounds,omitempty"`
	Judging     JudgingView      `json:"judging"`
	Research    *ExperimentView  `json:"research,omitempty"`
	Containment string           `json:"containment"`
	Setup       []string         `json:"setup"`
	Teardown    int              `json:"teardown"`
	Error       string           `json:"error,omitempty"`
}

// Only model selection is exposed, never argv or other execution configuration.
type RunnerChoiceView struct {
	Primary  NativeRunnerView   `json:"primary"`
	Fallback []NativeRunnerView `json:"fallback"`
}
type NativeRunnerView struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Custom   bool   `json:"custom,omitempty"`
}

func nativeRunnerView(p ProviderSpec) NativeRunnerView {
	return NativeRunnerView{Provider: Scrub(p.Provider), Model: Scrub(p.Model), Custom: len(p.Argv) > 0}
}
func experimentRevision(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

// JudgingView says how a run of the experiment is decided.
type JudgingView struct {
	Kind          string   `json:"kind"` // automatic, review, none
	Summary       string   `json:"summary"`
	Checks        []string `json:"checks"`
	Confirmations int      `json:"confirmations"`
	StopOnPass    bool     `json:"stop_on_pass"`
	Independent   bool     `json:"independent,omitempty"`
}

// experimentFile finds a catalog definition by its file name, the name
// swarm run takes.
func experimentFile(catalog, name string) (string, error) {
	if !safeName(name) {
		return "", errNoExperiment
	}
	for _, p := range []string{
		filepath.Join(catalog, name+".yaml"),
		filepath.Join(catalog, name+".yml"),
		filepath.Join(catalog, name, "experiment.yaml"),
	} {
		if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() {
			return p, nil
		}
	}
	return "", errNoExperiment
}

func experimentDetail(catalog, name string) (ExperimentDetail, error) {
	path, _, err := experimentInCatalogs(catalog, name)
	if err != nil {
		return ExperimentDetail{}, err
	}
	d := ExperimentDetail{Name: name, ID: name, File: filepath.ToSlash(path), Setup: []string{}, Judging: JudgingView{Checks: []string{}}}
	data, err := os.ReadFile(path)
	if err != nil {
		return ExperimentDetail{}, err
	}
	// Decode only. Never validate, expand variables, or run anything here.
	var ch Experiment
	if len(data) > 1<<20 || yaml.Unmarshal(data, &ch) != nil {
		d.Error = "This experiment could not be read. Open it to see the details, or create it again."
		return d, nil
	}
	d.Revision = experimentRevision(data)
	d.Runner = RunnerChoiceView{Primary: nativeRunnerView(ch.Runner.Primary), Fallback: []NativeRunnerView{}}
	d.Runner.Primary.Custom = d.Runner.Primary.Custom || len(ch.Runner.Argv) > 0
	for _, p := range ch.Runner.Fallback {
		d.Runner.Fallback = append(d.Runner.Fallback, nativeRunnerView(p))
	}
	if id := strings.TrimSpace(ch.ID); id != "" {
		d.ID = Scrub(id)
	}
	d.Goal = Scrub(strings.TrimSpace(ch.Goal))
	d.Agents = ch.Limits.Agents
	d.Deadline = strings.TrimSpace(ch.Limits.Deadline)
	if d.Deadline == "" {
		d.Deadline = formatDurShort(ch.deadline())
	}
	d.TurnTimeout = strings.TrimSpace(ch.Limits.TurnTimeout)
	d.MaxRounds = ch.Limits.MaxRounds
	d.Judging = judgingDetail(ch)
	d.Research = experimentViewOf(experimentSnap{
		ID: ch.ID, Goal: ch.Goal, Version: ch.Version, Seed: ch.Seed, Limits: ch.Limits,
		Research: ch.Research, Scope: ch.Scope, Runner: ch.Runner,
	}, RunRecord{})
	switch strings.ToLower(strings.TrimSpace(ch.Scope.Enforcement)) {
	case "egress":
		d.Containment = "Outbound traffic from researcher Beams is limited to the allowed domains and networks."
	default:
		d.Containment = "Not enforced. Researchers can reach anything their Beams can reach."
	}
	for _, s := range ch.Setup {
		d.Setup = append(d.Setup, describeStep(s))
	}
	d.Teardown = len(ch.Teardown)
	return d, nil
}

func judgingKind(checks int, review bool) string {
	switch {
	case checks > 0:
		return "automatic"
	case review:
		return "review"
	}
	return "none"
}

func judgingDetail(ch Experiment) JudgingView {
	v := JudgingView{
		Kind:          judgingKind(len(ch.Verifier.Checks), ch.Review.Required),
		Checks:        []string{},
		Confirmations: ch.Completion.need(),
		StopOnPass:    ch.Completion.stopWhenMet(),
		Independent:   ch.Verifier.RequireIndependent,
	}
	for _, c := range ch.Verifier.Checks {
		v.Checks = append(v.Checks, describeCheck(ch.Verifier, c))
	}
	switch v.Kind {
	case "automatic":
		rule := "Passes when any check succeeds"
		switch ch.Verifier.mode() {
		case "all":
			rule = "Passes when every check succeeds"
		case "at_least":
			rule = fmt.Sprintf("Passes when at least %d checks succeed", ch.Verifier.need())
		}
		if len(ch.Verifier.Checks) == 1 {
			rule = "Passes when the check succeeds"
		}
		after := "researchers keep working until the deadline."
		if v.StopOnPass {
			after = "researchers stop."
		}
		v.Summary = fmt.Sprintf("%s for %s. After that, %s", rule, counted(v.Confirmations, "researcher", "researchers"), after)
		if ch.Review.Required {
			v.Summary += " A person also reviews the result."
		}
	case "review":
		v.Summary = "No automatic check. A person reads the reports and evidence to judge the result."
	default:
		v.Summary = "No automatic check and no review. Swarm records the reports without a verdict."
	}
	return v
}

func describeCheck(v Verifier, c Check) string {
	where := map[string]string{
		"guest":      "on the researcher's Beam",
		"supervisor": "from the swarm supervisor",
		"external":   "from outside the lab",
	}[v.checkScope(c)]
	if where == "" {
		where = "in scope " + v.checkScope(c)
	}
	switch strings.ToLower(strings.TrimSpace(c.Type)) {
	case "file":
		cond := "exists"
		switch {
		case c.Contains != "":
			cond = "contains the expected text"
		case c.NonEmpty:
			cond = "is not empty"
		}
		return fmt.Sprintf("File %s %s, checked %s", Scrub(c.Path), cond, where)
	case "http", "callback", "receipt":
		cond := "returns a success status"
		if c.Status > 0 {
			cond = fmt.Sprintf("returns status %d", c.Status)
		}
		if c.Contains != "" {
			cond += " with the expected text"
		}
		return fmt.Sprintf("Request to %s %s, checked %s", describeURL(c.probeURL()), cond, where)
	case "canary":
		return "The lab canary records a hit from a researcher, checked " + where
	case "tsh", "exec":
		prog := "a command"
		if len(c.Argv) > 0 {
			prog = filepath.Base(strings.TrimSpace(c.Argv[0]))
		}
		cond := "exits successfully"
		if c.Contains != "" {
			cond = "prints the expected text"
		}
		return fmt.Sprintf("%s %s, run %s", prog, cond, where)
	}
	return fmt.Sprintf("%s check, run %s", strings.TrimSpace(c.Type), where)
}

// describeURL hides query strings and placeholder values.
func describeURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.Contains(raw, "${") {
		return "the lab endpoint"
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "the lab endpoint"
	}
	return Scrub(u.Scheme + "://" + u.Host + u.Path)
}

func describeStep(s Step) string {
	on := ""
	switch b := strings.TrimSpace(s.Beam); b {
	case "":
	case "any":
		on = " on one researcher Beam"
	default:
		on = " on " + b
	}
	var text string
	switch strings.ToLower(strings.TrimSpace(s.Type)) {
	case "file":
		text = fmt.Sprintf("Place a file at %s%s", Scrub(s.Path), on)
	case "exec":
		prog := "a command"
		if len(s.Argv) > 0 {
			prog = filepath.Base(strings.TrimSpace(s.Argv[0]))
		}
		text = fmt.Sprintf("Run %s%s", prog, on)
	case "http_canary":
		text = "Start a canary that records when a researcher reaches " + describeURL(s.URL)
	default:
		text = strings.TrimSpace(s.Type) + " step" + on
	}
	if name := strings.TrimSpace(s.Name); name != "" {
		text = Scrub(name) + ": " + text
	}
	return text
}
