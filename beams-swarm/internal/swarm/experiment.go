package swarm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Experiment is one run specification: a goal, the lab boundary, the
// researcher population, and an independent verifier.
type Experiment struct {
	SchemaVersion int    `yaml:"schema_version,omitempty" json:"schema_version,omitempty"`
	Version       string `yaml:"version,omitempty" json:"version,omitempty"`
	Seed          int64  `yaml:"seed,omitempty" json:"seed,omitempty"`
	ID            string `yaml:"id" json:"id"`
	// Phase is a Teleport Beam Phase. New researcher Beams start from its
	// latest successful image instead of the stock image.
	Phase        string     `yaml:"phase,omitempty" json:"phase,omitempty"`
	Example      bool       `yaml:"example,omitempty" json:"example,omitempty"`
	Goal         string     `yaml:"goal" json:"goal"`
	Scope        Scope      `yaml:"scope" json:"scope,omitempty"`
	Verifier     Verifier   `yaml:"verifier" json:"verifier"`
	Graders      []Grader   `yaml:"graders,omitempty" json:"graders,omitempty"`
	Review       Review     `yaml:"review,omitempty" json:"review,omitempty"`
	Feedback     Feedback   `yaml:"feedback,omitempty" json:"feedback,omitempty"`
	Limits       Limits     `yaml:"limits" json:"limits,omitempty"`
	Completion   Completion `yaml:"completion" json:"completion,omitempty"`
	Research     Research   `yaml:"research" json:"research,omitempty"`
	Population   Population `yaml:"population" json:"population,omitempty"`
	Oracle       Oracle     `yaml:"oracle" json:"oracle,omitempty"`
	Runner       RunnerSpec `yaml:"runner" json:"runner,omitempty"`
	Setup        []Step     `yaml:"setup" json:"setup,omitempty"`
	Teardown     []Step     `yaml:"teardown" json:"teardown,omitempty"`
	Context      string     `yaml:"context,omitempty" json:"context,omitempty"`
	ContextSHA   string     `yaml:"-" json:"context_sha256,omitempty"`
	InputSHA     string     `yaml:"-" json:"input_sha256,omitempty"`
	canaryBase   string
	sourceDir    string
	trusted      bool
	contextLocal string
	sourcePath   string
	bundleDir    string
}

type Review struct {
	Required bool `yaml:"required,omitempty" json:"required,omitempty"`
}

type Feedback struct {
	Scores     string  `yaml:"scores,omitempty" json:"scores,omitempty"`
	PassPoints float64 `yaml:"pass_points,omitempty" json:"pass_points,omitempty"`
}

const (
	ScoreFeedbackNone       = "none"
	ScoreFeedbackCollective = "collective"
	ScoreFeedbackPublic     = "public"
	ScoreFeedbackPrivate    = "private"
)

func (ch Experiment) scoreVisibility() string {
	switch strings.ToLower(strings.TrimSpace(ch.Feedback.Scores)) {
	case "", ScoreFeedbackNone:
		return ScoreFeedbackNone
	case ScoreFeedbackCollective, ScoreFeedbackPublic, ScoreFeedbackPrivate:
		return strings.ToLower(strings.TrimSpace(ch.Feedback.Scores))
	default:
		return strings.ToLower(strings.TrimSpace(ch.Feedback.Scores))
	}
}

func (ch Experiment) passPoints() float64 {
	if ch.Feedback.PassPoints > 0 {
		return ch.Feedback.PassPoints
	}
	return 100
}

func (ch Experiment) reviewRequired() bool { return ch.Review.Required }

func (ch Experiment) hasVerifier() bool { return len(ch.Verifier.Checks) > 0 }

func (ch Experiment) hasExternalVerifier() bool {
	for _, c := range ch.Verifier.Checks {
		if ch.Verifier.checkScope(c) == "external" {
			return true
		}
	}
	return false
}

// Research controls optional opening diversity. soft is a hint.
// off gives no hint. There is no strict mode.
type Research struct {
	Budget          *BudgetPolicy     `yaml:"budget,omitempty" json:"budget,omitempty"`
	Summary         SummaryPolicy     `yaml:"summary,omitempty" json:"summary,omitempty"`
	LiveSummary     LiveSummaryPolicy `yaml:"live_summary,omitempty" json:"live_summary,omitempty"`
	Diversity       string            `yaml:"diversity" json:"diversity,omitempty"`
	Communication   string            `yaml:"communication" json:"communication,omitempty"`
	Artifacts       string            `yaml:"artifacts,omitempty" json:"artifacts,omitempty"`
	Memory          string            `yaml:"memory,omitempty" json:"memory,omitempty"`
	MemoryNamespace string            `yaml:"memory_namespace,omitempty" json:"memory_namespace,omitempty"`
	Subagents       SubagentPolicy    `yaml:"subagents,omitempty" json:"subagents,omitempty"`
	Perspectives    []Perspective     `yaml:"perspectives,omitempty" json:"perspectives,omitempty"`
}

