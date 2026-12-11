package swarm

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/core"
	"github.com/gravitational/teleport-toys/beams-swarm/internal/ui"
)

type Supervisor struct {
	Client *Client
	State  *State
	// Agents is the desired researcher count for this invocation (CLI/config).
	// Zero means fall back to defaultAgents.
	assigned   map[string]ProviderSpec
	transports map[string]AgentTransportConfig
	Agents     int
	// Experiment is the experiment file.
	Experiment *Experiment
	// RunToken is the per-run synthetic value substituted into ${RUN_TOKEN}.
	RunToken string
	// lab is the fixture session for the current experiment, if setup ran.
	lab *labSession
	// Run is the experiment execution this process is supervising.
	Run *RunContext
	// Trial metadata is optional orchestration metadata for suites/evals.
	Trial            *TrialSpec
	provisionStarted time.Time
	brokerSkip       beamBackoff
}

func (c *Supervisor) handleForAlias(alias string) string {
	alias = strings.TrimSpace(alias)
	if c != nil && c.State != nil {
		for _, m := range c.State.Beams {
			if m.Alias != alias {
				continue
			}
			return researcherHandle(alias)
		}
	}
	return researcherHandle(alias)
}

func New(proxy, user string) (*Supervisor, error) {
	st, err := LoadState()
	if err != nil {
		return nil, err
	}
	if onControllerBeam() {
		if rec, err := LoadSwarmRecord(); err == nil {
			if st.Proxy == "" {
				st.Proxy = rec.Proxy
			}
			if st.Cluster == "" {
				st.Cluster = rec.Cluster
			}
			if st.User == "" {
				st.User = rec.Owner
			}
			if st.Region == "" {
				st.Region = rec.Region
			}
			if st.Phase == "" {
				st.Phase = rec.Phase
			}
		}
	}
	clientProxy := strings.TrimSpace(proxy)
	if clientProxy == "" {
		clientProxy = strings.TrimSpace(st.Proxy)
	}
	return &Supervisor{Client: &Client{Proxy: clientProxy, User: strings.TrimSpace(user)}, State: st}, nil
}

func (c *Supervisor) requireRoster(ctx context.Context) error {
	if err := c.preflight(ctx); err != nil {
		return err
	}
	if strings.TrimSpace(c.Client.User) == "" {
		return fmt.Errorf("refusing empty tsh user")
	}
	live, err := c.liveBeams(ctx)
	if err != nil {
		return err
	}
	byUUID := map[string]core.Beam{}
	for _, b := range live {
		byUUID[b.UUID] = b
	}
	members := c.agents()
	for i, m := range members {
		if strings.TrimSpace(m.Alias) == "" || strings.TrimSpace(m.UUID) == "" {
			return fmt.Errorf("refusing incomplete roster member")
		}
		lb, ok := byUUID[m.UUID]
		if !ok {
			return fmt.Errorf("refusing %s: not in live tsh beams ls", m.Alias)
		}
		m.Beam = lb
		if err := c.requireOwned(m); err != nil {
			return err
		}
		members[i] = m
	}
	if c.Run != nil {
		c.Run.Members = members
	}
	return nil
}

func (c *Supervisor) requireOwned(m Member) error {
	if strings.TrimSpace(m.Alias) == "" || strings.TrimSpace(m.UUID) == "" {
		return fmt.Errorf("refusing incomplete roster member")
	}
	if strings.TrimSpace(m.Owner) == "" {
		return fmt.Errorf("refusing %s: missing owner", m.Alias)
	}
	if !sameOwner(m.Owner, c.Client.User) {
		return fmt.Errorf("refusing %s: owner %s is not %s", m.Alias, m.Owner, c.Client.User)
	}
	return nil
}

func unusedOwned(roster []Member, live []core.Beam, lab LabBeam) []core.Beam {
	on := make(map[string]struct{}, len(roster))
	for _, m := range roster {
		if uuid := strings.TrimSpace(m.UUID); uuid != "" {
			on[uuid] = struct{}{}
		}
	}
	out := make([]core.Beam, 0)
	for _, b := range live {
		if strings.TrimSpace(b.UUID) == "" || sameLabBeam(b.UUID, b.Alias, lab) {
			continue
		}
		if _, ok := on[b.UUID]; ok {
			continue
		}
		out = append(out, b)
	}
	return out
}

