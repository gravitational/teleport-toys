package swarm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/core"
	"github.com/gravitational/teleport-toys/beams-swarm/internal/ui"
)

const (
	remoteGuestBin      = "/home/beams/swarm/swarm-guest"
	remoteGuestUpload   = "/home/beams/swarm/swarm-guest.upload"
	guestBinAttempts    = 3
	guestBinCopyTimeout = 3 * time.Minute
)

func beamResource(m Member, op, done string) ui.Resource {
	name := strings.TrimSpace(m.Alias)
	if name == "" {
		name = m.ShortUUID()
	}
	return ui.Resource{ID: m.UUID, Type: "Beam", Name: name, Operation: op, Done: done, Created: m.Beam.Created, Expires: m.LifetimeEnd()}
}

func (c *Supervisor) ownedPool() []core.Beam {
	if c == nil || c.State == nil {
		return nil
	}
	out := make([]core.Beam, 0, len(c.State.Beams))
	for _, m := range c.State.Beams {
		out = append(out, m.Beam)
	}
	return out
}

func (c *Supervisor) pushGuest(ctx context.Context) error {
	roster := c.agents()
	if len(roster) == 0 {
		return fmt.Errorf("empty roster")
	}
	if _, err := buildGuestBinary("amd64"); err != nil {
		return err
	}
	want := len(roster)
	resources := make([]ui.Resource, len(roster))
	for i, m := range roster {
		resources[i] = beamResource(m, "installing", "ready")
	}
	p := ui.Active.BeginProgress(fmt.Sprintf("Researchers (%d desired)", want), resources, ui.ProgressOptions{Started: c.provisionStarted})
	defer p.Close()
	pending := roster
	// One replacement round: a Beam set that keeps failing must not keep buying VMs.
	for round := 0; ; round++ {
		failed, err := c.installMembers(ctx, p, pending)
		if err != nil {
			return err
		}
		if len(failed) == 0 {
			return ctx.Err()
		}
		if round > 0 {
			return fmt.Errorf("runtime install failed on %s after replacing failed Beams once", strings.Join(memberNames(failed), ", "))
		}
		next, swapErr := c.scheduleReplacements(ctx, p, failed, nil)
		if swapErr != nil {
			return swapErr
		}
		pending = next
	}
}

