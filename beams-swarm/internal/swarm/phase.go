package swarm

import (
	"context"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/core"
	"github.com/gravitational/teleport-toys/beams-swarm/internal/ui"
)

// phaseNamePattern matches a Teleport Phase name: 1-54 characters, lowercase
// letters, digits, and hyphens, starting and ending with a letter or digit.
var phaseNamePattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,52}[a-z0-9])?$`)

const phaseApplyTimeout = 45 * time.Minute

// ValidatePhaseRef accepts a Phase name or a pinned snapshot name@sha256:<hex>.
func ValidatePhaseRef(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fmt.Errorf("phase name is empty")
	}
	name, digest, pinned := strings.Cut(raw, "@")
	if !phaseNamePattern.MatchString(name) {
		return fmt.Errorf("phase %q must be 1-54 characters of lowercase letters, digits, and hyphens, starting and ending with a letter or digit", raw)
	}
	if !pinned {
		return nil
	}
	sum, ok := strings.CutPrefix(digest, "sha256:")
	if !ok || len(sum) != 64 {
		return fmt.Errorf("phase %q must be pinned as name@sha256:<64 hex characters>", raw)
	}
	if _, err := hex.DecodeString(sum); err != nil {
		return fmt.Errorf("phase %q has a digest that is not hex", raw)
	}
	return nil
}

// phaseForNewBeam is the image for the next tsh beams add. An experiment
// phase applies only while a run is provisioning researchers. The controller
// and its successor keep the phase recorded at swarm init.
func (c *Supervisor) phaseForNewBeam() string {
	if c == nil {
		return ""
	}
	if c.Run != nil && c.Experiment != nil {
		if phase := strings.TrimSpace(c.Experiment.Phase); phase != "" {
			return phase
		}
	}
	if c.State != nil {
		return strings.TrimSpace(c.State.Phase)
	}
	return ""
}

// phaseKey is the Phase name without a snapshot pin or image version.
func phaseKey(raw string) string {
	raw = strings.TrimSpace(raw)
	if i := strings.Index(raw, "@"); i >= 0 {
		raw = raw[:i]
	}
	if i := strings.Index(raw, ":"); i >= 0 {
		raw = raw[:i]
	}
	return strings.ToLower(raw)
}

// beamMatchesPhase reports whether a listed Beam can be reused for want.
// An empty want is the stock image, including listings that omit the phase
// and the built-in default image. A pinned want matches only that same ref.
func beamMatchesPhase(have, want string) bool {
	want = strings.TrimSpace(want)
	if want == "" {
		key := phaseKey(have)
		return key == "" || key == "default"
	}
	if strings.Contains(want, "@") {
		return strings.EqualFold(strings.TrimSpace(have), want)
	}
	return phaseKey(have) == phaseKey(want)
}

// beamsForPhase returns the Beams a run may reuse as researchers: the same
// image, and only researcherRole. A Beam made without --roles (the controller,
// or one made by hand) holds every role of its owner.
func beamsForPhase(live []core.Beam, phase string) []core.Beam {
	out := make([]core.Beam, 0, len(live))
	for _, b := range live {
		if beamMatchesPhase(b.Phase, phase) && slices.Equal(b.Roles, []string{researcherRole}) {
			out = append(out, b)
		}
	}
	return out
}

// stampCreatedPhase fills in the phase on Beams this process just created
// when the listing does not report one yet.
func stampCreatedPhase(live []core.Beam, created map[string]struct{}, phase string) []core.Beam {
	phase = strings.TrimSpace(phase)
	if phase == "" || len(created) == 0 {
		return live
	}
	out := append([]core.Beam(nil), live...)
	for i, b := range out {
		if strings.TrimSpace(b.Phase) != "" {
			continue
		}
		if _, ok := created[b.UUID]; ok {
			out[i].Phase = phase
			continue
		}
		if b.Alias != "" {
			if _, ok := created[b.Alias]; ok {
				out[i].Phase = phase
			}
		}
	}
	return out
}

func defaultPhaseFile() (string, error) {
	var candidates []string
	if root, err := core.FindRepoRoot(); err == nil {
		candidates = append(candidates, filepath.Join(root, "deploy", "phase.yaml"))
	}
	candidates = append(candidates, filepath.Join("deploy", "phase.yaml"))
	for _, path := range candidates {
		info, err := os.Stat(path)
		if err == nil && !info.IsDir() {
			return path, nil
		}
	}
	return "", fmt.Errorf("deploy/phase.yaml was not found; pass the path to a phase file")
}

// ApplyPhase creates or updates Phases from a YAML file via tsh phase apply.
func (c *Supervisor) ApplyPhase(ctx context.Context, path string) error {
	if c == nil || c.Client == nil {
		return fmt.Errorf("phase apply needs a Teleport client")
	}
	path = strings.TrimSpace(path)
	if path == "" {
		found, err := defaultPhaseFile()
		if err != nil {
			return err
		}
		path = found
	}
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("phase file: %w", err)
	}
	if info.IsDir() {
		return fmt.Errorf("phase file %s is a directory", path)
	}
	if err := c.preflight(ctx); err != nil {
		return err
	}
	ui.Active.Info("Applying Beam phase from %s", path)
	res, err := c.Client.RunConsole(ctx, []string{"phase", "apply", "-f", path}, phaseApplyTimeout)
	if err != nil || res.Code != 0 {
		wrapped := tshCmdErr("tsh phase apply", res, err)
		blob := strings.ToLower(wrapped.Error())
		if strings.Contains(blob, `got "phase"`) || strings.Contains(blob, "unknown command") {
			return fmt.Errorf("%w; phases need tsh 18.11.9 or newer", wrapped)
		}
		return wrapped
	}
	ui.Active.Info("Phase apply finished. Start Beams from it with --phase or an experiment phase field.")
	return nil
}