func memberNames(ms []Member) []string {
	names := make([]string, 0, len(ms))
	for _, m := range ms {
		if alias := strings.TrimSpace(m.Alias); alias != "" {
			names = append(names, alias)
			continue
		}
		names = append(names, m.ShortUUID())
	}
	return names
}

func clusterFromProxy(proxy string) string {
	host, _, _ := strings.Cut(strings.TrimSpace(proxy), ":")
	if host == "" {
		return proxy
	}
	return host
}

func (c *Supervisor) Doctor(ctx context.Context) error {
	if _, err := exec.LookPath("tsh"); err != nil {
		return fmt.Errorf("tsh is not on PATH")
	}
	ui.Active.Banner("Swarm", "")
	if err := c.preflight(ctx); err != nil {
		return err
	}
	live, err := c.listOwned(ctx)
	if err != nil {
		return err
	}
	ui.Active.Section("Beams")
	ui.Active.Table(tshBeamHeaders(), tshBeamRows(live))
	ui.Active.Field("Owned", fmt.Sprintf("%d", len(live)))
	ui.Active.Field("Models", strings.Join(availableProviders(), ", ")+" (preinstalled on Beams)")
	ui.Active.Info("swarm run prepares the researchers an experiment needs.")
	return nil
}

func (c *Supervisor) Status(ctx context.Context) error {
	ui.Active.Banner("Swarm", "same-owner beam researchers")
	if err := c.preflight(ctx); err != nil {
		return err
	}
	ui.Active.Field("Proxy", c.Client.Proxy)
	want := c.desiredAgents()
	ui.Active.Field("Researchers", fmt.Sprintf("%d / %d", len(c.State.agents()), want))
	live, err := c.listOwned(ctx)
	if err != nil {
		return err
	}
	rows := statusBeamRows(c.State.Beams, live)
	ui.Active.Section("Beams")
	ui.Active.Table(tshBeamHeaders(), rows)
	if len(rows) == 0 {
		ui.Info("No Beams. swarm run creates the researchers an experiment needs.")
	}
	return nil
}

func tshBeamHeaders() []string {
	return []string{"ID", "URL", "Region", "Expires"}
}

func tshBeamRows(live []core.Beam) [][]string {
	rows := make([][]string, 0, len(live))
	for _, b := range live {
		rows = append(rows, tshBeamCells(b))
	}
	return rows
}

func statusBeamRows(roster []Member, live []core.Beam) [][]string {
	seen := map[string]struct{}{}
	rows := make([][]string, 0, len(live)+len(roster))
	for _, b := range live {
		rows = append(rows, tshBeamCells(b))
		markBeamSeen(seen, b)
	}
	for _, m := range roster {
		if beamSeen(seen, m.Beam) {
			continue
		}
		rows = append(rows, tshBeamCells(m.Beam))
	}
	return rows
}

func markBeamSeen(seen map[string]struct{}, b core.Beam) {
	if id := strings.TrimSpace(b.UUID); id != "" {
		seen[id] = struct{}{}
	}
	if id := strings.TrimSpace(b.Alias); id != "" {
		seen[id] = struct{}{}
	}
}

func beamSeen(seen map[string]struct{}, b core.Beam) bool {
	if id := strings.TrimSpace(b.UUID); id != "" {
		if _, ok := seen[id]; ok {
			return true
		}
	}
	if id := strings.TrimSpace(b.Alias); id != "" {
		if _, ok := seen[id]; ok {
			return true
		}
	}
	return false
}

func tshBeamCells(b core.Beam) []string {
	id := strings.TrimSpace(b.Alias)
	if id == "" {
		id = strings.TrimSpace(b.UUID)
	}
	return []string{tshDash(id), tshDash(b.URL), tshDash(b.Region), formatTshExpires(b.Expires)}
}

func tshDash(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "-"
	}
	return s
}

func formatTshExpires(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.UTC().Format(time.RFC3339)
}

const (
	defaultAgents = 2
	minAgents     = 1
	maxAgents     = 32
)

func ValidateAgents(n int) error {
	if n < minAgents || n > maxAgents {
		return fmt.Errorf("agents must be between %d and %d", minAgents, maxAgents)
	}
	return nil
}