func (c *Supervisor) installMembers(ctx context.Context, p *ui.Progress, roster []Member) ([]Member, error) {
	if len(roster) == 0 {
		return nil, fmt.Errorf("empty roster")
	}
	snap := *c.State
	if c.Run != nil && len(c.Run.Members) > 0 {
		snap.Beams = c.Run.Members
	} else {
		snap.Beams = roster
	}
	rosterPath, err := writeRoster(&snap, c.Client.User)
	if err != nil {
		return nil, err
	}
	defer os.Remove(rosterPath)
	var (
		wg     sync.WaitGroup
		mu     sync.Mutex
		failed []Member
		sem    = make(chan struct{}, max(min(beamIOLimit, len(roster)), 1))
	)
	for _, m := range roster {
		m := m
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := acquireBeamSlot(ctx, sem); err != nil {
				p.Finish(m.UUID, "", "", err)
				mu.Lock()
				failed = append(failed, m)
				mu.Unlock()
				return
			}
			defer func() { <-sem }()
			arch, err := c.pushGuestMember(ctx, m, rosterPath, func(stage string) { p.Start(m.UUID, stage) })
			p.Finish(m.UUID, "", beamInstallDetail(m, arch), err)
			if err != nil {
				mu.Lock()
				failed = append(failed, m)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if ctx.Err() != nil && len(failed) == 0 {
		return nil, ctx.Err()
	}
	return failed, nil
}

func (c *Supervisor) scheduleReplacements(ctx context.Context, p *ui.Progress, failed []Member, skip map[string]struct{}) ([]Member, error) {
	if skip == nil {
		skip = map[string]struct{}{}
	}
	for _, f := range failed {
		if id := strings.TrimSpace(f.UUID); id != "" {
			skip[id] = struct{}{}
		}
	}
	if c == nil || c.Run == nil || c.State == nil || len(failed) == 0 {
		names := memberNames(failed)
		if len(names) == 0 {
			return nil, fmt.Errorf("runtime install failed")
		}
		return nil, fmt.Errorf("runtime install failed on %s", strings.Join(names, ", "))
	}
	usable := make([]core.Beam, 0)
	for _, b := range beamsForPhase(unusedOwned(c.Run.Members, c.ownedPool(), c.Run.Lab), c.phaseForNewBeam()) {
		if _, bad := skip[b.UUID]; bad {
			continue
		}
		usable = append(usable, b)
	}
	need := len(failed)
	chosen := usable
	if len(chosen) > need {
		chosen = chosen[:need]
	}
	if still := need - len(chosen); still > 0 {
		created, _ := c.createBeamsOn(ctx, p, still)
		for _, b := range created {
			chosen = append(chosen, b)
			c.State.Beams = append(c.State.Beams, Member{Beam: b, Created: true})
		}
	}
	if len(chosen) < need {
		return nil, fmt.Errorf("need %d ready researchers; failed on %s and no Beam could be scheduled", len(c.Run.Members), strings.Join(memberNames(failed), ", "))
	}
	chosen = chosen[:need]
	newRoster := append([]Member(nil), c.Run.Members...)
	replacements := make([]Member, 0, need)
	drop := make([]string, 0, need)
	add := make([]core.Beam, 0, need)
	for i, f := range failed {
		sp := chosen[i]
		replaced := false
		for j := range newRoster {
			if newRoster[j].UUID == f.UUID || (f.Alias != "" && newRoster[j].Alias == f.Alias) {
				newRoster[j] = Member{Beam: sp}
				replaced = true
				break
			}
		}
		if !replaced {
			newRoster = append(newRoster, Member{Beam: sp})
		}
		if key := strings.TrimSpace(f.Alias); key != "" {
			drop = append(drop, key)
		}
		add = append(add, sp)
		replacements = append(replacements, Member{Beam: sp})
		if !p.Has(sp.UUID) {
			p.Add([]ui.Resource{beamResource(Member{Beam: sp}, "installing", "ready")})
		}
		ui.Active.Warn("%s failed; scheduled %s", f.Alias, sp.Alias)
	}
	if err := withLeases(func(b *leaseBook) error {
		for _, key := range drop {
			delete(b.Beams, key)
		}
		return b.claim(c.Run.ID, add)
	}); err != nil {
		return nil, err
	}
	c.Run.Members = newRoster
	if rec, err := c.Run.LoadRecord(); err == nil {
		rec.Members = newRoster
		_ = c.Run.SaveRecord(rec)
	}
	return replacements, nil
}

func (c *Supervisor) pushGuestMember(ctx context.Context, m Member, rosterPath string, reporters ...func(string)) (string, error) {
	if err := c.refuseForeignRun(ctx, m); err != nil {
		return "", err
	}
	report := stageReporter(reporters)
	report("detecting CPU architecture")
	arch, err := c.guestArch(ctx, m.Alias)
	if err != nil {
		return "", err
	}
	report("preparing linux/" + arch + " runtime (shared build cache)")
	bin, err := buildGuestBinary(arch)
	if err != nil {
		return "", err
	}
	report("preparing workspace · " + arch)
	if res, err := c.Client.Run(ctx, []string{"beams", "exec", m.Alias, "--", "mkdir", "-p", "/home/beams/swarm/work"}, 60*time.Second); err != nil || res.Code != 0 {
		return "", tshCmdErr("prepare workspace", res, err)
	}
	report("copying roster · " + arch)
	if res, err := c.Client.Run(ctx, []string{"beams", "scp", rosterPath, m.Alias + ":/home/beams/swarm/roster.json"}, 60*time.Second); err != nil || res.Code != 0 {
		return "", tshCmdErr("scp roster", res, err)
	}
	if err := c.installGuestBinary(ctx, m.Alias, bin, report); err != nil {
		return "", err
	}
	report("writing researcher identity · " + arch)
	if err := c.seedIdentity(ctx, m, "", "", CheckSet{}); err != nil {
		return "", err
	}
	return arch, nil
}

func beamInstallDetail(m Member, arch string) string {
	var parts []string
	if arch != "" {
		parts = append(parts, arch)
	}
	if region := strings.TrimSpace(m.Region); region != "" {
		parts = append(parts, region)
	}
	return strings.Join(parts, " · ")
}

func stageReporter(reporters []func(string)) func(string) {
	return func(stage string) {
		for _, report := range reporters {
			if report != nil {
				report(stage)
			}
		}
	}
}

func (c *Supervisor) installGuestBinary(ctx context.Context, alias, binPath string, reporters ...func(string)) error {
	report := stageReporter(reporters)
	report("checking installed runtime checksum")
	sum, err := fileSHA256(binPath)
	if err != nil {
		return err
	}
	if got, err := c.remoteSHA256(ctx, alias, remoteGuestBin); err == nil && got == sum {
		report("reusing matching runtime")
		return c.installGuestCommand(ctx, alias)
	}
	var last error
	for attempt := 1; attempt <= guestBinAttempts; attempt++ {
		if attempt > 1 {
			wait := time.Duration(attempt) * time.Second
			report(fmt.Sprintf("retrying runtime upload in %s · attempt %d/%d", wait, attempt, guestBinAttempts))
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(wait):
			}
		}
		report(fmt.Sprintf("uploading runtime · attempt %d/%d", attempt, guestBinAttempts))
		res, err := c.Client.Run(ctx, []string{"beams", "scp", binPath, alias + ":" + remoteGuestUpload}, guestBinCopyTimeout)
		if err != nil || res.Code != 0 {
			last = tshCmdErr("scp swarm-guest", res, err)
			continue
		}
		report("verifying uploaded runtime checksum")
		got, herr := c.remoteSHA256(ctx, alias, remoteGuestUpload)
		if herr != nil || got != sum {
			if herr != nil {
				last = fmt.Errorf("scp swarm-guest: checksum: %w", herr)
			} else {
				last = fmt.Errorf("scp swarm-guest: checksum mismatch")
			}
			continue
		}
		report("installing verified runtime")
		res, err = c.Client.Run(ctx, []string{"beams", "exec", alias, "--", "mv", "-f", remoteGuestUpload, remoteGuestBin}, 30*time.Second)
		if err != nil || res.Code != 0 {
			last = tshCmdErr("install swarm-guest", res, err)
			continue
		}
		if err := c.installGuestCommand(ctx, alias); err != nil {
			last = err
			continue
		}
		return nil
	}
	if last == nil {
		return fmt.Errorf("scp swarm-guest: failed")
	}
	return last
}

func (c *Supervisor) chmodGuest(ctx context.Context, alias, path string) error {
	res, err := c.Client.Run(ctx, []string{"beams", "exec", alias, "--", "chmod", "+x", path}, 30*time.Second)
	if err != nil || res.Code != 0 {
		return tshCmdErr("chmod swarm-guest", res, err)
	}
	return nil
}

func (c *Supervisor) installGuestCommand(ctx context.Context, alias string) error {
	if err := c.chmodGuest(ctx, alias, remoteGuestBin); err != nil {
		return err
	}
	if res, err := c.Client.Run(ctx, []string{"beams", "exec", alias, "--", "mkdir", "-p", "/home/beams/.local/bin"}, 20*time.Second); err != nil || res.Code != 0 {
		return tshCmdErr("prepare guest PATH", res, err)
	}
	if res, err := c.Client.Run(ctx, []string{"beams", "exec", alias, "--", "ln", "-sfn", remoteGuestBin, "/home/beams/.local/bin/swarm-guest"}, 20*time.Second); err != nil || res.Code != 0 {
		return tshCmdErr("link swarm-guest", res, err)
	}
	return nil
}

func (c *Supervisor) remoteSHA256(ctx context.Context, alias, path string) (string, error) {
	res, err := c.Client.Run(ctx, []string{"beams", "exec", alias, "--", "sha256sum", path}, 30*time.Second)
	if err != nil || res.Code != 0 {
		return "", tshCmdErr("sha256sum", res, err)
	}
	sum, ok := parseSHA256(res.Stdout)
	if !ok {
		return "", fmt.Errorf("sha256sum: unexpected output")
	}
	return sum, nil
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func parseSHA256(out string) (string, bool) {
	fields := strings.Fields(out)
	if len(fields) == 0 || len(fields[0]) != 64 {
		return "", false
	}
	return strings.ToLower(fields[0]), true
}

func (c *Supervisor) seedIdentity(ctx context.Context, m Member, goal, experimentID string, checks CheckSet) error {
	if c.State == nil {
		return fmt.Errorf("empty state")
	}
	snap := *c.State
	snap.Beams = c.agents()
	if c.Run != nil {
		snap.LabBeam = c.Run.Lab
	}
	id := snap.identityFor(m, goal)
	id.ExperimentID = strings.TrimSpace(experimentID)
	id.Checks = checks
	id.Diversity = c.diversity()
	if c.Experiment != nil {
		id.Communication = c.Experiment.communication()
		id.Artifacts = c.Experiment.artifactSharing()
		id.Memory = c.Experiment.memoryMode()
		id.MemoryNamespace = c.Experiment.memoryNamespace()
		id.ContextPath = c.Experiment.guestExperimentPath()
		id.ScoreVisibility = c.Experiment.scoreVisibility()
		id.ScorePoints = c.Experiment.passPoints()
		id.HasVerifier = c.Experiment.hasVerifier()
		id.HasExternalVerifier = c.Experiment.hasExternalVerifier()
		id.ReviewRequired = c.Experiment.reviewRequired()
	}
	if c.Run != nil {
		if ctrl, err := c.Run.LoadControl(); err == nil {
			id.Deadline = strings.TrimSpace(ctrl.Deadline)
		}
	}
	applyPerspective(&id, c.agents(), m.Alias, c.perspectiveCatalog())
	if err := c.putGuestJSON(ctx, m, guestIdentityPath, id); err != nil {
		return fmt.Errorf("identity %s: %w", m.Alias, err)
	}
	return nil
}

func (c *Supervisor) execGuest(ctx context.Context, m Member, timeout time.Duration, args ...string) (Result, error) {
	if err := c.requireOwned(m); err != nil {
		return Result{}, err
	}
	argv := append([]string{
		"beams", "exec", m.Alias, "--",
		"env",
		"BEAM_ID=" + m.UUID,
		"BEAM_ALIAS=" + m.Alias,
		"BEAM_HANDLE=" + researcherHandle(m.Alias),
		remoteGuestBin,
	}, args...)
	return c.Client.Run(ctx, argv, timeout)
}

func (c *Supervisor) putGuestJSON(ctx context.Context, m Member, remote string, v any) error {
	if err := c.requireOwned(m); err != nil {
		return err
	}
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp("", "swarm-json-*.json")
	if err != nil {
		return err
	}
	path := f.Name()
	defer os.Remove(path)
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(append(data, '\n')); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if _, err := c.Client.Run(ctx, []string{"beams", "exec", m.Alias, "--", "mkdir", "-p", filepath.Dir(remote)}, 60*time.Second); err != nil {
		return err
	}
	if res, err := c.Client.Run(ctx, []string{"beams", "scp", path, m.Alias + ":" + remote}, 60*time.Second); err != nil || res.Code != 0 {
		return guestRunErr("scp "+remote, res, err)
	}
	return nil
}

func (c *Supervisor) guestArch(ctx context.Context, alias string) (string, error) {
	var last error
	for attempt := 1; attempt <= guestBinAttempts; attempt++ {
		if attempt > 1 {
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(time.Duration(attempt) * 200 * time.Millisecond):
			}
		}
		res, err := c.Client.Run(ctx, []string{"beams", "exec", alias, "--", "uname", "-m"}, 30*time.Second)
		machine := strings.TrimSpace(res.Stdout)
		if err != nil || res.Code != 0 || machine == "" {
			detail := strings.TrimSpace(stripANSI(res.Stderr))
			if detail == "" {
				detail = clip(stripANSI(res.Stdout), 120)
			}
			if err != nil && detail != "" {
				last = fmt.Errorf("uname -m on %s: %w: %s", alias, err, detail)
			} else if err != nil {
				last = fmt.Errorf("uname -m on %s: %w", alias, err)
			} else {
				last = tshCmdErr("uname -m on "+alias, res, err)
			}
			continue
		}
		switch machine {
		case "x86_64", "amd64":
			return "amd64", nil
		case "aarch64", "arm64":
			return "arm64", nil
		default:
			return "", fmt.Errorf("unsupported guest arch %q on %s", machine, alias)
		}
	}
	if last != nil {
		return "", last
	}
	return "", fmt.Errorf("uname -m on %s: empty", alias)
}

func writeRoster(st *State, owner string) (string, error) {
	if strings.TrimSpace(owner) == "" {
		return "", fmt.Errorf("refusing empty roster owner")
	}
	f, err := os.CreateTemp("", "swarm-roster-*.json")
	if err != nil {
		return "", err
	}
	path := f.Name()
	type roster struct {
		Owner string   `json:"owner"`
		Beams []Member `json:"beams"`
	}
	data, err := json.MarshalIndent(roster{Owner: owner, Beams: st.Beams}, "", "  ")
	if err != nil {
		f.Close()
		os.Remove(path)
		return "", err
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		os.Remove(path)
		return "", err
	}
	if _, err := f.Write(append(data, '\n')); err != nil {
		f.Close()
		os.Remove(path)
		return "", err
	}
	if err := f.Close(); err != nil {
		os.Remove(path)
		return "", err
	}
	return path, nil
}

var (
	guestBuildMu   sync.Mutex
	guestBuildPath = map[string]string{}
)

func buildGuestBinary(arch string) (string, error) {
	guestBuildMu.Lock()
	defer guestBuildMu.Unlock()
	if path, ok := guestBuildPath[arch]; ok {
		if _, err := os.Stat(path); err == nil {
			return path, nil
		}
	}
	mod, err := findSwarmModule()
	if !canBuildGuest(mod, err) {
		path, perr := prebuiltGuestBinary(arch)
		if perr != nil {
			if err != nil {
				return "", err
			}
			return "", fmt.Errorf("build swarm-guest linux/%s: no go toolchain or source, and %w", arch, perr)
		}
		guestBuildPath[arch] = path
		return path, nil
	}
	dir := filepath.Join(os.TempDir(), "swarm-guest-build")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	dest := filepath.Join(dir, "swarm-guest-linux-"+arch)
	cmd := exec.Command("go", "build", "-trimpath", "-o", dest, "./cmd/swarm-guest")
	cmd.Dir = mod
	cmd.Env = append(withoutGoEnv(os.Environ()), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0", "GOFLAGS=")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("build swarm-guest linux/%s (host %s/%s): %w: %s", arch, runtime.GOOS, runtime.GOARCH, err, strings.TrimSpace(string(out)))
	}
	guestBuildPath[arch] = dest
	return dest, nil
}

func canBuildGuest(mod string, modErr error) bool {
	if modErr != nil {
		return false
	}
	if _, err := exec.LookPath("go"); err != nil {
		return false
	}
	_, err := os.Stat(filepath.Join(mod, "cmd", "swarm-guest"))
	return err == nil
}

// prebuiltGuestBinary finds swarm-guest-linux-<arch> beside the swarm
// executable, for supervisors (such as a controller Beam) without Go.
func prebuiltGuestBinary(arch string) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	path := filepath.Join(filepath.Dir(exe), "swarm-guest-linux-"+arch)
	if _, err := os.Stat(path); err != nil {
		return "", fmt.Errorf("no prebuilt %s", path)
	}
	return path, nil
}

func withoutGoEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, e := range env {
		if strings.HasPrefix(e, "GOOS=") || strings.HasPrefix(e, "GOARCH=") ||
			strings.HasPrefix(e, "CGO_ENABLED=") || strings.HasPrefix(e, "GOFLAGS=") {
			continue
		}
		out = append(out, e)
	}
	return out
}

func findSwarmModule() (string, error) {
	if root, err := core.FindRepoRoot(); err == nil && isSwarmModule(root) {
		return root, nil
	}
	var starts []string
	if wd, err := os.Getwd(); err == nil {
		starts = append(starts, wd)
	}
	if exe, err := os.Executable(); err == nil {
		starts = append(starts, filepath.Dir(exe))
	}
	for _, start := range starts {
		dir := start
		for {
			if isSwarmModule(dir) {
				return dir, nil
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
	return "", fmt.Errorf("cannot find beam-swarm module; run from the beam-swarm repository")
}

func isSwarmModule(dir string) bool {
	data, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "module github.com/gravitational/teleport-toys/beams-swarm") {
			return true
		}
	}
	return false
}
