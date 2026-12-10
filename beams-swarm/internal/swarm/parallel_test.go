package swarm

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/core"
)

func TestWaitGroupTimeoutReleasesBeforeHang(t *testing.T) {
	var wg sync.WaitGroup
	wg.Add(1)
	started := time.Now()
	waitGroupTimeout(&wg, 20*time.Millisecond)
	if elapsed := time.Since(started); elapsed > 200*time.Millisecond {
		t.Fatalf("waited %s", elapsed)
	}
	wg.Done()
}

func TestRetainAgentErrPrefersRealError(t *testing.T) {
	real := fmt.Errorf("scp failed")
	if got := retainAgentErr(context.Canceled, real); !errors.Is(got, real) {
		t.Fatalf("got %v", got)
	}
	if got := retainAgentErr(real, context.Canceled); !errors.Is(got, real) {
		t.Fatalf("got %v", got)
	}
	if got := retainAgentErr(nil, context.Canceled); !errors.Is(got, context.Canceled) {
		t.Fatalf("got %v", got)
	}
}

func testRoster() *Supervisor {
	return &Supervisor{State: &State{Beams: []Member{
		{Beam: core.Beam{Alias: "alpha"}},
		{Beam: core.Beam{Alias: ""}},
		{Beam: core.Beam{Alias: "beta"}},
	}}}
}

func TestEachAgentCancelledDoesNotRun(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var called atomic.Int32
	err := testRoster().eachAgent(ctx, func(context.Context, Member) error {
		called.Add(1)
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
	if called.Load() != 0 {
		t.Fatalf("called %d", called.Load())
	}
}

func TestEachAgentSkipsEmptyAlias(t *testing.T) {
	var (
		mu      sync.Mutex
		aliases []string
	)
	err := testRoster().eachAgent(context.Background(), func(_ context.Context, m Member) error {
		mu.Lock()
		aliases = append(aliases, m.Alias)
		mu.Unlock()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(aliases) != 2 {
		t.Fatalf("%v", aliases)
	}
	for _, a := range aliases {
		if a == "" {
			t.Fatalf("%v", aliases)
		}
	}
}

func TestEachAgentKeepsFirstRealError(t *testing.T) {
	real := fmt.Errorf("checksum mismatch")
	err := testRoster().eachAgent(context.Background(), func(_ context.Context, m Member) error {
		if m.Alias == "beta" {
			return real
		}
		return context.Canceled
	})
	if !errors.Is(err, real) {
		t.Fatalf("err %v", err)
	}
}