func clampAgents(n int) int {
	if n < minAgents {
		return defaultAgents
	}
	if n > maxAgents {
		return maxAgents
	}
	return n
}

func rosterSize(agents int) int {
	return clampAgents(agents)
}

func (c *Supervisor) desiredAgents() int {
	if c == nil {
		return defaultAgents
	}
	if c.Agents > 0 {
		return clampAgents(c.Agents)
	}
	return defaultAgents
}

func (c *Supervisor) Adopt(ctx context.Context) error {
	c.provisionStarted = time.Now()
	if _, err := CleanStaleLeases(); err != nil {
		return err
	}
	if err := ui.Active.RunStage(1, 2, "Teleport session", func() (string, error) { return "", c.preflight(ctx) }); err != nil {
		return err
	}
	c.cleanupBeforeClaim(ctx)
	var live []core.Beam
	if err := ui.Active.RunStage(2, 2, "Beam inventory", func() (string, error) {
		var err error
		live, err = c.listOwned(ctx)
		return fmt.Sprintf("%d owned Beams", len(live)), err
	}); err != nil {
		return err
	}
	if c.Run == nil {
		return fmt.Errorf("adopt requires a run")
	}
	wantAgents := c.desiredAgents()
	wantRoster := rosterSize(wantAgents)
	phase := c.phaseForNewBeam()
	if phase != "" {
		ui.Active.Field("Phase", phase)
	}
	book, err := loadLeases()
	if err != nil {
		return err
	}
	lab := c.Run.Lab
	usable := beamsForPhase(live, phase)
	free := book.available(usable, c.Run.ID, lab)
	labLive := labBeamIsLive(live, lab)
	plant := c.needsLabBeam()
	rosterAdds, addLabBeam := planProvision(len(free), wantRoster, labLive, plant)
	ui.Active.Field("Need", fmt.Sprintf("%d researchers", wantRoster))
	ui.Active.Field("Found", fmt.Sprintf("%d usable Beams", len(free)))
	if leased := len(usable) - len(free); leased > 0 {
		ui.Active.Field("Held", fmt.Sprintf("%d owned Beams leased by other live runs", leased))
	}
	if rosterAdds > 0 {
		ui.Active.Field("Creating", fmt.Sprintf("%d beams", rosterAdds))
	}
	created := map[string]struct{}{}
	total := rosterAdds
	if addLabBeam {
		total++
	}
	if total > 0 {
		beams, err := c.createBeams(ctx, total)
		if err != nil {
			return err
		}
		for _, b := range beams[:rosterAdds] {
			created[b.UUID] = struct{}{}
			if b.Alias != "" {
				created[b.Alias] = struct{}{}
			}
		}
		if addLabBeam {
			labBeam := beams[rosterAdds]
			created[labBeam.UUID] = struct{}{}
			if labBeam.Alias != "" {
				created[labBeam.Alias] = struct{}{}
			}
			c.plantLabBeam(labBeam)
		}
		// Refresh ownership once for the whole pool, not once per create.
		if err := ui.Active.RunStage(1, 1, "Beam inventory", func() (string, error) {
			var err error
			live, err = c.listOwned(ctx)
			return fmt.Sprintf("%d owned Beams", len(live)), err
		}); err != nil {
			return err
		}
		live = stampCreatedPhase(live, created, phase)
	}
	book, err = loadLeases()
	if err != nil {
		return err
	}
	usable = beamsForPhase(live, phase)
	free = book.available(usable, c.Run.ID, c.Run.Lab)
	if len(free) < wantRoster {
		return fmt.Errorf("need %d free beams, found %d", wantRoster, len(free))
	}
	chosen := free[:wantRoster]
	claim := append([]core.Beam{}, chosen...)
	if c.Run.Lab.Alias != "" || c.Run.Lab.UUID != "" {
		claim = append(claim, core.Beam{Alias: c.Run.Lab.Alias, UUID: c.Run.Lab.UUID, URL: c.Run.Lab.URL})
	}
	if err := withLeases(func(b *leaseBook) error {
		still := b.available(usable, c.Run.ID, c.Run.Lab)
		if len(still) < wantRoster {
			return fmt.Errorf("need %d free beams, found %d", wantRoster, len(still))
		}
		pick := still[:wantRoster]
		chosen = pick
		claim = append([]core.Beam{}, pick...)
		if c.Run.Lab.Alias != "" || c.Run.Lab.UUID != "" {
			claim = append(claim, core.Beam{Alias: c.Run.Lab.Alias, UUID: c.Run.Lab.UUID, URL: c.Run.Lab.URL})
		}
		return b.claim(c.Run.ID, claim)
	}); err != nil {
		return err
	}
	roster := make([]Member, 0, len(chosen))
	for _, b := range chosen {
		roster = append(roster, Member{Beam: b})
	}
	markCreated(roster, created)
	c.Run.Members = roster
	if err := c.Run.PatchRecord(func(rec *RunRecord) error {
		rec.Members = roster
		rec.LabBeam = c.Run.Lab
		if rec.Agents == 0 {
			rec.Agents = wantAgents
		}
		return nil
	}); err != nil {
		return err
	}
	pool := make([]Member, 0, len(live))
	for _, b := range live {
		pool = append(pool, Member{Beam: b})
	}
	c.State.Beams = pool
	c.State.Agents = 0
	c.State.User = c.Client.User
	c.State.Proxy = c.Client.Proxy
	saved := *c.State
	saved.LabBeam = LabBeam{}
	if err := saved.Save(); err != nil {
		return err
	}
	ui.Active.Field("Roster", fmt.Sprintf("%d researchers", len(roster)))
	if c.Run.Lab.Alias != "" || c.Run.Lab.UUID != "" {
		ui.Active.Field("Lab beam", strings.TrimSpace(c.Run.Lab.Alias+" "+c.Run.Lab.ShortUUID()))
	}
	if n := len(unusedOwned(roster, live, c.Run.Lab)); n > 0 {
		ui.Active.Field("Unused live", fmt.Sprintf("%d owned beams not on this run", n))
	}
	return nil
}

