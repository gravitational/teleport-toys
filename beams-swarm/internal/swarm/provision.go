package swarm

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/core"
	"github.com/gravitational/teleport-toys/beams-swarm/internal/ui"
)

const beamCreateWorkers = 5

var errCreateSessionExpired = errors.New("Teleport session expired during provisioning")

// A quota rejection pauses the whole create pool, rather than letting every
// worker retry independently. This respects the tenant's existing limits.
type createGate struct {
	mu    sync.Mutex
	until time.Time
}

func (g *createGate) delay() time.Time {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.until = maxTime(g.until, time.Now().Add(beamCreateBackoff))
	return g.until
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func (g *createGate) wait(ctx context.Context, report func(time.Time)) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		g.mu.Lock()
		until := g.until
		g.mu.Unlock()
		if wait := time.Until(until); wait > 0 {
			if report != nil {
				report(until)
			}
			if err := sleepCtx(ctx, wait); err != nil {
				return err
			}
			continue
		}
		return nil
	}
}

func (c *Supervisor) createBeams(ctx context.Context, count int) ([]core.Beam, error) {
	resources := make([]ui.Resource, count)
	ids := make([]string, count)
	for i := range resources {
		ids[i] = fmt.Sprintf("new-%02d", i+1)
		resources[i] = ui.Resource{ID: ids[i], Type: "Beam", Name: fmt.Sprintf("new Beam %02d", i+1), Operation: "creating", Done: "created"}
	}
	p := ui.Active.BeginProgress(fmt.Sprintf("Provisioning %d Beams", count), resources, ui.ProgressOptions{Started: c.provisionStarted})
	defer p.Close()
	return c.runCreates(ctx, p, ids, true, true)
}

func (c *Supervisor) createBeamsOn(ctx context.Context, p *ui.Progress, count int) ([]core.Beam, error) {
	if count <= 0 {
		return nil, nil
	}
	ids := make([]string, count)
	resources := make([]ui.Resource, count)
	nonce := time.Now().UnixNano()
	for i := range resources {
		ids[i] = fmt.Sprintf("pending-%d-%d", nonce, i)
		resources[i] = ui.Resource{ID: ids[i], Type: "Beam", Name: fmt.Sprintf("pending %02d", i+1), Operation: "creating", Done: "created"}
	}
	p.Add(resources)
	return c.runCreates(ctx, p, ids, false, false)
}

func (c *Supervisor) runCreates(ctx context.Context, p *ui.Progress, ids []string, finish, cancelOnFail bool) ([]core.Beam, error) {
	beams := make([]core.Beam, len(ids))
	gate := &createGate{}
	// Login happens once, with all workers joined and the display paused. Do
	// not cancel other accepted create requests merely because a login expired:
	// retrying an ambiguous, cancelled create could allocate an extra VM.
	for loginAttempt := 0; loginAttempt < 2; loginAttempt++ {
		workCtx, cancel := context.WithCancel(ctx)
		var wg sync.WaitGroup
		var mu sync.Mutex
		var first error
		expired := false
		sem := make(chan struct{}, beamCreateWorkers)
		for i := range beams {
			if beams[i].UUID != "" {
				continue
			}
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				id := ids[i]
				if err := acquireBeamSlot(workCtx, sem); err != nil {
					return
				}
				defer func() { <-sem }()
				mu.Lock()
				stop := expired
				mu.Unlock()
				if stop {
					return
				}
				b, err := c.createBeam(workCtx, gate, false, func(status, detail string, retryAt time.Time) {
					if !retryAt.IsZero() {
						p.Wait(id, retryAt, detail)
					} else {
						p.Update(id, status, detail)
					}
				}, func(name string) { p.Rename(id, name) })
				mu.Lock()
				if errors.Is(err, errCreateSessionExpired) {
					expired = true
					p.Update(id, "waiting", "Teleport login required")
				} else {
					beams[i] = b
					if err == nil {
						if b.UUID != "" {
							p.BindID(id, b.UUID)
							id = b.UUID
							ids[i] = id
						}
						createdAt := time.Now()
						if !b.Created.IsZero() {
							createdAt = b.Created
						}
						expires := createdAt.Add(core.BeamTTL)
						if !b.Expires.IsZero() {
							expires = b.Expires
						}
						p.SetLife(id, createdAt, expires)
						if finish {
							p.Finish(id, b.Alias, b.Region, nil)
						} else {
							p.Rename(id, b.Alias)
							p.ArmInstall(id)
						}
					} else {
						p.Finish(id, b.Alias, b.Region, err)
						first = retainAgentErr(first, err)
						if cancelOnFail {
							cancel()
						}
					}
				}
				mu.Unlock()
			}(i)
		}
		wg.Wait()
		cancel()
		if err := ctx.Err(); err != nil {
			return beams, err
		}
		if finish && first != nil {
			return beams, first
		}
		if !expired {
			if !finish {
				return compactBeams(beams), first
			}
			return beams, nil
		}
		if loginAttempt > 0 {
			return beams, errCreateSessionExpired
		}
		p.Pause()
		err := c.offerLogin(ctx)
		p.Resume()
		if err != nil {
			return beams, err
		}
	}
	return beams, errCreateSessionExpired
}

func compactBeams(beams []core.Beam) []core.Beam {
	out := make([]core.Beam, 0, len(beams))
	for _, b := range beams {
		if strings.TrimSpace(b.UUID) == "" && strings.TrimSpace(b.Alias) == "" {
			continue
		}
		out = append(out, b)
	}
	return out
}

type createReporter func(status, detail string, retryAt time.Time)

func (c *Supervisor) createBeam(ctx context.Context, gate *createGate, login bool, report createReporter, rename func(string)) (core.Beam, error) {
	var last error
	probing := false
	for attempt := 1; attempt <= beamCreateLimitTries; attempt++ {
		if err := gate.wait(ctx, func(until time.Time) {
			if report != nil {
				report("waiting", "tenant create limit", until)
			}
		}); err != nil {
			return core.Beam{}, err
		}
		if report != nil {
			if probing {
				report("waiting", "tenant create limit", time.Time{})
			} else {
				detail := "requesting VM"
				if attempt > 1 {
					detail = fmt.Sprintf("retry %d", attempt)
				}
				report("creating", detail, time.Time{})
			}
		}
		b, res, err := c.addBeamRequest(ctx, login, rename)
		if err == nil {
			return b, nil
		}
		last = err
		if ctx.Err() != nil {
			return core.Beam{}, ctx.Err()
		}
		if !beamCreateRateLimited(res.Stdout, res.Stderr, err) || attempt == beamCreateLimitTries {
			return core.Beam{}, err
		}
		probing = true
		until := gate.delay()
		if report != nil {
			report("waiting", "tenant create limit", until)
		}
	}
	return core.Beam{}, last
}
