package swarm

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/core"
	"golang.org/x/sys/unix"
)

// The swarm lives on a controller Beam. Catalog, runs, leases and this
// record stay on that machine until handover copies them to a successor
// before the Beam is purged.

const (
	rolePrimary   = "primary"
	roleStandby   = "standby"
	roleHandedOff = "handed_off"

	remoteListen = "127.0.0.1:8080"
)

var (
	remoteSwarmHome            = "/home/beams/swarm" // a var so tests can point it at a temp dir
	drainLead                  = 2 * time.Hour
	successorLead              = 3 * time.Hour
	handoverPoll               = 20 * time.Second
	controllerRunCleanupBuffer = 30 * time.Minute
)

var (
	errControllerDraining  = errors.New("this swarm is draining: its controller Beam is near expiry, so it is not launching new swarms")
	errControllerStandby   = errors.New("this controller is standing by until the previous one hands off")
	errControllerHandedOff = errors.New("this controller has handed off to its successor")
	errControllerLocked    = errors.New("another swarm process already owns this controller")
	errControllerCapacity  = errors.New("this controller does not have enough lifetime left for that experiment")
	errLaptopNotStore      = errors.New("live swarm state belongs on the controller Beam, not this laptop")
)

// SwarmRecord is .swarm/swarm.json: who this swarm is, which Beam writes,
// and when that Beam dies.
type SwarmRecord struct {
	ID              string `json:"id"`
	Generation      int    `json:"generation"`
	Role            string `json:"role"`
	Beam            string `json:"beam,omitempty"`
	BeamUUID        string `json:"beam_uuid,omitempty"`
	Proxy           string `json:"proxy,omitempty"`
	Cluster         string `json:"cluster,omitempty"`
	Owner           string `json:"owner,omitempty"`
	Region          string `json:"region,omitempty"`
	Phase           string `json:"phase,omitempty"`
	Expires         string `json:"expires,omitempty"`
	DrainAt         string `json:"drain_at,omitempty"`
	Successor       string `json:"successor,omitempty"`
	SuccessorUUID   string `json:"successor_uuid,omitempty"`
	Predecessor     string `json:"predecessor,omitempty"`
	PredecessorUUID string `json:"predecessor_uuid,omitempty"`
	Heartbeat       string `json:"heartbeat,omitempty"`
	LastError       string `json:"last_error,omitempty"`
	Dashboard       string `json:"dashboard,omitempty"`
}

// ControllerView is what the dashboard shows about this swarm's Beam.
type ControllerView struct {
	ID         string `json:"id,omitempty"`
	Generation int    `json:"generation,omitempty"`
	Role       string `json:"role,omitempty"`
	Beam       string `json:"beam,omitempty"`
	Expires    string `json:"expires,omitempty"`
	DrainAt    string `json:"drain_at,omitempty"`
	Successor  string `json:"successor,omitempty"`
	Heartbeat  string `json:"heartbeat,omitempty"`
	Host       string `json:"host"`
	Writes     string `json:"writes"`
	Remaining  string `json:"remaining,omitempty"`
	Detail     string `json:"detail"`
	Next       string `json:"next,omitempty"`
	Error      string `json:"error,omitempty"`
	URL        string `json:"url,omitempty"`
}

func swarmRecordPath() (string, error) {
	root, err := SwarmDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "swarm.json"), nil
}

func controllerLockPath() (string, error) {
	root, err := SwarmDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "controller.lock"), nil
}

func swarmMetaLockPath() (string, error) {
	root, err := SwarmDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "swarm.lock"), nil
}

func onControllerBeam() bool {
	for _, id := range []string{os.Getenv("SWARM_CONTROLLER_BEAM"), os.Getenv("BEAM_ALIAS"), os.Getenv("BEAM_ID")} {
		if strings.TrimSpace(id) != "" {
			return true
		}
	}
	// A shell on the controller may not carry those variables; swarm init left its store here.
	_, err := os.Stat(filepath.Join(remoteDataDir(), "swarm.json"))
	return err == nil
}

