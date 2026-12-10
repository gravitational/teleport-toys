package swarm

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const experimentsDir = "experiments"

const experimentTemplate = `# One file. Put the whole brief in goal.
id: __EXPERIMENT_ID__

goal: |
  Describe what you want the researchers to achieve.

research:
  diversity: soft
  communication: board
  artifacts: shared
  subagents:
    enabled: true
    max_concurrent: 3
    max_total: 12
    max_depth: 1
    timeout: 5m

runner:
  primary:
    provider: claude
  fallback:
    - provider: codex

# Omit verifier unless you have a machine grade. Empty checks invent a fake score.

completion:
  confirmations: 1
  action: continue

limits:
  deadline: 20m
  max_rounds: 0
  agents: 2

review:
  required: true
`

// ResolveExperiment finds an experiment file from a path or a short name.
// A short name maps to experiments/<name>.yaml in the working directory.
func ResolveExperiment(ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", fmt.Errorf("experiment name required")
	}
	candidates := []string{ref}
	if st, err := os.Stat(ref); err == nil && st.IsDir() {
		candidates = append([]string{filepath.Join(ref, "experiment.yaml")}, candidates...)
	}
	if !strings.HasSuffix(ref, ".yaml") && !strings.HasSuffix(ref, ".yml") {
		candidates = append(candidates, ref+".yaml")
	}
	if base, err := experimentBase(ref); err == nil && base != ref {
		candidates = append(candidates, filepath.Join(experimentsDir, base, "experiment.yaml"), filepath.Join(experimentsDir, base+".yaml"))
	}
	if !strings.Contains(ref, "/") && !strings.Contains(ref, string(filepath.Separator)) {
		candidates = append(candidates, filepath.Join(experimentsDir, ref, "experiment.yaml"), filepath.Join(experimentsDir, ref))
		if !strings.HasSuffix(ref, ".yaml") {
			candidates = append(candidates, filepath.Join(experimentsDir, ref+".yaml"))
		}
	}
	candidates = append(candidates, catalogCandidates(ref)...)
	seen := map[string]struct{}{}
	var tried []string
	for _, p := range candidates {
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		tried = append(tried, p)
		st, err := os.Stat(p)
		if err == nil && !st.IsDir() {
			return p, nil
		}
	}
	return "", fmt.Errorf("no experiment %q (looked for %s)", ref, strings.Join(tried, ", "))
}

// ListExperiments returns experiment ids from experiments/*.yaml.
func ListExperiments() ([]string, error) {
	entries, err := os.ReadDir(experimentsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() {
			if st, err := os.Stat(filepath.Join(experimentsDir, name, "experiment.yaml")); err == nil && !st.IsDir() {
				ids = append(ids, name)
			}
			continue
		}
		if strings.HasSuffix(name, ".yaml") {
			ids = append(ids, strings.TrimSuffix(name, ".yaml"))
		}
	}
	return ids, nil
}

var errExperimentExists = errors.New("experiment already exists")

// ExperimentDraft is the dashboard's create form. Zero Agents and an empty
// Deadline keep the template values. Optional fields stay off until set.
type ExperimentDraft struct {
	ID              string            `json:"id"`
	Goal            string            `json:"goal"`
	Agents          int               `json:"agents,omitempty"`
	Deadline        string            `json:"deadline,omitempty"`
	Budget          *BudgetPolicyView `json:"budget,omitempty"`
	Judging         string            `json:"judging,omitempty"`
	Check           *DraftCheck       `json:"check,omitempty"`
	Confirmations   int               `json:"confirmations,omitempty"`
	StopOnPass      bool              `json:"stop_on_pass,omitempty"`
	Independent     bool              `json:"independent,omitempty"`
	Board           *bool             `json:"board,omitempty"`
	Workers         *DraftWorkers     `json:"workers,omitempty"`
	Artifacts       string            `json:"artifacts,omitempty"`
	Memory          string            `json:"memory,omitempty"`
	MemoryNamespace string            `json:"memory_namespace,omitempty"`
	TurnTimeout     string            `json:"turn_timeout,omitempty"`
	MaxRounds       int               `json:"max_rounds,omitempty"`
	Primary         string            `json:"primary,omitempty"`
	Model           string            `json:"model,omitempty"`
	PrimaryModel    string            `json:"primary_model,omitempty"`
	Fallback        string            `json:"fallback,omitempty"`
	FallbackModel   string            `json:"fallback_model,omitempty"`
	AllowedDomains  []string          `json:"allowed_domains,omitempty"`
	DeniedDomains   []string          `json:"denied_domains,omitempty"`
	Egress          bool              `json:"egress,omitempty"`
	SetupFile       *DraftSetupFile   `json:"setup_file,omitempty"`
}

