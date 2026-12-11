package swarm

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/core"
)

// BeamsView is the live list from tsh beams ls, annotated with what swarm is
// using each Beam for. It never logs in: an expired session comes back as
// login_required with the command to run where swarm runs.
type BeamsView struct {
	State   string    `json:"state"` // ok, login_required, unavailable
	Message string    `json:"message,omitempty"`
	Login   string    `json:"login,omitempty"`
	Host    string    `json:"host"`
	User    string    `json:"user,omitempty"`
	Checked string    `json:"checked"`
	Beams   []BeamRow `json:"beams"`
}

// BeamRow is one Beam the swarm user owns.
type BeamRow struct {
	Alias   string `json:"alias"`
	UUID    string `json:"uuid,omitempty"`
	Region  string `json:"region,omitempty"`
	Phase   string `json:"phase,omitempty"`
	Owner   string `json:"owner,omitempty"`
	Created string `json:"created,omitempty"`
	Expires string `json:"expires,omitempty"`
	// Use is controller, lab, in_run, cleanup, available, or not_in_pool.
	Use   string `json:"use"`
	RunID string `json:"run_id,omitempty"`
}

const beamsCacheTTL = 10 * time.Second

// beamDirectory caches tsh beams ls so open dashboards do not each run tsh.
type beamDirectory struct {
	store *RunStore
	list  func(ctx context.Context) (Result, *Client, error)

	mu   sync.Mutex
	at   time.Time
	view BeamsView
}

func newBeamDirectory(store *RunStore) *beamDirectory {
	return &beamDirectory{store: store, list: func(ctx context.Context) (Result, *Client, error) {
		c := dashboardClient(store)
		res, err := c.Run(ctx, []string{"beams", "ls", "--format=json"}, 30*time.Second)
		return res, c, err
	}}
}

// dashboardClient uses the runtime profile recorded by swarm init. state.json
// may contain a fresher profile after a run, while swarm.json is present from
// controller bootstrap and survives handover.
func dashboardClient(store *RunStore) *Client {
	var st State
	if data, err := os.ReadFile(filepath.Join(store.root, "state.json")); err == nil {
		_ = json.Unmarshal(data, &st)
	}
	rec, _ := peekSwarm(store.root)
	proxy, user := strings.TrimSpace(rec.Proxy), strings.TrimSpace(rec.Owner)
	if strings.TrimSpace(st.Proxy) != "" {
		proxy = strings.TrimSpace(st.Proxy)
	}
	if strings.TrimSpace(st.User) != "" {
		user = strings.TrimSpace(st.User)
	}
	if proxy == "" {
		proxy = strings.TrimSpace(os.Getenv("TELEPORT_PROXY"))
	}
	return &Client{Proxy: proxy, User: user}
}

func (d *beamDirectory) get(ctx context.Context, fresh bool) BeamsView {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !fresh && !d.at.IsZero() && time.Since(d.at) < beamsCacheTTL {
		return d.view
	}
	d.view = d.load(ctx)
	d.at = time.Now()
	return d.view
}

func (d *beamDirectory) load(ctx context.Context) BeamsView {
	v := BeamsView{Host: supervisorHost(), Checked: time.Now().UTC().Format(time.RFC3339), Beams: []BeamRow{}}
	res, client, err := d.list(ctx)
	if client != nil {
		v.User = client.User
	}
	if sessionNeedsLogin(res.Stdout, res.Stderr) {
		v.State = "login_required"
		v.Message = "The swarm user's Teleport session has expired, so swarm cannot list or use Beams."
		v.Login = loginCommand(client)
		return v
	}
	if err != nil && strings.TrimSpace(res.Stdout) == "" {
		v.State = "unavailable"
		v.Message = "tsh beams ls failed: " + Scrub(oneLine(strings.TrimSpace(res.Stderr+" "+err.Error())))
		return v
	}
	var raw []map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(res.Stdout)), &raw); err != nil {
		v.State = "unavailable"
		v.Message = "tsh beams ls returned output swarm could not read."
		return v
	}
	v.State = "ok"
	pool, lab := d.pool()
	leases := d.store.readLeases()
	for _, item := range raw {
		b := core.BeamFromJSON(item)
		if b.Alias == "" {
			continue
		}
		row := BeamRow{Alias: b.Alias, UUID: b.UUID, Region: b.Region, Phase: b.Phase, Owner: b.Owner}
		if !b.Created.IsZero() {
			row.Created = b.Created.UTC().Format(time.RFC3339)
		}
		if end := b.LifetimeEnd(); !end.IsZero() {
			row.Expires = end.UTC().Format(time.RFC3339)
		}
		lease, leased := leases.Beams[b.Alias]
		if !leased && b.UUID != "" {
			lease, leased = leases.Beams[b.UUID]
		}
		use := ""
		if leased {
			use = d.store.leaseUse(lease.RunID)
		}
		switch {
		case isControllerBeam(b):
			row.Use = "controller"
		case lab[b.Alias]:
			row.Use = "lab"
		case use != "":
			row.Use, row.RunID = use, lease.RunID
		case pool[b.Alias]:
			row.Use = "available"
		default:
			row.Use = "not_in_pool"
		}
		v.Beams = append(v.Beams, row)
	}
	sort.Slice(v.Beams, func(i, j int) bool {
		ri, rj := beamUseRank(v.Beams[i].Use), beamUseRank(v.Beams[j].Use)
		if ri != rj {
			return ri < rj
		}
		return v.Beams[i].Alias < v.Beams[j].Alias
	})
	return v
}

// leaseUse is what a lease means for its Beam, matching leaseReserved.
// in_run is a live supervisor doing research. cleanup is a run whose
// swarm process exited, or a quarantine still being finished. Empty means
// the run has ended and the Beam is free.
func (s *RunStore) leaseUse(runID string) string {
	if !safeRunID(runID) {
		return ""
	}
	rec, err := s.readRecord(runID)
	if err != nil || (!runOpen(rec) && !rec.Quarantined) {
		return ""
	}
	if runOpen(rec) && !rec.Quarantined && supervisorHeld(filepath.Join(s.root, "runs", runID)) {
		return "in_run"
	}
	return "cleanup"
}

func beamUseRank(use string) int {
	switch use {
	case "controller":
		return 0
	case "lab":
		return 1
	case "in_run":
		return 2
	case "cleanup":
		return 3
	case "available":
		return 4
	}
	return 5
}

// pool is the recorded researcher roster and lab Beams from state.json.
func (d *beamDirectory) pool() (pool, lab map[string]bool) {
	pool, lab = map[string]bool{}, map[string]bool{}
	var st State
	data, err := os.ReadFile(filepath.Join(d.store.root, "state.json"))
	if err != nil || json.Unmarshal(data, &st) != nil {
		return pool, lab
	}
	for _, m := range st.Beams {
		if st.isLabBeam(m) {
			lab[m.Alias] = true
		} else {
			pool[m.Alias] = true
		}
	}
	return pool, lab
}

func loginCommand(c *Client) string {
	cmd := "tsh login"
	if c == nil {
		return cmd
	}
	if p := strings.TrimSpace(c.Proxy); p != "" {
		cmd += " --proxy=" + p
	}
	if u := strings.TrimSpace(c.User); u != "" {
		cmd += " --user=" + u
	}
	if home := c.tshHome(); home != "" {
		cmd = "TELEPORT_HOME=" + home + " " + cmd
	}
	return cmd
}