func selfBeamName() string {
	for _, env := range []string{"SWARM_CONTROLLER_BEAM", "BEAM_ALIAS"} {
		if id := strings.TrimSpace(os.Getenv(env)); id != "" {
			return id
		}
	}
	return strings.TrimSpace(os.Getenv("BEAM_ID"))
}

func withSwarm(fn func(*SwarmRecord) error) error {
	path, err := swarmMetaLockPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	lock, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX); err != nil {
		return err
	}
	defer unix.Flock(int(lock.Fd()), unix.LOCK_UN)
	rec, err := loadSwarmUnlocked()
	if err != nil {
		return err
	}
	before := rec
	if err := fn(&rec); err != nil {
		return err
	}
	if rec == before {
		return nil
	}
	return writeSwarmUnlocked(rec)
}

func loadSwarmUnlocked() (SwarmRecord, error) {
	path, err := swarmRecordPath()
	if err != nil {
		return SwarmRecord{}, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return SwarmRecord{}, nil
		}
		return SwarmRecord{}, err
	}
	var rec SwarmRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return SwarmRecord{}, err
	}
	return rec, nil
}

func writeSwarmUnlocked(rec SwarmRecord) error {
	path, err := swarmRecordPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	out, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(out, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// LoadSwarmRecord reads swarm.json. Missing file is an empty record.
func LoadSwarmRecord() (SwarmRecord, error) {
	return peekSwarm("")
}

func peekSwarm(root string) (SwarmRecord, error) {
	var path string
	var err error
	if strings.TrimSpace(root) != "" {
		path = filepath.Join(root, "swarm.json")
	} else {
		path, err = swarmRecordPath()
		if err != nil {
			return SwarmRecord{}, err
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return SwarmRecord{}, nil
		}
		return SwarmRecord{}, err
	}
	var rec SwarmRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return SwarmRecord{}, err
	}
	return rec, nil
}

// EnsureSwarmRecord creates swarm.json on first start and fills this Beam
// when the process is running on one.
func EnsureSwarmRecord() (SwarmRecord, error) {
	var rec SwarmRecord
	err := withSwarm(func(cur *SwarmRecord) error {
		if strings.TrimSpace(cur.ID) == "" {
			cur.ID = "swarm-" + newID()
			cur.Generation = 1
			cur.Role = rolePrimary
		}
		if onControllerBeam() {
			if name := selfBeamName(); name != "" && cur.Beam == "" {
				cur.Beam = name
			}
			if uuid := strings.TrimSpace(os.Getenv("BEAM_ID")); uuid != "" && cur.BeamUUID == "" {
				cur.BeamUUID = uuid
			}
		}
		if strings.TrimSpace(cur.Role) == "" {
			cur.Role = rolePrimary
		}
		rec = *cur
		return nil
	})
	return rec, err
}

func holdController() (func(), error) {
	path, err := controllerLockPath()
	if err != nil {
		return nil, err
	}
	f, err := processLock(path)
	if err != nil {
		return nil, errControllerLocked
	}
	return func() { unlockProcess(f) }, nil
}

func controllerExpires(rec SwarmRecord, now time.Time) time.Time {
	if rec.Expires == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339, rec.Expires)
	if err != nil {
		return time.Time{}
	}
	return t
}

func controllerDraining(rec SwarmRecord, now time.Time) bool {
	if strings.TrimSpace(rec.DrainAt) != "" {
		if t, err := time.Parse(time.RFC3339, rec.DrainAt); err == nil && !t.After(now) {
			return true
		}
	}
	end := controllerExpires(rec, now)
	if end.IsZero() {
		return false
	}
	return !end.After(now.Add(drainLead))
}