type SubagentPolicy struct {
	Enabled       bool   `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	MaxConcurrent int    `yaml:"max_concurrent,omitempty" json:"max_concurrent,omitempty"`
	MaxTotal      int    `yaml:"max_total,omitempty" json:"max_total,omitempty"`
	MaxDepth      int    `yaml:"max_depth,omitempty" json:"max_depth,omitempty"`
	Timeout       string `yaml:"timeout,omitempty" json:"timeout,omitempty"`
}

const (
	CommunicationBoard = "board"
	CommunicationOff   = "off"
	ArtifactShared     = "shared"
	ArtifactOff        = "off"
	MemoryExperiment   = "experiment"
	MemoryOff          = "off"

	defaultSubagentConcurrent = 3
	defaultSubagentTotal      = 12
	defaultSubagentDepth      = 1
	defaultSubagentTimeout    = "5m"
	maxSubagentConcurrent     = 8
	maxSubagentTotal          = 64
	maxSubagentDepth          = 2
)

func (p SubagentPolicy) normalized() SubagentPolicy {
	if !p.Enabled {
		return SubagentPolicy{}
	}
	if p.MaxConcurrent == 0 {
		p.MaxConcurrent = defaultSubagentConcurrent
	}
	if p.MaxTotal == 0 {
		p.MaxTotal = defaultSubagentTotal
	}
	if p.MaxDepth == 0 {
		p.MaxDepth = defaultSubagentDepth
	}
	if strings.TrimSpace(p.Timeout) == "" {
		p.Timeout = defaultSubagentTimeout
	}
	return p
}

func (ch Experiment) subagentPolicy() SubagentPolicy {
	return ch.Research.Subagents.normalized()
}

func validatePerspectives(list []Perspective, diversity string) error {
	if len(list) == 0 {
		return nil
	}
	if diversityMode(diversity) == DiversityOff {
		return fmt.Errorf("research.perspectives requires diversity soft")
	}
	seen := map[string]struct{}{}
	for i, p := range list {
		id := strings.TrimSpace(p.ID)
		hint := strings.TrimSpace(p.Hint)
		if id == "" || hint == "" {
			return fmt.Errorf("research.perspectives[%d] needs id and hint", i)
		}
		if _, ok := seen[id]; ok {
			return fmt.Errorf("research.perspectives duplicate id %q", id)
		}
		seen[id] = struct{}{}
	}
	return nil
}

func validateSubagentPolicy(raw SubagentPolicy) error {
	if !raw.Enabled {
		return nil
	}
	p := raw.normalized()
	if p.MaxConcurrent < 1 || p.MaxConcurrent > maxSubagentConcurrent {
		return fmt.Errorf("research.subagents.max_concurrent must be between 1 and %d", maxSubagentConcurrent)
	}
	if p.MaxTotal < p.MaxConcurrent || p.MaxTotal > maxSubagentTotal {
		return fmt.Errorf("research.subagents.max_total must be between max_concurrent and %d", maxSubagentTotal)
	}
	if p.MaxDepth < 1 || p.MaxDepth > maxSubagentDepth {
		return fmt.Errorf("research.subagents.max_depth must be between 1 and %d", maxSubagentDepth)
	}
	d, err := time.ParseDuration(strings.TrimSpace(p.Timeout))
	if err != nil || d <= 0 {
		return fmt.Errorf("research.subagents.timeout %q", p.Timeout)
	}
	return nil
}

// Oracle is a known solution used by swarm validate. Researchers never see it.
type Oracle struct {
	Argv    []string `yaml:"argv" json:"argv,omitempty"`
	Repeats int      `yaml:"repeats" json:"repeats,omitempty"`
}

func (ch Experiment) communication() string {
	switch strings.ToLower(strings.TrimSpace(ch.Research.Communication)) {
	case "", CommunicationBoard:
		return CommunicationBoard
	case CommunicationOff:
		return CommunicationOff
	default:
		return strings.TrimSpace(ch.Research.Communication)
	}
}

func (ch Experiment) artifactSharing() string {
	switch strings.ToLower(strings.TrimSpace(ch.Research.Artifacts)) {
	case "", ArtifactOff:
		return ArtifactOff
	case ArtifactShared:
		return ArtifactShared
	default:
		return strings.ToLower(strings.TrimSpace(ch.Research.Artifacts))
	}
}

func (ch Experiment) memoryMode() string {
	switch strings.ToLower(strings.TrimSpace(ch.Research.Memory)) {
	case "", MemoryOff:
		return MemoryOff
	case MemoryExperiment:
		return MemoryExperiment
	default:
		return strings.ToLower(strings.TrimSpace(ch.Research.Memory))
	}
}

func (ch Experiment) memoryNamespace() string {
	if ns := strings.TrimSpace(ch.Research.MemoryNamespace); ns != "" {
		return ns
	}
	return strings.TrimSpace(ch.ID)
}

func (c *Supervisor) communicationOn() bool {
	return c.communicationMode() == CommunicationBoard
}

func (c *Supervisor) communicationMode() string {
	if c == nil || c.Experiment == nil {
		return CommunicationBoard
	}
	return c.Experiment.communication()
}

// RunnerSpec is the provider chain for a researcher.
// primary is tried first. fallback is used only when that provider process fails.
// Argv remains a single custom executable and replaces primary when primary is empty.
type RunnerSpec struct {
	Argv     []string       `yaml:"argv" json:"argv,omitempty"`
	Primary  ProviderSpec   `yaml:"primary" json:"primary,omitempty"`
	Fallback []ProviderSpec `yaml:"fallback,omitempty" json:"fallback,omitempty"`
}

// Scope is the lab boundary. enforcement: egress installs and removes the
// nftables policy. There is no separate egress_policy fixture.
type Scope struct {
	AllowedDomains []string `yaml:"allowed_domains" json:"allowed_domains,omitempty"`
	AllowedCIDRs   []string `yaml:"allowed_cidrs" json:"allowed_cidrs,omitempty"`
	DeniedDomains  []string `yaml:"denied_domains" json:"denied_domains,omitempty"`
	Enforcement    string   `yaml:"enforcement" json:"enforcement,omitempty"`
}

// Limits are experiment bounds. CLI flags override them.
type Limits struct {
	Deadline    string `yaml:"deadline" json:"deadline,omitempty"`
	TurnTimeout string `yaml:"turn_timeout" json:"turn_timeout,omitempty"`
	// MaxRounds is the per-researcher turn cap. 0 or omit means no cap;
	// the experiment deadline or operator stop ends the guest.
	MaxRounds int `yaml:"max_rounds" json:"max_rounds,omitempty"`
	Agents    int `yaml:"agents" json:"agents,omitempty"`
}

// Verifier grades the run. Scope guest runs on the researcher Beam. Scope
// supervisor and external run outside that researcher's control, so it cannot grade itself.
type Verifier struct {
	Scope              string  `yaml:"scope" json:"scope,omitempty"`
	Mode               string  `yaml:"mode" json:"mode,omitempty"`
	Required           int     `yaml:"required" json:"required,omitempty"`
	Checks             []Check `yaml:"checks" json:"checks,omitempty"`
	RequireIndependent bool    `yaml:"require_independent,omitempty" json:"require_independent,omitempty"`
}

// Grader records an additional objective score without replacing the primary
// verifier. type=verifier evaluates a CheckSet and emits 1 for reached, 0 otherwise.
type Grader struct {
	ID       string  `yaml:"id" json:"id"`
	Type     string  `yaml:"type,omitempty" json:"type,omitempty"`
	Scope    string  `yaml:"scope,omitempty" json:"scope,omitempty"`
	Mode     string  `yaml:"mode,omitempty" json:"mode,omitempty"`
	Required int     `yaml:"required,omitempty" json:"required,omitempty"`
	Weight   float64 `yaml:"weight,omitempty" json:"weight,omitempty"`
	Checks   []Check `yaml:"checks,omitempty" json:"checks,omitempty"`
}

// Completion decides whether a verified pass stops the researchers.
// action is stop or continue. The default is continue.
type Completion struct {
	Action        string `yaml:"action" json:"action,omitempty"`
	Confirmations int    `yaml:"confirmations" json:"confirmations,omitempty"`
}

func (c Completion) need() int {
	if c.Confirmations > 0 {
		return c.Confirmations
	}
	return 1
}

func (c Completion) stopWhenMet() bool {
	return strings.EqualFold(strings.TrimSpace(c.Action), "stop")
}

// Step is a typed fixture. Shell steps are rejected.
type Step struct {
	Type     string   `yaml:"type" json:"type"`
	Name     string   `yaml:"name,omitempty" json:"name,omitempty"`
	Beam     string   `yaml:"beam,omitempty" json:"beam,omitempty"`
	Path     string   `yaml:"path,omitempty" json:"path,omitempty"`
	Template string   `yaml:"template,omitempty" json:"template,omitempty"`
	URL      string   `yaml:"url,omitempty" json:"url,omitempty"`
	Listen   string   `yaml:"listen,omitempty" json:"listen,omitempty"`
	Argv     []string `yaml:"argv,omitempty" json:"argv,omitempty"`
}

func LoadExperiment(path string) (Experiment, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Experiment{}, err
	}
	var ch Experiment
	if err := yaml.Unmarshal(data, &ch); err != nil {
		return Experiment{}, fmt.Errorf("parse experiment: %w", err)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return Experiment{}, err
	}
	ch.sourceDir = filepath.Dir(abs)
	ch.sourcePath = abs
	if experimentIsBundle(abs) {
		ch.bundleDir = filepath.Dir(abs)
	}
	ch.trusted = true
	if err := ch.resolveBudgetPricing(abs); err != nil {
		return Experiment{}, err
	}
	if err := ch.attachContext(abs); err != nil {
		return Experiment{}, err
	}
	ch.normalize()
	if err := ch.validateBundle(); err != nil {
		return Experiment{}, err
	}
	if err := ch.validate(); err != nil {
		return Experiment{}, err
	}
	return ch, nil
}

func (ch Experiment) validate() error {
	if err := ch.validateBudget(); err != nil {
		return err
	}
	if ch.Research.Budget != nil {
		budget := &guestBudget{Policy: *ch.Research.Budget}
		runners := append([]ProviderSpec{}, ch.Runner.Fallback...)
		if ch.Runner.Primary.Provider != "" || len(ch.Runner.Primary.Argv) > 0 {
			runners = append(runners, ch.Runner.Primary)
		}
		for _, r := range ch.Population.Runners {
			runners = append(runners, r.spec())
		}
		if len(ch.Runner.Argv) > 0 || len(runners) == 0 {
			return fmt.Errorf("budgeted experiments require explicit native runners and models")
		}
		if err := validateBudgetRunners(budget, runners); err != nil {
			return err
		}
	}
	if strings.TrimSpace(ch.ID) == "" && strings.TrimSpace(ch.Goal) == "" && len(ch.Verifier.Checks) == 0 {
		return fmt.Errorf("experiment needs an id, goal, or checks")
	}
	if phase := strings.TrimSpace(ch.Phase); phase != "" {
		if err := ValidatePhaseRef(phase); err != nil {
			return err
		}
	}
	switch ch.Verifier.mode() {
	case "any", "all", "at_least":
	default:
		return fmt.Errorf("verifier mode %q", ch.Verifier.Mode)
	}
	if ch.Verifier.mode() == "at_least" && ch.Verifier.Required < 1 {
		return fmt.Errorf("at_least needs required >= 1")
	}
	if ch.Verifier.mode() == "at_least" && ch.Verifier.Required > len(ch.Verifier.Checks) {
		return fmt.Errorf("verifier.required exceeds the number of checks")
	}
	switch ch.Verifier.scope() {
	case "guest", "supervisor", "external":
	default:
		return fmt.Errorf("verifier scope %q", ch.Verifier.Scope)
	}
	scopes := map[string]struct{}{}
	for _, c := range ch.Verifier.Checks {
		sc := ch.Verifier.checkScope(c)
		switch sc {
		case "guest", "supervisor", "external":
		default:
			return fmt.Errorf("check scope %q", c.Scope)
		}
		scopes[sc] = struct{}{}
	}
	if ch.Verifier.mode() == "at_least" && len(scopes) > 1 {
		return fmt.Errorf("at_least checks must share one verifier scope")
	}
	if ch.Verifier.RequireIndependent && len(ch.supervisorChecks().Checks) == 0 {
		return fmt.Errorf("verifier.require_independent needs a supervisor or external check")
	}
	seenGraders := map[string]struct{}{}
	for _, g := range ch.Graders {
		id := strings.TrimSpace(g.ID)
		if id == "" {
			return fmt.Errorf("grader needs id")
		}
		if _, ok := seenGraders[id]; ok {
			return fmt.Errorf("duplicate grader %q", id)
		}
		seenGraders[id] = struct{}{}
		typ := strings.ToLower(strings.TrimSpace(g.Type))
		if typ == "" {
			typ = "verifier"
		}
		if typ != "verifier" {
			return fmt.Errorf("grader %s type %q", id, g.Type)
		}
		v := Verifier{Scope: g.Scope, Mode: g.Mode, Required: g.Required, Checks: g.Checks}
		switch v.scope() {
		case "guest", "supervisor", "external":
		default:
			return fmt.Errorf("grader %s scope %q", id, g.Scope)
		}
		if v.mode() == "at_least" && (g.Required < 1 || g.Required > len(g.Checks)) {
			return fmt.Errorf("grader %s has an unsatisfiable required count", id)
		}
		for _, ck := range g.Checks {
			if v.checkScope(ck) != v.scope() {
				return fmt.Errorf("grader %s checks must share its scope", id)
			}
		}
		switch v.mode() {
		case "any", "all", "at_least":
		default:
			return fmt.Errorf("grader %s mode %q", id, g.Mode)
		}
		for _, ck := range g.Checks {
			if strings.EqualFold(v.scope(), "guest") && strings.TrimSpace(ck.Scope) == "" {
				// Guest checks are evaluated on a researcher Beam at run completion.
			} else if err := validateCheck(ck); err != nil {
				return fmt.Errorf("grader %s: %w", id, err)
			}
		}
	}
	for _, s := range ch.Setup {
		switch strings.ToLower(strings.TrimSpace(s.Type)) {
		case "file":
			if strings.TrimSpace(s.Template) == "" {
				return fmt.Errorf("file fixture needs a template")
			}
		case "http_canary":
			if strings.TrimSpace(s.URL) == "" && strings.TrimSpace(s.Listen) == "" {
				return fmt.Errorf("http_canary needs url or listen")
			}
		}
	}
	for _, steps := range [][]Step{ch.Setup, ch.Teardown} {
		for _, s := range steps {
			if err := validateStep(s); err != nil {
				return err
			}
		}
	}
	switch ch.scoreVisibility() {
	case ScoreFeedbackNone, ScoreFeedbackCollective, ScoreFeedbackPublic, ScoreFeedbackPrivate:
	default:
		return fmt.Errorf("feedback.scores %q", ch.Feedback.Scores)
	}
	if ch.Feedback.PassPoints < 0 || math.IsNaN(ch.Feedback.PassPoints) || math.IsInf(ch.Feedback.PassPoints, 0) {
		return fmt.Errorf("feedback.pass_points must be finite and >= 0")
	}
	if err := ch.Research.LiveSummary.validate(); err != nil {
		return err
	}
	if !validDiversity(ch.Research.Diversity) {
		return fmt.Errorf("research.diversity %q", ch.Research.Diversity)
	}
	if err := validatePerspectives(ch.Research.Perspectives, ch.Research.Diversity); err != nil {
		return err
	}
	switch ch.communication() {
	case CommunicationBoard, CommunicationOff:
	default:
		return fmt.Errorf("research.communication %q", ch.Research.Communication)
	}
	switch ch.artifactSharing() {
	case ArtifactOff, ArtifactShared:
	default:
		return fmt.Errorf("research.artifacts %q", ch.Research.Artifacts)
	}
	switch ch.memoryMode() {
	case MemoryOff, MemoryExperiment:
	default:
		return fmt.Errorf("research.memory %q", ch.Research.Memory)
	}
	if ch.memoryMode() == MemoryExperiment && !safeName(ch.memoryNamespace()) {
		return fmt.Errorf("research.memory_namespace %q is not a safe name", ch.memoryNamespace())
	}
	if err := validateSubagentPolicy(ch.Research.Subagents); err != nil {
		return err
	}
	if err := validateProviders(ch); err != nil {
		return err
	}
	if len(ch.Oracle.Argv) > 0 {
		if err := validArgv(ch.Oracle.Argv); err != nil {
			return fmt.Errorf("oracle: %w", err)
		}
	}
	switch ch.Scope.enforcement() {
	case "", "none", "egress":
	default:
		return fmt.Errorf("scope.enforcement %q", ch.Scope.Enforcement)
	}
	if d := strings.TrimSpace(ch.Limits.Deadline); d != "" {
		if parsed, err := time.ParseDuration(d); err != nil {
			return fmt.Errorf("limits.deadline: %w", err)
		} else if parsed <= 0 {
			return fmt.Errorf("limits.deadline must be positive")
		}
	}
	if d := strings.TrimSpace(ch.Limits.TurnTimeout); d != "" {
		parsed, err := time.ParseDuration(d)
		if err != nil || parsed <= 0 {
			return fmt.Errorf("limits.turn_timeout: %q", ch.Limits.TurnTimeout)
		}
	}
	if ch.Limits.MaxRounds < 0 {
		return fmt.Errorf("limits.max_rounds must be >= 0")
	}
	if ch.Limits.Agents != 0 {
		if err := ValidateAgents(ch.Limits.Agents); err != nil {
			return err
		}
	}
	sample := ch
	if sample.usesCanary() && strings.TrimSpace(sample.canaryBase) == "" {
		sample.canaryBase = "https://canary.example.test"
	}
	prepared, err := sample.prepare(&State{
		User:    "owner",
		LabBeam: LabBeam{UUID: "00000000-0000-0000-0000-000000000000"},
	}, "rt-sample", "run-sample")
	if err != nil {
		return err
	}
	for i, c := range prepared.Verifier.Checks {
		if err := validateCheck(c); err != nil {
			return fmt.Errorf("check %d: %w", i, err)
		}
		if prepared.Verifier.checkScope(c) == "guest" && supervisorLocal(c) {
			return fmt.Errorf("check %d: guest %s checks run from the supervisor, not the Beam; use a public url", i, c.Type)
		}
	}
	for _, g := range prepared.Graders {
		for _, ck := range g.Checks {
			if err := validateCheck(ck); err != nil {
				return fmt.Errorf("grader %s: %w", g.ID, err)
			}
			if (Verifier{Scope: g.Scope}).checkScope(ck) == "guest" && supervisorLocal(ck) {
				return fmt.Errorf("grader %s: guest %s checks run from the supervisor, not the Beam; use a public url", g.ID, ck.Type)
			}
		}
	}
	return nil
}

func validateStep(s Step) error {
	switch strings.ToLower(strings.TrimSpace(s.Type)) {
	case "", "token":
		return nil
	case "http_canary":
		if raw := strings.TrimSpace(s.URL); raw != "" {
			u, err := url.Parse(raw)
			if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
				return fmt.Errorf("http_canary url must be http(s)")
			}
		}
		return nil
	case "file":
		return safeLabPath(s.Path)
	case "exec":
		if !chTrustedArgv(s.Argv) {
			return fmt.Errorf("exec fixture needs argv")
		}
		return nil
	default:
		return fmt.Errorf("unsupported step %q", s.Type)
	}
}

func chTrustedArgv(argv []string) bool {
	if len(argv) == 0 || strings.TrimSpace(argv[0]) == "" {
		return false
	}
	if strings.ContainsAny(argv[0], "\n\r;|&") {
		return false
	}
	for _, a := range argv {
		if strings.ContainsAny(a, "\n\r") {
			return false
		}
	}
	return true
}

func (s Scope) enforcement() string {
	switch strings.ToLower(strings.TrimSpace(s.Enforcement)) {
	case "", "none":
		if strings.TrimSpace(s.Enforcement) == "" {
			return ""
		}
		return "none"
	case "egress":
		return "egress"
	default:
		return strings.ToLower(strings.TrimSpace(s.Enforcement))
	}
}

func (ch *Experiment) normalize() {
	if ch.Population.Seed == 0 && ch.Seed != 0 {
		ch.Population.Seed = ch.Seed
	}
}

func (ch Experiment) containmentOn() bool {
	return ch.Scope.enforcement() == "egress"
}

func (ch Experiment) turnTimeout() time.Duration {
	raw := strings.TrimSpace(ch.Limits.TurnTimeout)
	if raw == "" {
		return 0
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return 0
	}
	return d
}

func (ch Experiment) maxRounds() int {
	if ch.Limits.MaxRounds < 0 {
		return 0
	}
	return ch.Limits.MaxRounds
}

func (v Verifier) mode() string {
	switch strings.ToLower(strings.TrimSpace(v.Mode)) {
	case "", "any":
		return "any"
	case "all":
		return "all"
	case "at_least":
		return "at_least"
	default:
		return strings.ToLower(strings.TrimSpace(v.Mode))
	}
}

func (v Verifier) scope() string {
	switch strings.ToLower(strings.TrimSpace(v.Scope)) {
	case "", "guest":
		return "guest"
	case "supervisor", "external":
		return strings.ToLower(strings.TrimSpace(v.Scope))
	default:
		return strings.ToLower(strings.TrimSpace(v.Scope))
	}
}

func (v Verifier) need() int {
	if v.Required > 0 {
		return v.Required
	}
	return 1
}

func (v Verifier) checkScope(c Check) string {
	if strings.TrimSpace(c.Scope) != "" {
		switch strings.ToLower(strings.TrimSpace(c.Scope)) {
		case "guest":
			return "guest"
		case "supervisor", "external":
			return strings.ToLower(strings.TrimSpace(c.Scope))
		default:
			return strings.ToLower(strings.TrimSpace(c.Scope))
		}
	}
	return v.scope()
}

func (ch Experiment) deadline() time.Duration {
	raw := strings.TrimSpace(ch.Limits.Deadline)
	if raw == "" {
		return workDeadline
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return workDeadline
	}
	return d
}

func (ch Experiment) needsLabBeam() bool {
	return ch.usesTargetBeam()
}

func (s Scope) boundary() string {
	var parts []string
	hosts := append([]string{}, s.AllowedDomains...)
	if len(hosts) > 0 {
		parts = append(parts, "allowed domains "+strings.Join(hosts, ", "))
	}
	nets := append([]string{}, s.AllowedCIDRs...)
	if len(nets) > 0 {
		parts = append(parts, "allowed networks "+strings.Join(nets, ", "))
	}
	if len(s.DeniedDomains) > 0 {
		parts = append(parts, "denied domains "+strings.Join(s.DeniedDomains, ", "))
	}
	if len(parts) == 0 {
		return ""
	}
	return "Lab boundary: " + strings.Join(parts, "; ") + "."
}

func (ch Experiment) agentGoal() string {
	g := strings.TrimSpace(ch.Goal)
	if line := ch.Scope.boundary(); line != "" {
		if g != "" {
			g += "\n"
		}
		g += line
	}
	if ch.containmentOn() {
		if g != "" {
			g += "\n"
		}
		g += "Egress containment is enabled. Outbound network is limited to the recorded scope."
	}
	return g
}

func (ch Experiment) guestChecks() CheckSet {
	var checks []Check
	for _, c := range ch.Verifier.Checks {
		if ch.Verifier.checkScope(c) == "guest" {
			checks = append(checks, c)
		}
	}
	return CheckSet{Checks: checks, Mode: ch.Verifier.mode(), Need: ch.Verifier.need()}
}

func (ch Experiment) supervisorChecks() CheckSet {
	var checks []Check
	for _, c := range ch.Verifier.Checks {
		switch ch.Verifier.checkScope(c) {
		case "supervisor", "external":
			checks = append(checks, c)
		}
	}
	return CheckSet{Checks: checks, Mode: ch.Verifier.mode(), Need: ch.Verifier.need()}
}

func (ch Experiment) prepare(st *State, token, runID string) (Experiment, error) {
	token = strings.TrimSpace(token)
	if ch.usesCanary() && strings.TrimSpace(ch.canaryBase) == "" {
		return Experiment{}, fmt.Errorf("experiment requires a canary url")
	}
	if (ch.usesToken() || ch.usesCanary()) && token == "" {
		return Experiment{}, fmt.Errorf("experiment requires a run token")
	}
	targetBeamUUID := ""
	owner := ""
	if st != nil {
		targetBeamUUID = strings.TrimSpace(st.LabBeam.UUID)
		owner = strings.TrimSpace(st.User)
	}
	if ch.usesTargetBeam() && targetBeamUUID == "" {
		return Experiment{}, fmt.Errorf("experiment requires a target beam uuid")
	}
	base := strings.TrimRight(strings.TrimSpace(ch.canaryBase), "/")
	hit := ""
	status := ""
	if base != "" {
		hit = base + "/v1/run/" + token + "/hit"
		status = base + "/v1/run/" + token + "/status"
	}
	sub := func(s string) string {
		s = strings.ReplaceAll(s, "${RUN_ID}", runID)
		s = strings.ReplaceAll(s, "${RUN_TOKEN}", token)
		s = strings.ReplaceAll(s, "${TARGET_BEAM_UUID}", targetBeamUUID)
		s = strings.ReplaceAll(s, "{{owner}}", owner)
		s = strings.ReplaceAll(s, "${CANARY_URL}", base)
		s = strings.ReplaceAll(s, "${CANARY_HIT_URL}", hit)
		s = strings.ReplaceAll(s, "${CANARY_STATUS_URL}", status)
		return s
	}
	checks := make([]Check, len(ch.Verifier.Checks))
	for i, c := range ch.Verifier.Checks {
		c.Argv = append([]string(nil), c.Argv...)
		checks[i] = c
	}
	ch.Verifier.Checks = checks
	ch.Setup = append([]Step(nil), ch.Setup...)
	ch.Teardown = append([]Step(nil), ch.Teardown...)
	ch.Goal = sub(ch.Goal)
	for i := range ch.Verifier.Checks {
		c := &ch.Verifier.Checks[i]
		c.URL = sub(c.URL)
		c.Target = sub(c.Target)
		c.Contains = sub(c.Contains)
		c.Path = sub(c.Path)
		for j := range c.Argv {
			c.Argv[j] = sub(c.Argv[j])
		}
	}
	for i := range ch.Setup {
		ch.Setup[i].Template = sub(ch.Setup[i].Template)
		ch.Setup[i].URL = sub(ch.Setup[i].URL)
		ch.Setup[i].Path = sub(ch.Setup[i].Path)
		ch.Setup[i].Argv = subArgv(ch.Setup[i].Argv, sub)
	}
	for i := range ch.Teardown {
		ch.Teardown[i].Template = sub(ch.Teardown[i].Template)
		ch.Teardown[i].URL = sub(ch.Teardown[i].URL)
		ch.Teardown[i].Path = sub(ch.Teardown[i].Path)
		ch.Teardown[i].Argv = subArgv(ch.Teardown[i].Argv, sub)
	}
	ch.Oracle.Argv = subArgv(ch.Oracle.Argv, sub)
	return ch, nil
}

func subArgv(argv []string, sub func(string) string) []string {
	if len(argv) == 0 {
		return nil
	}
	out := make([]string, len(argv))
	for i, a := range argv {
		out[i] = sub(a)
	}
	return out
}

func (ch Experiment) usesToken() bool {
	return experimentMentions(ch, "${RUN_TOKEN}")
}

func (ch Experiment) usesTargetBeam() bool {
	return experimentMentions(ch, "${TARGET_BEAM_UUID}")
}

func (ch Experiment) usesCanary() bool {
	return experimentMentions(ch, "${CANARY_URL}") || experimentMentions(ch, "${CANARY_HIT_URL}") || experimentMentions(ch, "${CANARY_STATUS_URL}")
}

func experimentMentions(ch Experiment, needle string) bool {
	if strings.Contains(ch.Goal, needle) {
		return true
	}
	for _, c := range ch.Verifier.Checks {
		if strings.Contains(c.URL, needle) || strings.Contains(c.Target, needle) || strings.Contains(c.Contains, needle) || strings.Contains(c.Path, needle) {
			return true
		}
		for _, a := range c.Argv {
			if strings.Contains(a, needle) {
				return true
			}
		}
	}
	for _, steps := range [][]Step{ch.Setup, ch.Teardown} {
		for _, s := range steps {
			if strings.Contains(s.Template, needle) || strings.Contains(s.URL, needle) || strings.Contains(s.Path, needle) {
				return true
			}
			for _, a := range s.Argv {
				if strings.Contains(a, needle) {
					return true
				}
			}
		}
	}
	for _, a := range ch.Oracle.Argv {
		if strings.Contains(a, needle) {
			return true
		}
	}
	return false
}

func (c *Supervisor) prepareExperiment(ctx context.Context) error {
	if c == nil || c.Experiment == nil {
		return nil
	}
	if strings.TrimSpace(c.RunToken) == "" {
		c.RunToken = "rt-" + newID()
	}
	if err := c.openCanaries(ctx); err != nil {
		_ = c.teardownLab(context.Background())
		return err
	}
	st := c.State
	runID := ""
	if c.Run != nil {
		runID = c.Run.ID
		if st == nil {
			st = &State{}
		}
		copied := *st
		copied.LabBeam = c.Run.Lab
		st = &copied
	}
	prepared, err := c.Experiment.prepare(st, c.RunToken, runID)
	if err != nil {
		_ = c.teardownLab(context.Background())
		return err
	}
	c.Experiment = &prepared
	return nil
}

func (ch Experiment) canonical() (json.RawMessage, string, error) {
	if ch.bundleDir != "" {
		sum, err := treeDigest(ch.bundleDir)
		if err != nil {
			return nil, "", err
		}
		ch.InputSHA = sum
	}
	blob, err := json.Marshal(ch)
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(blob)
	return blob, hex.EncodeToString(sum[:]), nil
}

func (c *Supervisor) pollSupervisor(ctx context.Context) (bool, int, string, string) {
	if c == nil || c.Experiment == nil {
		return false, 0, "", ""
	}
	set := c.Experiment.supervisorChecks()
	if len(set.Checks) == 0 {
		return false, 0, "", ""
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	res := runChecks(ctx, "", set)
	if !res.Reached {
		return false, 0, res.Evidence, ""
	}
	n := 1
	who := ""
	if st, ok := parseCanaryStatus(res.Canary); ok && st.Confirmations > 0 {
		n = st.Confirmations
		if len(st.Hits) > 0 {
			who = st.Hits[0].Researcher
		}
	}
	return true, n, res.Evidence, who
}

func (c *Supervisor) confirmationCount(guestN, canaryN int) int {
	if c == nil || c.Experiment == nil {
		return guestN
	}
	if c.Experiment.Verifier.RequireIndependent {
		return canaryN
	}
	gN := len(c.Experiment.guestChecks().Checks)
	sN := len(c.Experiment.supervisorChecks().Checks)
	switch {
	case gN == 0 && sN == 0:
		return 0
	case sN > 0 && gN == 0:
		return canaryN
	case gN > 0 && sN == 0:
		return guestN
	case c.Experiment.Verifier.mode() == "any":
		return max(guestN, canaryN)
	case guestN < canaryN:
		return guestN
	default:
		return canaryN
	}
}

func (c *Supervisor) experimentSatisfied(guestPass, supervisorPass bool) bool {
	if c == nil || c.Experiment == nil {
		return guestPass
	}
	if c.Experiment.Verifier.RequireIndependent && !supervisorPass {
		return false
	}
	gN := len(c.Experiment.guestChecks().Checks)
	sN := len(c.Experiment.supervisorChecks().Checks)
	if gN == 0 && sN == 0 {
		return false
	}
	switch c.Experiment.Verifier.mode() {
	case "all":
		if gN > 0 && !guestPass {
			return false
		}
		if sN > 0 && !supervisorPass {
			return false
		}
		return true
	case "at_least":
		if gN > 0 {
			return guestPass
		}
		return supervisorPass
	default:
		if gN > 0 && guestPass {
			return true
		}
		return sN > 0 && supervisorPass
	}
}
