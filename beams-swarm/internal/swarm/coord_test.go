package swarm

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/core"
)

func TestTshBeamTableMatchesNativeColumns(t *testing.T) {
	headers := tshBeamHeaders()
	if strings.Join(headers, " ") != "ID URL Region Expires" {
		t.Fatalf("headers %v", headers)
	}
	exp := time.Date(2026, 10, 2, 13, 39, 56, 0, time.UTC)
	live := []core.Beam{{
		Alias: "dawn-trail", UUID: "u-dawn", URL: "https://dawn.example",
		Region: "eu-central-1", Expires: exp,
	}}
	roster := []Member{
		{Beam: live[0]},
		{Beam: core.Beam{Alias: "missing-beam", UUID: "u-miss"}},
	}
	rows := statusBeamRows(roster, live)
	if len(rows) != 2 {
		t.Fatalf("rows %d: %v", len(rows), rows)
	}
	if got := strings.Join(rows[0], " "); got != "dawn-trail https://dawn.example eu-central-1 2026-10-02T13:39:56Z" {
		t.Fatalf("live row %q", got)
	}
	if got := strings.Join(rows[1], " "); got != "missing-beam - - -" {
		t.Fatalf("missing row %q", got)
	}
	if n := len(tshBeamRows(nil)); n != 0 {
		t.Fatalf("empty live %d", n)
	}
}

func TestUnusedOwnedSkipsRosterAndLab(t *testing.T) {
	roster := []Member{{Beam: core.Beam{UUID: "uuid-kept"}}}
	live := []core.Beam{
		{UUID: "uuid-kept"},
		{UUID: "uuid-spare"},
		{Alias: "flag", UUID: "uuid-flag"},
		{},
	}
	for _, lab := range []LabBeam{{UUID: "uuid-flag"}, {Alias: "flag"}} {
		left := unusedOwned(roster, live, lab)
		if len(left) != 1 || left[0].UUID != "uuid-spare" {
			t.Fatalf("unused %+v", left)
		}
	}
}

func TestPlanProvision(t *testing.T) {
	want3 := rosterSize(defaultAgents)
	want9 := rosterSize(8)
	cases := []struct {
		name         string
		live         int
		want         int
		labBeamLive  bool
		plantLabBeam bool
		adds         int
		addLabBeam   bool
	}{
		{"from scratch", 0, want3, false, true, 2, true},
		{"one live", 1, want3, false, true, 1, true},
		{"exact roster missing flag", 2, want3, false, true, 0, true},
		{"exact roster with flag", 2, want3, true, true, 0, false},
		{"surplus missing flag creates beam", 10, want3, false, true, 0, true},
		{"surplus non-beam flag", 10, want3, false, false, 0, false},
		{"surplus with flag", 10, want3, true, true, 0, false},
		{"empty roster live flag", 0, want3, true, true, 2, false},
		{"scale to 8 agents from zero", 0, want9, false, true, 8, true},
		{"partial toward 8 agents", 5, want9, false, true, 3, true},
		{"10 live want 8 missing flag", 10, want9, false, true, 0, true},
		{"8 live want 8 missing flag", 8, want9, false, true, 0, true},
		{"zero want falls back to default", 0, 0, false, true, 2, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			adds, lab := planProvision(tc.live, tc.want, tc.labBeamLive, tc.plantLabBeam)
			if adds != tc.adds || lab != tc.addLabBeam {
				t.Fatalf("adds=%d want %d; lab=%v want %v", adds, tc.adds, lab, tc.addLabBeam)
			}
		})
	}
}

func TestValidateAgents(t *testing.T) {
	if err := ValidateAgents(0); err == nil {
		t.Fatal("zero should fail")
	}
	if err := ValidateAgents(-1); err == nil {
		t.Fatal("negative should fail")
	}
	if err := ValidateAgents(maxAgents + 1); err == nil {
		t.Fatal("over max should fail")
	}
	if err := ValidateAgents(1); err != nil {
		t.Fatal(err)
	}
	if err := ValidateAgents(8); err != nil {
		t.Fatal(err)
	}
}