func controllerRecorded(rec SwarmRecord) bool {
	return strings.TrimSpace(rec.Beam) != "" || strings.TrimSpace(rec.Dashboard) != ""
}

func laptopStoreError(rec SwarmRecord) error {
	if dash := strings.TrimSpace(rec.Dashboard); dash != "" {
		return fmt.Errorf("%w: open %s", errLaptopNotStore, dash)
	}
	return fmt.Errorf("%w: use the dashboard on %s", errLaptopNotStore, rec.Beam)
}

// refuseLaptopLiveStore is nil unless this process is a laptop that already
// has a controller Beam. Catalog, runs and leases live on that Beam.
func refuseLaptopLiveStore() error {
	if onControllerBeam() {
		return nil
	}
	rec, err := peekSwarm("")
	if err != nil {
		return err
	}
	if !controllerRecorded(rec) {
		return nil
	}
	return laptopStoreError(rec)
}

// ControllerWritesAllowed is nil while this process may start runs.
// A laptop with no controller Beam still starts runs (tests and first use).
// After swarm init, the laptop is only a pointer: writes happen on the Beam.
func ControllerWritesAllowed() error {
	if !onControllerBeam() {
		return refuseLaptopLiveStore()
	}
	rec, err := LoadSwarmRecord()
	if err != nil {
		return err
	}
	switch rec.Role {
	case roleStandby:
		return errControllerStandby
	case roleHandedOff:
		return errControllerHandedOff
	}
	if controllerDraining(rec, time.Now()) {
		return errControllerDraining
	}
	return nil
}

func refreshControllerExpiry(live []core.Beam) {
	if !onControllerBeam() {
		return
	}
	for _, b := range live {
		if !isControllerBeam(b) {
			continue
		}
		end := b.LifetimeEnd()
		_ = withSwarm(func(rec *SwarmRecord) error {
			if rec.Beam == "" {
				rec.Beam = b.Alias
			}
			if rec.BeamUUID == "" {
				rec.BeamUUID = b.UUID
			}
			if !end.IsZero() {
				rec.Expires = end.UTC().Format(time.RFC3339)
				if rec.DrainAt == "" {
					rec.DrainAt = end.Add(-drainLead).UTC().Format(time.RFC3339)
				}
			}
			return nil
		})
		return
	}
}

func touchHeartbeat() {
	_ = withSwarm(func(rec *SwarmRecord) error {
		rec.Heartbeat = time.Now().UTC().Format(time.RFC3339)
		return nil
	})
}

func noteControllerError(err error) {
	if err == nil {
		return
	}
	_ = withSwarm(func(rec *SwarmRecord) error {
		rec.LastError = Scrub(oneLine(err.Error()))
		if len(rec.LastError) > 400 {
			rec.LastError = rec.LastError[:400] + "..."
		}
		return nil
	})
}

// ControllerCanFitRun rejects work that cannot finish, verify and clean up
// before the controller Beam expires. Scheduled handover therefore never relies
// on migrating a live run between controller Beams.
func ControllerCanFitRun(deadline time.Duration) error {
	if !onControllerBeam() || deadline <= 0 {
		return nil
	}
	rec, err := LoadSwarmRecord()
	if err != nil {
		return err
	}
	end := controllerExpires(rec, time.Now())
	if end.IsZero() {
		return nil
	}
	need := deadline + controllerRunCleanupBuffer
	if remaining := time.Until(end); remaining < need {
		return fmt.Errorf("%w: need %s, controller has %s remaining", errControllerCapacity, need.Round(time.Minute), max(remaining, 0).Round(time.Minute))
	}
	return nil
}

// ControllerStatus is the dashboard/CLI view of this swarm's controller.
func ControllerStatus() ControllerView {
	return controllerViewFrom("")
}

