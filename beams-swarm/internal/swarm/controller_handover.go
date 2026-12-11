package swarm

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/core"
)

// maintainController refreshes expiry, heartbeats, drains, spawns one
// successor, copies state, and promotes a standby. Only a process on a
// controller Beam runs this.
func (c *Supervisor) maintainController(ctx context.Context) {
	if c == nil || !onControllerBeam() {
		return
	}
	wait := time.Duration(0)
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = handoverPoll
		touchHeartbeat()
		if live, err := c.listedBeams(ctx, true); err == nil {
			refreshControllerExpiry(live)
		} else {
			noteControllerError(err)
		}
		rec, err := LoadSwarmRecord()
		if err != nil {
			noteControllerError(err)
			continue
		}
		now := time.Now()
		switch rec.Role {
		case roleStandby:
			if err := c.maybePromote(ctx, rec); err != nil {
				noteControllerError(err)
			}
		case rolePrimary, "":
			if err := c.maybeSpawnSuccessor(ctx, rec, now); err != nil {
				noteControllerError(err)
			}
			if err := c.maybeHandOff(ctx, rec, now); err != nil {
				noteControllerError(err)
			}
		}
	}
}

func (c *Supervisor) maybeSpawnSuccessor(ctx context.Context, rec SwarmRecord, now time.Time) (err error) {
	end := controllerExpires(rec, now)
	if end.IsZero() || end.After(now.Add(successorLead)) {
		return nil
	}
	if strings.TrimSpace(rec.Successor) != "" {
		return nil
	}
	claimed := false
	if err := withSwarm(func(cur *SwarmRecord) error {
		if strings.TrimSpace(cur.Successor) != "" || cur.Role == roleStandby || cur.Role == roleHandedOff {
			return nil
		}
		cur.Successor = "pending"
		claimed = true
		return nil
	}); err != nil {
		return err
	}
	if !claimed {
		return nil
	}
	// Any failure frees the claim so the next poll retries.
	defer func() {
		if err != nil {
			_ = withSwarm(func(cur *SwarmRecord) error {
				if cur.Successor == "pending" {
					cur.Successor = ""
				}
				return nil
			})
		}
	}()
	// A retry finishes the Beam an earlier attempt created instead of buying another.
	var beam core.Beam
	if rec.SuccessorUUID != "" {
		live, err := c.listedBeams(ctx, true)
		if err != nil {
			return err
		}
		for _, b := range live {
			if b.UUID == rec.SuccessorUUID {
				beam = b
			}
		}
	}
	if beam.UUID == "" {
		if beam, err = c.createBeam(ctx, &createGate{}, true, nil, nil); err != nil {
			return err
		}
		// Recorded at once so runs leave it alone while it is half built.
		if err = withSwarm(func(cur *SwarmRecord) error { cur.SuccessorUUID = beam.UUID; return nil }); err != nil {
			return err
		}
	}
	next := SwarmRecord{
		ID:              rec.ID,
		Generation:      rec.Generation + 1,
		Role:            roleStandby,
		Beam:            beam.Alias,
		BeamUUID:        beam.UUID,
		Proxy:           rec.Proxy,
		Cluster:         rec.Cluster,
		Owner:           rec.Owner,
		Region:          rec.Region,
		Phase:           rec.Phase,
		Predecessor:     rec.Beam,
		PredecessorUUID: rec.BeamUUID,
	}
	if life := beam.LifetimeEnd(); !life.IsZero() {
		next.Expires = life.UTC().Format(time.RFC3339)
		next.DrainAt = life.Add(-drainLead).UTC().Format(time.RFC3339)
	}
	if err := c.installController(ctx, beam, next, true); err != nil {
		return err
	}
	if err := c.startRemoteDashboard(ctx, beam.Alias); err != nil {
		return err
	}
	if dash, err := c.publishBeamApp(ctx, beam.Alias); err != nil {
		noteControllerError(err)
	} else {
		next.Dashboard = dash
		if err := c.scpSwarmRecord(ctx, beam.Alias, next); err != nil {
			return err
		}
	}
	return withSwarm(func(cur *SwarmRecord) error {
		cur.Successor = beam.Alias
		cur.SuccessorUUID = beam.UUID
		return nil
	})
}