// DraftCheck is one automatic check the operator chose in the dashboard.
type DraftCheck struct {
	Type     string `json:"type"`
	Path     string `json:"path,omitempty"`
	URL      string `json:"url,omitempty"`
	Contains string `json:"contains,omitempty"`
	NonEmpty bool   `json:"nonempty,omitempty"`
}

// DraftWorkers turns on local workers on each researcher Beam.
type DraftWorkers struct {
	MaxConcurrent int    `json:"max_concurrent,omitempty"`
	MaxTotal      int    `json:"max_total,omitempty"`
	MaxDepth      int    `json:"max_depth,omitempty"`
	Timeout       string `json:"timeout,omitempty"`
}

// DraftSetupFile places a file on researcher Beams before the run.
type DraftSetupFile struct {
	Path     string `json:"path"`
	Contents string `json:"contents,omitempty"`
}

// CreateExperimentDraft writes experiments/<id>.yaml from the template with
// the draft's goal and limits. Called from the dashboard.
func CreateExperimentDraft(d ExperimentDraft) (string, error) {
	if strings.TrimSpace(d.Goal) == "" {
		return "", fmt.Errorf("goal required")
	}
	if d.Agents != 0 {
		if err := ValidateAgents(d.Agents); err != nil {
			return "", err
		}
	}
	if s := strings.TrimSpace(d.Deadline); s != "" {
		if parsed, err := time.ParseDuration(s); err != nil || parsed <= 0 {
			return "", fmt.Errorf("deadline %q: use a duration such as 20m or 2h", d.Deadline)
		}
	}
	if err := d.validateOptional(); err != nil {
		return "", err
	}
	if err := refuseLaptopLiveStore(); err != nil {
		return "", err
	}
	return createExperimentIn(writeCatalog(), d.ID, "", &d)
}

// CreateExperiment writes experiments/<name>.yaml.
// from clones an existing experiment. A directory bundle is only created when
// cloning a directory bundle. An existing name is left untouched.
func CreateExperiment(name, from string) (string, error) {
	return createExperiment(name, from, nil)
}

func createExperiment(name, from string, draft *ExperimentDraft) (_ string, retErr error) {
	return createExperimentIn(experimentsDir, name, from, draft)
}

func createExperimentIn(catalog, name, from string, draft *ExperimentDraft) (_ string, retErr error) {
	base, err := experimentBase(name)
	if err != nil {
		return "", err
	}
	if existing, err := existingExperimentPath(base); err != nil {
		return "", err
	} else if existing != "" {
		return "", fmt.Errorf("%w", errExperimentExists)
	}
	src := ""
	if strings.TrimSpace(from) != "" {
		src, err = ResolveExperiment(from)
		if err != nil {
			return "", err
		}
	}
	bundle := src != "" && experimentIsBundle(src)
	root := filepath.Join(catalog, base)
	dest := filepath.Join(catalog, base+".yaml")
	if bundle {
		dest = filepath.Join(root, "experiment.yaml")
	}
	created := false
	defer func() {
		if retErr == nil {
			return
		}
		if bundle {
			_ = os.RemoveAll(root)
			return
		}
		if created {
			_ = os.Remove(dest)
		}
	}()
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return "", err
	}
	var body []byte
	if src == "" {
		body = []byte(strings.ReplaceAll(experimentTemplate, "__EXPERIMENT_ID__", base))
		if draft != nil {
			if body, err = applyDraft(body, *draft); err != nil {
				return "", err
			}
		}
	} else {
		raw, err := os.ReadFile(src)
		if err != nil {
			return "", err
		}
		body = setExperimentID(raw, base)
		if err := copyExperimentContext(src, dest, body); err != nil {
			return "", err
		}
		if bundle {
			for _, d := range []string{"researcher", "supervisor"} {
				p := filepath.Join(filepath.Dir(src), d)
				if st, err := os.Stat(p); err == nil && st.IsDir() {
					if err := copyTree(p, filepath.Join(root, d)); err != nil {
						return "", err
					}
				}
			}
		}
	}
	// O_EXCL closes the gap between the existence check and the write when two
	// dashboard tabs create the same name.
	f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return "", fmt.Errorf("%w", errExperimentExists)
		}
		return "", err
	}
	created = true
	_, err = f.Write(body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", err
	}
	if _, err := LoadExperiment(dest); err != nil {
		return "", err
	}
	return dest, nil
}