func controllerViewFrom(root string) ControllerView {
	rec, err := peekSwarm(root)
	v := ControllerView{Host: "laptop", Writes: "allowed"}
	if onControllerBeam() {
		v.Host = "beam"
	}
	if err != nil {
		v.Detail = "The swarm record could not be read."
		v.Error = err.Error()
		v.Writes = "unknown"
		return v
	}
	if rec.ID == "" {
		if onControllerBeam() {
			v.Detail = "This Beam has not recorded a swarm identity yet."
			v.Next = "Restart swarm dashboard on this Beam."
			return v
		}
		v.Detail = "This dashboard is not a swarm controller. Live state belongs on a controller Beam."
		v.Next = "Run swarm init to put the swarm on a controller Beam."
		return v
	}
	v.ID, v.Generation, v.Role = rec.ID, rec.Generation, rec.Role
	v.Beam, v.Expires, v.DrainAt = rec.Beam, rec.Expires, rec.DrainAt
	v.Successor, v.Heartbeat, v.Error = rec.Successor, rec.Heartbeat, rec.LastError
	v.URL = rec.Dashboard
	if rec.Beam != "" && onControllerBeam() {
		v.Host = "beam"
	}
	if root == "" && !onControllerBeam() && controllerRecorded(rec) {
		v.Writes = "denied"
		v.Host = "laptop"
		v.Detail = "This laptop is not the store. Experiments, swarms and leases live on the controller Beam."
		if rec.Dashboard != "" {
			v.Next = "Open " + rec.Dashboard
		} else {
			v.Next = "Use the dashboard on " + rec.Beam
		}
		if end := controllerExpires(rec, time.Now()); !end.IsZero() {
			left := end.Sub(time.Now())
			if left < 0 {
				v.Remaining = "expired"
			} else {
				v.Remaining = formatHorizon(left)
			}
		}
		return v
	}
	now := time.Now()
	if end := controllerExpires(rec, now); !end.IsZero() {
		left := end.Sub(now)
		if left < 0 {
			v.Remaining = "expired"
		} else {
			v.Remaining = formatHorizon(left)
		}
	}
	switch rec.Role {
	case roleStandby:
		v.Writes = "standby"
		v.Detail = "This Beam is the successor. It does not launch swarms until the previous controller hands off or disappears."
		v.Next = "No action needed."
	case roleHandedOff:
		v.Writes = "handed_off"
		v.Detail = "This controller handed off to " + rec.Successor + ". It will not launch swarms."
		v.Next = "Publish the successor Beam and use that dashboard."
	default:
		if controllerDraining(rec, now) {
			v.Writes = "draining"
			v.Detail = "This controller Beam is near expiry, so new swarms are paused. It boots a successor and copies state here before the Beam is deleted."
			if rec.Successor != "" {
				v.Next = "Publish " + rec.Successor + " when handover finishes. Active swarms can finish if they beat the deadline."
			} else {
				v.Next = "Swarm starts a successor Beam automatically."
			}
		} else if rec.Beam == "" {
			v.Writes = "allowed"
			v.Detail = "Swarm state is on this machine. A controller Beam keeps it for the Beam's lifetime and hands it to a successor before expiry."
			v.Next = "Run swarm init to host this swarm on a Beam."
		} else {
			v.Writes = "allowed"
			v.Detail = "This Beam is the swarm controller. Experiments, swarm history and Beam leases live here until handover."
			if !controllerExpires(rec, now).IsZero() {
				v.Next = "No action needed. Swarm starts a successor before this Beam expires."
			}
		}
	}
	return v
}

func formatHorizon(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	h := int(d.Hours())
	m := int(d.Minutes()) % 60
	if h >= 48 {
		return fmt.Sprintf("%d days", h/24)
	}
	if h > 0 {
		return fmt.Sprintf("%dh %dm", h, m)
	}
	if m > 0 {
		return fmt.Sprintf("%dm", m)
	}
	return "under a minute"
}

func remoteDataDir() string {
	return filepath.Join(remoteSwarmHome, ".swarm")
}