func planProvision(liveRoster, wantRoster int, labBeamLive, plantLabBeam bool) (rosterAdds int, addLabBeam bool) {
	if wantRoster < minAgents {
		wantRoster = rosterSize(defaultAgents)
	}
	if liveRoster < wantRoster {
		rosterAdds = wantRoster - liveRoster
	}
	// A target beam is created when the experiment needs one and that beam
	// is not already live. Surplus beams are not used as the target.
	if plantLabBeam && !labBeamLive {
		addLabBeam = true
	}
	return rosterAdds, addLabBeam
}

func labBeamIsLive(live []core.Beam, lab LabBeam) bool {
	uuid := strings.TrimSpace(lab.UUID)
	alias := strings.TrimSpace(lab.Alias)
	if uuid == "" && alias == "" {
		return false
	}
	for _, b := range live {
		if uuid != "" && b.UUID == uuid {
			return true
		}
		if alias != "" && b.Alias == alias {
			return true
		}
	}
	return false
}

func markCreated(roster []Member, created map[string]struct{}) {
	if len(created) == 0 {
		return
	}
	for i, m := range roster {
		if _, ok := created[m.UUID]; ok {
			roster[i].Created = true
			continue
		}
		if m.Alias != "" {
			if _, ok := created[m.Alias]; ok {
				roster[i].Created = true
			}
		}
	}
}

// Beams tenants allow 5 new VMs per minute. On "limit exceeded", retry
// quickly so a create succeeds as soon as the window opens.
var beamCreateBackoff = 2 * time.Second

const beamCreateLimitTries = 60