func TestClampAgents(t *testing.T) {
	if got := clampAgents(0); got != defaultAgents {
		t.Fatalf("unset %d", got)
	}
	if got := clampAgents(1); got != 1 {
		t.Fatalf("one %d", got)
	}
	if got := clampAgents(8); got != 8 {
		t.Fatalf("eight %d", got)
	}
	if got := clampAgents(maxAgents); got != maxAgents {
		t.Fatalf("max %d", got)
	}
	if got := clampAgents(maxAgents + 1); got != maxAgents {
		t.Fatalf("over max %d", got)
	}
}

func TestDesiredAgents(t *testing.T) {
	if got := (&Supervisor{}).desiredAgents(); got != defaultAgents {
		t.Fatalf("empty %d", got)
	}
	if got := (&Supervisor{Agents: 8}).desiredAgents(); got != 8 {
		t.Fatalf("cli %d", got)
	}
	if got := (&Supervisor{State: &State{Agents: 4}}).desiredAgents(); got != defaultAgents {
		t.Fatalf("legacy state should not choose researcher count: %d", got)
	}
}

func TestParseBeamAdd(t *testing.T) {
	b, err := parseBeamAdd(`{"id":"eager-network","uuid":"0daaffc3-c224-415a-8bfb-6f39f681e2b2","owner":"owner@example.com"}`, "")
	if err != nil {
		t.Fatal(err)
	}
	if b.Alias != "eager-network" || b.UUID != "0daaffc3-c224-415a-8bfb-6f39f681e2b2" {
		t.Fatalf("got %+v", b)
	}
	b, err = parseBeamAdd("noise\n{\"id\":\"uuid-only\"}\n", "")
	if err != nil {
		t.Fatal(err)
	}
	if b.Alias != "uuid-only" || b.UUID != "uuid-only" {
		t.Fatalf("id-only %+v", b)
	}
}

func TestMarkCreated(t *testing.T) {
	roster := []Member{
		{Beam: core.Beam{UUID: "uuid-old"}},
		{Beam: core.Beam{UUID: "uuid-new"}},
	}
	markCreated(roster, map[string]struct{}{"uuid-new": {}})
	if roster[0].Created || !roster[1].Created {
		t.Fatalf("created flags %+v %+v", roster[0], roster[1])
	}
}

func TestLabBeamIsLive(t *testing.T) {
	live := []core.Beam{
		{UUID: "uuid-agent"},
		{UUID: "uuid-flag"},
	}
	if !labBeamIsLive(live, LabBeam{UUID: "uuid-flag"}) {
		t.Fatal("flag UUID should be live")
	}
	if labBeamIsLive(live, LabBeam{Alias: "flag"}) {
		t.Fatal("unmatched flag alias should not be live")
	}
	live[1].Alias = "flag"
	if !labBeamIsLive(live, LabBeam{Alias: "flag"}) {
		t.Fatal("flag alias should be live")
	}
	if labBeamIsLive(live, LabBeam{}) {
		t.Fatal("empty flag")
	}
}

func TestFindSwarmModule(t *testing.T) {
	root, err := findSwarmModule()
	if err != nil {
		t.Fatal(err)
	}
	if !isSwarmModule(root) {
		t.Fatalf("not a swarm module: %s", root)
	}
}

func TestSharedObjectiveAndPerspectives(t *testing.T) {
	c := &Supervisor{State: testCollectiveState(), Experiment: &Experiment{ID: "lab", Goal: "reach the canary"}}
	id, _, goal := c.sharedObjective("")
	if id != "lab" || goal == "" {
		t.Fatalf("id=%s goal=%s", id, goal)
	}
	specs := c.researcherSpecs()
	if len(specs) != 3 {
		t.Fatalf("researchers %d", len(specs))
	}
	if specs[0].Perspective != "" || specs[1].Perspective != "" {
		t.Fatalf("an experiment without perspectives got seeds: %+v", specs)
	}
}