// applyDraft overlays the dashboard form onto the template. The goal is set
// as a YAML literal so operator text cannot break out of the field.
func applyDraft(body []byte, d ExperimentDraft) ([]byte, error) {
	var ch Experiment
	if err := yaml.Unmarshal(body, &ch); err != nil {
		return nil, err
	}
	ch.Goal = strings.TrimSpace(d.Goal)
	if d.Agents != 0 {
		ch.Limits.Agents = d.Agents
	}
	if s := strings.TrimSpace(d.Deadline); s != "" {
		ch.Limits.Deadline = s
	}
	if s := strings.TrimSpace(d.TurnTimeout); s != "" {
		ch.Limits.TurnTimeout = s
	}
	if d.MaxRounds > 0 {
		ch.Limits.MaxRounds = d.MaxRounds
	}
	switch strings.ToLower(strings.TrimSpace(d.Judging)) {
	case "automatic":
		ch.Review.Required = false
		if d.Check != nil {
			ch.Verifier.Checks = []Check{d.Check.asCheck()}
		}
	case "none":
		ch.Review.Required = false
		ch.Verifier = Verifier{}
	case "review", "":
		ch.Review.Required = true
		ch.Verifier = Verifier{}
	}
	if d.Confirmations > 0 {
		ch.Completion.Confirmations = d.Confirmations
	}
	if d.StopOnPass {
		ch.Completion.Action = "stop"
	}
	if d.Board != nil {
		if *d.Board {
			ch.Research.Communication = "board"
		} else {
			ch.Research.Communication = "off"
		}
	}
	if strings.EqualFold(strings.TrimSpace(d.Artifacts), "off") {
		ch.Research.Artifacts = "off"
	}
	if d.Workers != nil {
		w := SubagentPolicy{Enabled: true, MaxConcurrent: d.Workers.MaxConcurrent, MaxTotal: d.Workers.MaxTotal, MaxDepth: d.Workers.MaxDepth, Timeout: strings.TrimSpace(d.Workers.Timeout)}
		if w.MaxConcurrent == 0 {
			w.MaxConcurrent = 3
		}
		if w.MaxTotal == 0 {
			w.MaxTotal = 12
		}
		if w.MaxDepth == 0 {
			w.MaxDepth = 1
		}
		if w.Timeout == "" {
			w.Timeout = "5m"
		}
		ch.Research.Subagents = w
	} else {
		ch.Research.Subagents = SubagentPolicy{}
	}
	if strings.EqualFold(strings.TrimSpace(d.Artifacts), "shared") {
		ch.Research.Artifacts = "shared"
	}
	if strings.EqualFold(strings.TrimSpace(d.Memory), "experiment") {
		ch.Research.Memory = "experiment"
		ch.Research.MemoryNamespace = strings.TrimSpace(d.MemoryNamespace)
	}
	if p := strings.ToLower(strings.TrimSpace(d.Primary)); p != "" {
		ch.Runner.Primary = ProviderSpec{Provider: p, Model: strings.TrimSpace(d.PrimaryModel)}
		ch.Runner.Fallback = nil
		if f := strings.ToLower(strings.TrimSpace(d.Fallback)); f != "" && f != p {
			ch.Runner.Fallback = []ProviderSpec{{Provider: f, Model: strings.TrimSpace(d.FallbackModel)}}
		}
	}
	ch.Runner.Primary.Model = strings.TrimSpace(d.PrimaryModel)
	if ch.Runner.Primary.Model == "" {
		ch.Runner.Primary.Model = strings.TrimSpace(d.Model)
	}
	if len(ch.Runner.Fallback) > 0 {
		ch.Runner.Fallback[0].Model = strings.TrimSpace(d.FallbackModel)
	}
	if d.Budget != nil {
		ch.Research.Budget = &BudgetPolicy{AgentBudgetUSD: d.Budget.AgentBudgetUSD, PricingFile: "../" + budgetEstimateFile}
	}
	if domains := cleanList(d.AllowedDomains); len(domains) > 0 {
		ch.Scope.AllowedDomains = domains
	}
	if domains := cleanList(d.DeniedDomains); len(domains) > 0 {
		ch.Scope.DeniedDomains = domains
	}
	if d.Egress {
		ch.Scope.Enforcement = "egress"
	}
	if d.SetupFile != nil {
		ch.Setup = []Step{{Type: "file", Path: strings.TrimSpace(d.SetupFile.Path), Template: d.SetupFile.Contents}}
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&ch); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (d ExperimentDraft) validateOptional() error {
	switch strings.ToLower(strings.TrimSpace(d.Judging)) {
	case "", "review", "automatic", "none":
	default:
		return fmt.Errorf("judging must be review, automatic, or none")
	}
	if strings.EqualFold(strings.TrimSpace(d.Judging), "automatic") {
		if d.Check == nil {
			return fmt.Errorf("automatic judging needs a check")
		}
		if err := d.Check.validate(); err != nil {
			return err
		}
	}
	if s := strings.TrimSpace(d.TurnTimeout); s != "" {
		if parsed, err := time.ParseDuration(s); err != nil || parsed <= 0 {
			return fmt.Errorf("turn timeout %q: use a duration such as 5m", d.TurnTimeout)
		}
	}
	if d.Workers != nil {
		if s := strings.TrimSpace(d.Workers.Timeout); s != "" {
			if parsed, err := time.ParseDuration(s); err != nil || parsed <= 0 {
				return fmt.Errorf("worker timeout %q: use a duration such as 5m", d.Workers.Timeout)
			}
		}
	}
	for _, name := range []string{d.Primary, d.Fallback} {
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "", "claude", "codex":
		default:
			return fmt.Errorf("provider %q: use claude or codex", name)
		}
	}
	if d.Independent {
		return fmt.Errorf("independent confirmation is not available from this form")
	}
	if d.SetupFile != nil {
		if strings.TrimSpace(d.SetupFile.Path) == "" {
			return fmt.Errorf("setup file needs a path")
		}
		if strings.TrimSpace(d.SetupFile.Contents) == "" {
			return fmt.Errorf("setup file needs contents")
		}
	}
	return nil
}