func beamCreateRateLimited(stdout, stderr string, err error) bool {
	blob := strings.ToLower(stripANSI(stdout + "\n" + stderr))
	if err != nil {
		blob += "\n" + strings.ToLower(stripANSI(err.Error()))
	}
	return strings.Contains(blob, "limit exceeded") || strings.Contains(blob, "try again later")
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// researcherRole is the only role a researcher Beam may hold.
const researcherRole = "swarm-researcher"

func (c *Supervisor) addBeamRequest(ctx context.Context, login bool, rename func(string)) (core.Beam, Result, error) {
	args := []string{"beams", "add", "--no-console", "--format=json"}
	// A run creates researcher Beams; without --roles a Beam holds every role
	// of its owner. The controller and its successor (no run) keep them.
	if c.Run != nil {
		args = append(args, "--roles="+researcherRole)
	}
	phase := c.phaseForNewBeam()
	if phase != "" {
		if err := ValidatePhaseRef(phase); err != nil {
			return core.Beam{}, Result{}, err
		}
		args = append(args, "--phase="+phase)
	}
	if c.State != nil {
		if region := strings.TrimSpace(c.State.Region); region != "" {
			args = append(args, "--region="+region)
		}
	}
	res, err := c.Client.Run(ctx, args, 4*time.Minute)
	if sessionNeedsLogin(res.Stdout, res.Stderr) {
		if !login {
			return core.Beam{}, res, fmt.Errorf("%w: %v", errCreateSessionExpired, tshCmdErr("tsh beams add", res, err))
		}
		if err := c.offerLogin(ctx); err != nil {
			return core.Beam{}, res, err
		}
		res, err = c.Client.Run(ctx, args, 4*time.Minute)
	}
	if err != nil || res.Code != 0 {
		return core.Beam{}, res, tshCmdErr("tsh beams add", res, err)
	}
	parsed, perr := parseBeamAdd(res.Stdout, res.Stderr)
	if perr != nil {
		if err != nil {
			return core.Beam{}, res, tshCmdErr("tsh beams add", res, err)
		}
		return core.Beam{}, res, perr
	}
	if parsed.Owner == "" {
		parsed.Owner = c.Client.User
	}
	if rename != nil {
		rename(parsed.Alias)
	}
	if parsed.Alias == "" || parsed.UUID == "" {
		return core.Beam{}, res, fmt.Errorf("tsh beams add: missing alias/uuid")
	}
	if parsed.Phase == "" {
		parsed.Phase = phase
	}
	return parsed, res, nil
}

func parseBeamAdd(stdout, stderr string) (core.Beam, error) {
	raw := extractJSON(strings.TrimSpace(stdout))
	if !strings.Contains(raw, "{") {
		raw = extractJSON(strings.TrimSpace(stderr))
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return core.Beam{}, fmt.Errorf("parse tsh beams add: %w", err)
	}
	b := core.BeamFromJSON(m)
	if b.UUID == "" {
		b.UUID = b.Alias
	}
	if b.Alias == "" {
		b.Alias = b.UUID
	}
	if b.Alias == "" || b.UUID == "" {
		return core.Beam{}, fmt.Errorf("parse tsh beams add: missing id")
	}
	return b, nil
}

func (c *Supervisor) plantLabBeam(b core.Beam) {
	lab := LabBeam{Alias: b.Alias, UUID: b.UUID, URL: b.URL}
	if c.Run != nil {
		c.Run.Lab = lab
	}
	if c.State != nil {
		c.State.LabBeam = lab
	}
}

func (c *Supervisor) offerLogin(ctx context.Context) error {
	if c == nil || c.Client == nil {
		return fmt.Errorf("no teleport client")
	}
	if c.Client.transport != nil {
		_, err := c.Client.Run(ctx, []string{"login"}, 2*time.Minute)
		return err
	}
	resume := ui.Active.PauseProgress()
	defer resume()
	proxy := strings.TrimSpace(c.Client.Proxy)
	user := strings.TrimSpace(c.Client.User)
	if proxy == "" {
		proxy = "your cluster"
	}
	argv := []string{"tsh", "login"}
	if user != "" {
		argv = append(argv, "--user="+user)
	}
	argv = core.PinTshArgv(argv, c.Client.Proxy, "")
	if !ui.StdinIsTerminal() {
		home := c.Client.tshHome()
		cmd := "tsh login --proxy=" + proxy
		if user != "" {
			cmd += " --user=" + user
		}
		if home != "" {
			cmd = "TELEPORT_HOME=" + home + " " + cmd
		}
		ui.Active.Info("Log in with: %s", cmd)
		return fmt.Errorf("the Teleport session for %s has expired; log in with: %s: %w", proxy, cmd, ui.ErrUserCancelled)
	}
	if user != "" {
		ui.Active.Info("Logging in as %s on %s", user, proxy)
	} else {
		ui.Active.Info("Logging in to %s", proxy)
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	if env, err := c.Client.tshEnv(); err == nil {
		cmd.Env = env
	}
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("tsh login: %w", err)
	}
	return nil
}

func (c *Supervisor) preflight(ctx context.Context) error {
	if c == nil || c.Client == nil {
		return fmt.Errorf("no Teleport client")
	}
	profile, err := c.Client.DiscoverTeleportProfile(ctx)
	if err != nil {
		if strings.TrimSpace(c.Client.Proxy) == "" {
			return fmt.Errorf("Teleport is not signed in: %w; run tsh login first", err)
		}
		if loginErr := c.offerLogin(ctx); loginErr != nil {
			return loginErr
		}
		profile, err = c.Client.DiscoverTeleportProfile(ctx)
		if err != nil {
			return fmt.Errorf("Teleport profile unavailable after login: %w", err)
		}
	}
	c.Client.Proxy = profile.Proxy
	c.Client.User = profile.User
	if c.State != nil {
		c.State.Proxy = profile.Proxy
		c.State.Cluster = profile.Cluster
		c.State.User = profile.User
		c.State.Roles = append([]string(nil), profile.Roles...)
	}
	ui.Active.Session(profile.Cluster, profile.User)
	return nil
}

func (c *Supervisor) liveBeams(ctx context.Context) ([]core.Beam, error) {
	return c.listedBeams(ctx, false)
}

func (c *Supervisor) listedBeams(ctx context.Context, includeController bool) ([]core.Beam, error) {
	res, err := c.Client.Run(ctx, []string{"beams", "ls", "--format=json"}, 60*time.Second)
	if sessionNeedsLogin(res.Stdout, res.Stderr) {
		if err := c.offerLogin(ctx); err != nil {
			return nil, err
		}
		res, err = c.Client.Run(ctx, []string{"beams", "ls", "--format=json"}, 60*time.Second)
	}
	if err != nil && res.Stdout == "" {
		return nil, tshCmdErr("tsh beams ls", res, err)
	}
	var raw []map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(res.Stdout)), &raw); err != nil {
		return nil, fmt.Errorf("parse tsh beams ls: %w", err)
	}
	// Also hide every controller swarm.json names: near expiry the successor
	// (and, after promotion, the old primary) is live but is not this host.
	rec, err := LoadSwarmRecord()
	if err != nil {
		return nil, err
	}
	controllers := []string{rec.Beam, rec.BeamUUID, rec.Successor, rec.SuccessorUUID, rec.Predecessor, rec.PredecessorUUID}
	var beams []core.Beam
	for _, item := range raw {
		b := core.BeamFromJSON(item)
		if b.Alias == "" || b.UUID == "" {
			continue
		}
		if !includeController && isControllerBeam(b, controllers...) {
			continue
		}
		beams = append(beams, b)
	}
	return beams, nil
}

