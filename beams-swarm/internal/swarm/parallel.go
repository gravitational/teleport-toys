package swarm

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"
)

func waitGroupTimeout(wg *sync.WaitGroup, d time.Duration) {
	if wg == nil {
		return
	}
	if d <= 0 {
		wg.Wait()
		return
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(d):
	}
}

// beamIOLimit is concurrent tsh exec/scp against already-owned Beams.
// Create is separately limited (5 new VMs per minute). Install and
// roster I/O should run the whole tenant (20) at once.
const beamIOLimit = 20

func retainAgentErr(first, err error) error {
	if err == nil {
		return first
	}
	if first == nil || (errors.Is(first, context.Canceled) && !errors.Is(err, context.Canceled)) {
		return err
	}
	return first
}

func acquireBeamSlot(ctx context.Context, sem chan struct{}) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case sem <- struct{}{}:
	}
	if err := ctx.Err(); err != nil {
		<-sem
		return err
	}
	return nil
}

func (c *Supervisor) eachAgent(ctx context.Context, fn func(context.Context, Member) error) error {
	if c == nil {
		return nil
	}
	return c.eachListedAgent(ctx, c.agents(), true, fn)
}

func (c *Supervisor) eachReachableAgent(ctx context.Context, fn func(context.Context, Member) error) error {
	if c == nil {
		return nil
	}
	var members []Member
	for _, m := range c.agents() {
		if c.brokerSkip.cooling(m.Alias) {
			continue
		}
		members = append(members, m)
	}
	return c.eachListedAgent(ctx, members, false, fn)
}

func (c *Supervisor) eachListedAgent(ctx context.Context, members []Member, failFast bool, fn func(context.Context, Member) error) error {
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		first error
		sem   = make(chan struct{}, beamIOLimit)
	)
	note := func(err error) {
		if err == nil {
			return
		}
		mu.Lock()
		first = retainAgentErr(first, err)
		mu.Unlock()
	}
	for _, m := range members {
		if strings.TrimSpace(m.Alias) == "" {
			continue
		}
		m := m
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := acquireBeamSlot(ctx, sem); err != nil {
				note(err)
				return
			}
			defer func() { <-sem }()
			if err := fn(ctx, m); err != nil {
				note(err)
			}
		}()
	}
	wg.Wait()
	if failFast && first != nil {
		return first
	}
	if failFast {
		return ctx.Err()
	}
	return nil
}