func (c DraftCheck) validate() error {
	switch strings.ToLower(strings.TrimSpace(c.Type)) {
	case "file":
		if strings.TrimSpace(c.Path) == "" {
			return fmt.Errorf("file check needs a path")
		}
	case "http":
		if strings.TrimSpace(c.URL) == "" {
			return fmt.Errorf("http check needs a URL")
		}
	default:
		return fmt.Errorf("check type must be file or http")
	}
	return nil
}

func (c DraftCheck) asCheck() Check {
	out := Check{Type: strings.ToLower(strings.TrimSpace(c.Type)), Path: strings.TrimSpace(c.Path), URL: strings.TrimSpace(c.URL), Contains: c.Contains, NonEmpty: c.NonEmpty}
	if out.Type == "file" && out.Contains != "" {
		out.NonEmpty = false
	}
	return out
}

func cleanList(values []string) []string {
	var out []string
	seen := map[string]struct{}{}
	for _, v := range values {
		for _, part := range strings.Split(v, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			if _, ok := seen[part]; ok {
				continue
			}
			seen[part] = struct{}{}
			out = append(out, part)
		}
	}
	return out
}

func existingExperimentPath(base string) (string, error) {
	var paths []string
	for _, catalog := range experimentCatalogs() {
		paths = append(paths, filepath.Join(catalog, base+".yaml"), filepath.Join(catalog, base))
	}
	if len(paths) == 0 {
		paths = []string{filepath.Join(experimentsDir, base+".yaml"), filepath.Join(experimentsDir, base)}
	}
	for _, p := range paths {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		} else if !os.IsNotExist(err) {
			return "", err
		}
	}
	return "", nil
}

func experimentIsBundle(path string) bool {
	if filepath.Base(path) != "experiment.yaml" {
		return false
	}
	return filepath.Base(filepath.Dir(path)) != experimentsDir
}

func experimentBase(name string) (string, error) {
	name = strings.TrimSpace(name)
	name = strings.TrimSuffix(name, ".yaml")
	name = strings.TrimSuffix(name, ".yml")
	if name == "" || name == "." || name == ".." || strings.EqualFold(name, "experiment") {
		return "", fmt.Errorf("experiment name required")
	}
	if strings.Contains(name, "/") || strings.Contains(name, "\\") || strings.Contains(name, "..") {
		return "", fmt.Errorf("experiment name must be a single path segment")
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
		default:
			return "", fmt.Errorf("experiment name %q: use letters, numbers, dash, or underscore", name)
		}
	}
	return name, nil
}

func setExperimentID(data []byte, id string) []byte {
	text := string(data)
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "id:") {
			lines[i] = "id: " + id
			out := strings.Join(lines, "\n")
			if !strings.HasSuffix(out, "\n") {
				out += "\n"
			}
			return []byte(out)
		}
	}
	return []byte("id: " + id + "\n" + text)
}