func (c *Supervisor) maybeHandOff(ctx context.Context, rec SwarmRecord, now time.Time) error {
	if !controllerDraining(rec, now) {
		return nil
	}
	_ = withSwarm(func(cur *SwarmRecord) error {
		if cur.DrainAt == "" {
			if end := controllerExpires(*cur, now); !end.IsZero() {
				cur.DrainAt = end.Add(-drainLead).UTC().Format(time.RFC3339)
			} else {
				cur.DrainAt = now.UTC().Format(time.RFC3339)
			}
		}
		return nil
	})
	if strings.TrimSpace(rec.Successor) == "" || rec.Successor == "pending" {
		return nil
	}
	if openRunCount() > 0 && controllerExpires(rec, now).After(now.Add(20*time.Minute)) {
		return nil
	}
	if err := c.snapshotStateTo(ctx, rec.Successor); err != nil {
		return err
	}
	standby := rec
	standby.Role = roleStandby
	standby.Predecessor, standby.PredecessorUUID = rec.Beam, rec.BeamUUID
	standby.Beam = rec.Successor
	standby.BeamUUID = rec.SuccessorUUID
	standby.Generation = rec.Generation + 1
	standby.Successor, standby.SuccessorUUID = "", ""
	if err := c.scpSwarmRecord(ctx, rec.Successor, standby); err != nil {
		return err
	}
	return withSwarm(func(cur *SwarmRecord) error {
		cur.Role = roleHandedOff
		return nil
	})
}

func (c *Supervisor) maybePromote(ctx context.Context, rec SwarmRecord) error {
	if rec.Role != roleStandby {
		return nil
	}
	ready, err := c.primaryGone(ctx, rec)
	if err != nil || !ready {
		return err
	}
	return withSwarm(func(cur *SwarmRecord) error {
		if cur.Role != roleStandby {
			return nil
		}
		cur.Role = rolePrimary
		if name := selfBeamName(); name != "" {
			cur.Beam = name
		}
		if uuid := strings.TrimSpace(os.Getenv("BEAM_ID")); uuid != "" {
			cur.BeamUUID = uuid
		}
		return nil
	})
}

func (c *Supervisor) primaryGone(ctx context.Context, rec SwarmRecord) (bool, error) {
	live, err := c.listedBeams(ctx, true)
	if err != nil {
		return false, err
	}
	refreshControllerExpiry(live)
	self := selfBeamName()
	wantAlias, wantUUID := rec.Predecessor, rec.PredecessorUUID
	var previous core.Beam
	found := false
	for _, b := range live {
		if self != "" && (strings.EqualFold(b.Alias, self) || strings.EqualFold(b.UUID, self)) {
			continue
		}
		if wantAlias == "" && wantUUID == "" {
			continue
		}
		if strings.EqualFold(b.Alias, wantAlias) || strings.EqualFold(b.UUID, wantUUID) {
			previous = b
			found = true
			break
		}
	}
	if !found {
		return true, nil
	}
	remote := filepath.Join(remoteDataDir(), "swarm.json")
	res, err := c.Client.Run(ctx, []string{"beams", "exec", previous.Alias, "--", "cat", remote}, 30*time.Second)
	if err != nil || res.Code != 0 {
		probe := guestRunErr("probe primary", res, err)
		if beamDeleted(probe) || beamUnreachable(err) || beamUnreachable(probe) {
			return true, nil
		}
		return false, nil
	}
	return strings.Contains(res.Stdout, `"`+roleHandedOff+`"`), nil
}

func openRunCount() int {
	root, err := runsRoot()
	if err != nil {
		return 0
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if !e.IsDir() || !safeRunID(e.Name()) {
			continue
		}
		rc, err := OpenRun(e.Name())
		if err != nil {
			continue
		}
		rec, err := rc.LoadRecord()
		if err != nil || !runOpen(rec) {
			continue
		}
		n++
	}
	return n
}