// isControllerBeam reports whether b hosts this supervisor, or is one of the
// also IDs. A supervisor must never claim, reset or delete a controller Beam.
// Beams set BEAM_ALIAS and BEAM_ID; SWARM_CONTROLLER_BEAM overrides them and
// the hostname is a last resort.
func isControllerBeam(b core.Beam, also ...string) bool {
	ids := append([]string{os.Getenv("SWARM_CONTROLLER_BEAM"), os.Getenv("BEAM_ALIAS"), os.Getenv("BEAM_ID")}, also...)
	if host, err := os.Hostname(); err == nil {
		ids = append(ids, host)
	}
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id != "" && (strings.EqualFold(id, b.Alias) || strings.EqualFold(id, b.UUID)) {
			return true
		}
	}
	return false
}

func supervisorHost() string {
	for _, env := range []string{"SWARM_CONTROLLER_BEAM", "BEAM_ALIAS"} {
		if id := strings.TrimSpace(os.Getenv(env)); id != "" {
			return "Beam " + id
		}
	}
	return "laptop"
}

func (c *Supervisor) listOwned(ctx context.Context) ([]core.Beam, error) {
	live, err := c.liveBeams(ctx)
	if err != nil {
		return nil, err
	}
	var beams []core.Beam
	for _, b := range live {
		if strings.TrimSpace(b.Owner) == "" {
			return nil, fmt.Errorf("refusing: beam %s has no owner", b.Alias)
		}
		if !sameOwner(b.Owner, c.Client.User) {
			return nil, fmt.Errorf("refusing: beam %s owner %s is not %s", b.Alias, b.Owner, c.Client.User)
		}
		beams = append(beams, b)
	}
	return beams, nil
}