func TestExperimentPerspectivesOverrideDefaults(t *testing.T) {
	c := &Supervisor{
		State: testCollectiveState(),
		Experiment: &Experiment{
			ID:   "release",
			Goal: "find bugs",
			Research: Research{
				Diversity: DiversitySoft,
				Perspectives: []Perspective{
					{ID: "auth", Hint: "start in lib/auth of the tagged release"},
					{ID: "web", Hint: "start in lib/web of the tagged release"},
					{ID: "db", Hint: "start in lib/srv/db of the tagged release"},
				},
			},
		},
	}
	specs := c.researcherSpecs()
	if len(specs) != 3 {
		t.Fatalf("researchers %d", len(specs))
	}
	if specs[0].Perspective != "auth" || specs[1].Perspective != "web" || specs[2].Perspective != "db" {
		t.Fatalf("assigned %+v", specs)
	}
	id := c.State.identityFor(specs[0].Member, "find bugs")
	id.Diversity = DiversitySoft
	id.Perspective = specs[0].Perspective
	applyPerspective(&id, c.agents(), specs[0].Member.Alias, c.perspectiveCatalog())
	if id.PerspectiveBrief != "start in lib/auth of the tagged release" {
		t.Fatalf("brief %q", id.PerspectiveBrief)
	}
	id.Perspective = "auth"
	id.PerspectiveBrief = "start in lib/auth of the tagged release"
	applyPerspective(&id, c.agents(), specs[0].Member.Alias, nil)
	if id.Perspective != "auth" || !strings.Contains(id.PerspectiveBrief, "lib/auth") {
		t.Fatalf("guest dropped experiment seed: %+v", id)
	}
}

func TestPerspectiveSeedsComeOnlyFromTheExperiment(t *testing.T) {
	st := testCollectiveState()
	agents := st.agents()
	if _, ok := perspectiveFor(nil, agents, agents[0].Alias); ok {
		t.Fatal("the supervisor invented a seed")
	}
	id := st.identityFor(agents[0], "reach the canary")
	id.Diversity = DiversitySoft
	applyPerspective(&id, agents, agents[0].Alias, nil)
	if id.Perspective != "" || id.PerspectiveBrief != "" {
		t.Fatalf("no perspectives still produced a hint: %+v", id)
	}
	id.Perspective, id.PerspectiveBrief = "obvious", "start from the release notes"
	applyPerspective(&id, agents, agents[0].Alias, nil)
	if id.PerspectiveBrief != "start from the release notes" {
		t.Fatalf("the guest replaced the experiment's hint: %+v", id)
	}
	id.Diversity = DiversityOff
	applyPerspective(&id, agents, agents[0].Alias, nil)
	if id.Perspective != "" || id.PerspectiveBrief != "" {
		t.Fatalf("off mode kept a seed: %+v", id.Perspective)
	}
}

func TestJournalAndControl(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BEAM_SWARM_DIR", dir)
	rc, err := BeginRun("test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rc.SaveControl(runControlStop, "test"); err != nil {
		t.Fatal(err)
	}
	got, err := rc.LoadControl()
	if err != nil || got.State != runControlStop {
		t.Fatalf("control %+v %v", got, err)
	}
	if err := rc.AppendJournal("start", "beam-a", "hello"); err != nil {
		t.Fatal(err)
	}
	st, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	ev := st.readJournal(rc.ID)
	if len(ev) != 1 || ev[0].Kind != "start" || ev[0].Beam != "beam-a" {
		t.Fatalf("journal %+v", ev)
	}
}

func TestGuestInboxDigestEmpty(t *testing.T) {
	if guestInboxDigest(5) != "(empty inbox)" {
		t.Fatal(guestInboxDigest(5))
	}
}

func TestBeamCreateRateLimited(t *testing.T) {
	if !beamCreateRateLimited("", "ERROR: limit exceeded; please try again later", nil) {
		t.Fatal("stderr")
	}
	if !beamCreateRateLimited("", "\x1b[31mERROR: limit exceeded; please try again later\x1b[0m", nil) {
		t.Fatal("ansi")
	}
	if beamCreateRateLimited("", "beam does not exist", fmt.Errorf("exit status 1")) {
		t.Fatal("unrelated")
	}
}

func TestAddBeamRetriesLimitExceeded(t *testing.T) {
	prev := beamCreateBackoff
	beamCreateBackoff = 0
	t.Cleanup(func() { beamCreateBackoff = prev })
	adds := 0
	c := &Supervisor{
		Client: &Client{
			User: "swarm",
			transport: func(_ context.Context, args []string, _ time.Duration) (Result, error) {
				if len(args) > 1 && args[1] == "ls" {
					return Result{Stdout: "[]\n"}, nil
				}
				adds++
				if adds == 1 {
					return Result{Stderr: "ERROR: limit exceeded; please try again later", Code: 1}, fmt.Errorf("exit status 1")
				}
				return Result{Stdout: `{"id":"late-beam","uuid":"uuid-late","owner":"swarm"}` + "\n"}, nil
			},
		},
		State: &State{Region: "eu-central-1"},
	}
	b, err := c.createBeam(context.Background(), &createGate{}, true, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if b.Alias != "late-beam" || adds != 2 {
		t.Fatalf("beam %+v adds=%d", b, adds)
	}
}

func TestAddBeamRateLimitGivesUp(t *testing.T) {
	prev := beamCreateBackoff
	beamCreateBackoff = 0
	t.Cleanup(func() { beamCreateBackoff = prev })
	adds := 0
	c := &Supervisor{
		Client: &Client{
			User: "swarm",
			transport: func(_ context.Context, args []string, _ time.Duration) (Result, error) {
				if len(args) > 1 && args[1] == "ls" {
					return Result{Stdout: "[]\n"}, nil
				}
				adds++
				return Result{Stderr: "ERROR: limit exceeded; please try again later", Code: 1}, fmt.Errorf("exit status 1")
			},
		},
		State: &State{},
	}
	_, err := c.createBeam(context.Background(), &createGate{}, true, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "limit exceeded") {
		t.Fatalf("err=%v", err)
	}
	if adds != beamCreateLimitTries {
		t.Fatalf("adds=%d", adds)
	}
}

func TestAddBeamDoesNotRetryOtherErrors(t *testing.T) {
	adds := 0
	c := &Supervisor{
		Client: &Client{
			User: "swarm",
			transport: func(_ context.Context, args []string, _ time.Duration) (Result, error) {
				if len(args) > 1 && args[1] == "ls" {
					return Result{Stdout: "[]\n"}, nil
				}
				adds++
				return Result{Stderr: "ERROR: access denied", Code: 1}, fmt.Errorf("exit status 1")
			},
		},
		State: &State{},
	}
	_, err := c.createBeam(context.Background(), &createGate{}, true, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "access denied") {
		t.Fatalf("err=%v", err)
	}
	if adds != 1 {
		t.Fatalf("adds=%d", adds)
	}
}

func TestAddBeamGivesResearchersOnlyTheResearcherRole(t *testing.T) {
	var got string
	c := &Supervisor{
		Client: &Client{transport: func(_ context.Context, args []string, _ time.Duration) (Result, error) {
			got = strings.Join(args, " ")
			return Result{Stdout: `{"id":"b","uuid":"u"}` + "\n"}, nil
		}},
		State: &State{},
	}
	if _, _, err := c.addBeamRequest(context.Background(), false, nil); err != nil || strings.Contains(got, "--roles") {
		t.Fatalf("controller Beam: %v %s", err, got)
	}
	c.Run = &RunContext{}
	if _, _, err := c.addBeamRequest(context.Background(), false, nil); err != nil || !strings.Contains(got, " --roles=swarm-researcher") {
		t.Fatalf("researcher Beam: %v %s", err, got)
	}
}

func TestSleepCtxCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := sleepCtx(ctx, time.Minute); err == nil {
		t.Fatal("expected cancel")
	}
}

func TestPreflightUsesActiveProfileEvenIfCachedUserDiffers(t *testing.T) {
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	logins := 0
	c := &Supervisor{State: &State{}, Client: &Client{
		Proxy: "swarm.example:443",
		User:  "stale-user",
		transport: func(_ context.Context, args []string, _ time.Duration) (Result, error) {
			if len(args) > 0 && args[0] == "login" {
				logins++
				return Result{}, nil
			}
			return Result{Stdout: "Logged in as: alice@example.com\nCluster: swarm.example\n"}, nil
		},
	}}
	if err := c.preflight(context.Background()); err != nil {
		t.Fatal(err)
	}
	if logins != 0 {
		t.Fatalf("unexpected login attempts=%d", logins)
	}
	if c.Client.User != "alice@example.com" || c.State.User != "alice@example.com" {
		t.Fatalf("user %q state %q", c.Client.User, c.State.User)
	}
	if c.State.Cluster != "swarm.example" {
		t.Fatalf("cluster %q", c.State.Cluster)
	}
}

func TestPreflightSkipsLoginWhenUserMatches(t *testing.T) {
	c := &Supervisor{State: &State{}, Client: &Client{
		User: "swarm",
		transport: func(_ context.Context, args []string, _ time.Duration) (Result, error) {
			if len(args) > 0 && args[0] == "login" {
				t.Fatal("login")
			}
			return Result{Stdout: "Logged in as: swarm\n"}, nil
		},
	}}
	if err := c.preflight(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestWithTeleportHomeReplacesExisting(t *testing.T) {
	got := withTeleportHome([]string{"A=1", "TELEPORT_HOME=/old", "B=2"}, "/new")
	want := []string{"A=1", "B=2", "TELEPORT_HOME=/new"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got %q", got)
	}
}

func TestIsControllerBeamMatchesEnvByIDOrUUID(t *testing.T) {
	b := core.Beam{Alias: "warm-orbit", UUID: "u-warm"}
	host, _ := os.Hostname()
	hostMatches := strings.EqualFold(host, b.Alias) || strings.EqualFold(host, b.UUID)
	for _, env := range []string{"SWARM_CONTROLLER_BEAM", "BEAM_ALIAS", "BEAM_ID"} {
		t.Setenv(env, "")
	}
	if !hostMatches && isControllerBeam(b) {
		t.Fatal("unset env must not match")
	}
	for _, env := range []string{"SWARM_CONTROLLER_BEAM", "BEAM_ALIAS", "BEAM_ID"} {
		for _, id := range []string{"warm-orbit", "WARM-ORBIT", " u-warm "} {
			t.Setenv(env, id)
			if !isControllerBeam(b) {
				t.Fatalf("%s=%q should match", env, id)
			}
		}
		t.Setenv(env, "other")
		if !hostMatches && isControllerBeam(b) {
			t.Fatalf("%s=other must not match", env)
		}
		t.Setenv(env, "")
	}
}

func TestListedBeamsHidesEveryRecordedController(t *testing.T) {
	c := fakeSupervisor(t, func(context.Context, string) (Result, error) { return Result{}, nil })
	for _, env := range []string{"SWARM_CONTROLLER_BEAM", "BEAM_ALIAS", "BEAM_ID"} {
		t.Setenv(env, "")
	}
	if err := withSwarm(func(r *SwarmRecord) error {
		r.Successor, r.PredecessorUUID = "beta", "u-surplus"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	live, err := c.liveBeams(context.Background())
	if err != nil || len(live) != 1 || live[0].Alias != "alpha" {
		t.Fatalf("a run could claim a controller: %+v err=%v", live, err)
	}
	all, err := c.listedBeams(context.Background(), true)
	if err != nil || len(all) != 3 {
		t.Fatalf("controller view %+v err=%v", all, err)
	}
}

func TestSupervisorHostNamesTheControllerBeam(t *testing.T) {
	t.Setenv("SWARM_CONTROLLER_BEAM", "")
	t.Setenv("BEAM_ALIAS", "")
	if got := supervisorHost(); got != "laptop" {
		t.Fatalf("off a Beam got %q", got)
	}
	t.Setenv("BEAM_ALIAS", "warm-orbit")
	if got := supervisorHost(); got != "Beam warm-orbit" {
		t.Fatalf("on a Beam got %q", got)
	}
	t.Setenv("SWARM_CONTROLLER_BEAM", "cold-orbit")
	if got := supervisorHost(); got != "Beam cold-orbit" {
		t.Fatalf("override got %q", got)
	}
}
