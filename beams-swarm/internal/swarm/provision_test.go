package swarm

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/core"
	"github.com/gravitational/teleport-toys/beams-swarm/internal/ui"
)

func quietProvisionUI(t *testing.T) {
	t.Helper()
	old := ui.Active
	ui.Active = ui.New(io.Discard, io.Discard, ui.Options{Quiet: true, Color: ui.ColorNever})
	t.Cleanup(func() { ui.Active = old })
}

func TestCreateTwentyBeamsUsesBoundedParallelism(t *testing.T) {
	quietProvisionUI(t)
	started := make(chan struct{}, 20)
	release := make(chan struct{})
	var calls, inFlight, peak atomic.Int32
	c := &Supervisor{State: &State{}, Client: &Client{User: "owner", transport: func(ctx context.Context, args []string, _ time.Duration) (Result, error) {
		if len(args) < 2 || args[1] != "add" {
			return Result{}, fmt.Errorf("unexpected per-Beam request: %v", args)
		}
		n := calls.Add(1)
		active := inFlight.Add(1)
		defer inFlight.Add(-1)
		for old := peak.Load(); active > old && !peak.CompareAndSwap(old, active); old = peak.Load() {
		}
		started <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
			return Result{}, ctx.Err()
		}
		return Result{Stdout: fmt.Sprintf(`{"id":"beam-%02d","uuid":"u-%02d","owner":"owner"}`, n, n)}, nil
	}}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	var beams []core.Beam
	go func() { var err error; beams, err = c.createBeams(ctx, 20); done <- err }()
	for i := 0; i < beamCreateWorkers; i++ {
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal("creates remained serial")
		}
	}
	if calls.Load() != beamCreateWorkers {
		t.Fatalf("in-flight creates=%d", calls.Load())
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, b := range beams {
		if b.UUID == "" || seen[b.UUID] {
			t.Fatalf("missing/duplicate result: %+v", b)
		}
		seen[b.UUID] = true
	}
	if len(beams) != 20 || calls.Load() != 20 || peak.Load() != beamCreateWorkers {
		t.Fatalf("beams=%d calls=%d peak=%d", len(beams), calls.Load(), peak.Load())
	}
}

func TestCreatePoolCancellationStopsQueuedRequests(t *testing.T) {
	quietProvisionUI(t)
	started := make(chan struct{}, beamCreateWorkers)
	var calls atomic.Int32
	c := &Supervisor{State: &State{}, Client: &Client{User: "owner", transport: func(ctx context.Context, _ []string, _ time.Duration) (Result, error) {
		calls.Add(1)
		started <- struct{}{}
		<-ctx.Done()
		return Result{}, ctx.Err()
	}}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := c.createBeams(ctx, 20); done <- err }()
	for i := 0; i < beamCreateWorkers; i++ {
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("worker did not start")
		}
	}
	cancel()
	select {
	case err := <-done:
		if err != context.Canceled {
			t.Fatalf("err=%v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("create cancellation hung")
	}
	if calls.Load() != beamCreateWorkers {
		t.Fatalf("queued requests started after cancellation: %d", calls.Load())
	}
}

func TestCreateGateSharesCooldown(t *testing.T) {
	old := beamCreateBackoff
	beamCreateBackoff = 30 * time.Millisecond
	t.Cleanup(func() { beamCreateBackoff = old })
	g := &createGate{}
	until := g.delay()
	var wg sync.WaitGroup
	var calls atomic.Int32
	c := &Supervisor{Client: &Client{User: "owner", transport: func(_ context.Context, _ []string, _ time.Duration) (Result, error) {
		if time.Now().Before(until) {
			return Result{}, fmt.Errorf("request before tenant cooldown ended")
		}
		calls.Add(1)
		return Result{Stdout: `{"id":"beam","uuid":"uuid","owner":"owner"}`}, nil
	}}}
	for i := 0; i < beamCreateWorkers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := c.createBeam(context.Background(), g, false, nil, nil); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if calls.Load() != beamCreateWorkers {
		t.Fatalf("calls=%d", calls.Load())
	}
}

func TestCreateBeamStaysWaitingWhileProbingLimit(t *testing.T) {
	prev := beamCreateBackoff
	beamCreateBackoff = 0
	t.Cleanup(func() { beamCreateBackoff = prev })
	adds := 0
	var statuses []string
	c := &Supervisor{Client: &Client{User: "owner", transport: func(_ context.Context, args []string, _ time.Duration) (Result, error) {
		if len(args) < 2 || args[1] != "add" {
			return Result{}, fmt.Errorf("unexpected %v", args)
		}
		adds++
		if adds < 4 {
			return Result{Stderr: "ERROR: limit exceeded; please try again later", Code: 1}, fmt.Errorf("exit status 1")
		}
		return Result{Stdout: `{"id":"beam","uuid":"uuid","owner":"owner"}`}, nil
	}}}
	if _, err := c.createBeam(context.Background(), &createGate{}, false, func(status, _ string, _ time.Time) {
		statuses = append(statuses, status)
	}, nil); err != nil {
		t.Fatal(err)
	}
	sawWait := false
	for _, status := range statuses {
		if status == "waiting" {
			sawWait = true
			continue
		}
		if sawWait && status == "creating" {
			t.Fatalf("status flipped back to creating: %v", statuses)
		}
	}
	if !sawWait {
		t.Fatalf("never waited: %v", statuses)
	}
}

func TestCreateGateCancellationAndFailedJSON(t *testing.T) {
	g := &createGate{until: time.Now().Add(time.Hour)}
	ctx, cancel := context.WithCancel(context.Background())
	err := g.wait(ctx, func(time.Time) { cancel() })
	if err != context.Canceled {
		t.Fatalf("cooldown ignored cancellation: %v", err)
	}
	calls := 0
	c := &Supervisor{Client: &Client{User: "owner", transport: func(context.Context, []string, time.Duration) (Result, error) {
		calls++
		return Result{Stdout: `{"id":"beam","uuid":"uuid"}`, Stderr: "request failed", Code: 1}, nil
	}}}
	_, err = c.createBeam(context.Background(), &createGate{}, true, nil, nil)
	if err == nil || calls != 1 {
		t.Fatalf("failed request was accepted/retried: calls=%d err=%v", calls, err)
	}
}

func TestRuntimeReportsStagesAndReusesMatchingBinary(t *testing.T) {
	c := fakeSupervisor(t, func(context.Context, string) (Result, error) { return Result{}, nil })
	m := Member{Beam: core.Beam{Alias: "alpha", UUID: "u-alpha", Owner: c.Client.User}}
	var stages []string
	arch, err := c.pushGuestMember(context.Background(), m, "roster.json", func(stage string) { stages = append(stages, stage) })
	if err != nil || arch != "amd64" {
		t.Fatalf("arch=%q err=%v", arch, err)
	}
	text := strings.Join(stages, "\n")
	for _, want := range []string{"detecting CPU architecture", "preparing linux/amd64", "copying roster", "checking installed runtime checksum", "reusing matching runtime", "writing researcher identity"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing stage %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "uploading runtime") {
		t.Fatal("matching runtime reuploaded")
	}
}

func TestPushGuestInstallsAllBeamsConcurrently(t *testing.T) {
	quietProvisionUI(t)
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	const n = 20
	bin := filepath.Join(t.TempDir(), "guest")
	mustWrite(t, bin, "mock guest bytes")
	sum, _ := fileSHA256(bin)
	guestBuildMu.Lock()
	old, exists := guestBuildPath["amd64"]
	guestBuildPath["amd64"] = bin
	guestBuildMu.Unlock()
	t.Cleanup(func() {
		guestBuildMu.Lock()
		defer guestBuildMu.Unlock()
		if exists {
			guestBuildPath["amd64"] = old
		} else {
			delete(guestBuildPath, "amd64")
		}
	})
	started := make(chan struct{}, n)
	release := make(chan struct{})
	var inFlight, peak atomic.Int32
	roster := make([]Member, n)
	for i := range roster {
		roster[i] = Member{Beam: core.Beam{Alias: fmt.Sprintf("b-%02d", i), UUID: fmt.Sprintf("u-%02d", i), Owner: "owner"}}
	}
	c := &Supervisor{Client: &Client{User: "owner", transport: func(ctx context.Context, args []string, _ time.Duration) (Result, error) {
		if len(args) > 4 && args[1] == "exec" && args[4] == "uname" {
			active := inFlight.Add(1)
			defer inFlight.Add(-1)
			for old := peak.Load(); active > old && !peak.CompareAndSwap(old, active); old = peak.Load() {
			}
			started <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
				return Result{}, ctx.Err()
			}
			return Result{Stdout: "x86_64"}, nil
		}
		if len(args) > 4 && args[1] == "exec" && args[4] == "sha256sum" {
			return Result{Stdout: sum + "  guest"}, nil
		}
		return Result{}, nil
	}}, State: &State{Beams: roster}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- c.pushGuest(ctx) }()
	for i := 0; i < n; i++ {
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal("install remained capped")
		}
	}
	if peak.Load() != n {
		t.Fatalf("peak=%d want %d", peak.Load(), n)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestPushGuestKeepsInstallingAfterOneUnameFailure(t *testing.T) {
	quietProvisionUI(t)
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	bin := filepath.Join(t.TempDir(), "guest")
	mustWrite(t, bin, "mock guest bytes")
	sum, _ := fileSHA256(bin)
	guestBuildMu.Lock()
	old, exists := guestBuildPath["amd64"]
	guestBuildPath["amd64"] = bin
	guestBuildMu.Unlock()
	t.Cleanup(func() {
		guestBuildMu.Lock()
		defer guestBuildMu.Unlock()
		if exists {
			guestBuildPath["amd64"] = old
		} else {
			delete(guestBuildPath, "amd64")
		}
	})
	var unames atomic.Int32
	roster := []Member{
		{Beam: core.Beam{Alias: "narrow-zone", UUID: "u-fail", Owner: "owner"}},
		{Beam: core.Beam{Alias: "open-orbit", UUID: "u-ok", Owner: "owner"}},
	}
	c := &Supervisor{Client: &Client{User: "owner", transport: func(_ context.Context, args []string, _ time.Duration) (Result, error) {
		if len(args) > 4 && args[1] == "exec" && args[4] == "uname" {
			unames.Add(1)
			if args[2] == "narrow-zone" {
				return Result{Code: 1}, fmt.Errorf("exit status 1")
			}
			return Result{Stdout: "x86_64"}, nil
		}
		if len(args) > 4 && args[1] == "exec" && args[4] == "sha256sum" {
			return Result{Stdout: sum + "  guest"}, nil
		}
		return Result{}, nil
	}}, State: &State{Beams: roster}}
	err := c.pushGuest(context.Background())
	if err == nil || !strings.Contains(err.Error(), "narrow-zone") {
		t.Fatalf("err %v", err)
	}
	if unames.Load() < 4 {
		t.Fatalf("sibling uname was cancelled: unames=%d", unames.Load())
	}
}

func TestPushGuestReplacesUnreachableWithSpare(t *testing.T) {
	quietProvisionUI(t)
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	bin := filepath.Join(t.TempDir(), "guest")
	mustWrite(t, bin, "mock guest bytes")
	sum, _ := fileSHA256(bin)
	guestBuildMu.Lock()
	old, exists := guestBuildPath["amd64"]
	guestBuildPath["amd64"] = bin
	guestBuildMu.Unlock()
	t.Cleanup(func() {
		guestBuildMu.Lock()
		defer guestBuildMu.Unlock()
		if exists {
			guestBuildPath["amd64"] = old
		} else {
			delete(guestBuildPath, "amd64")
		}
	})
	rc, err := BeginRun("install")
	if err != nil {
		t.Fatal(err)
	}
	fail := Member{Beam: core.Beam{Alias: "narrow-zone", UUID: "u-fail", Owner: "owner"}}
	ok := Member{Beam: core.Beam{Alias: "open-orbit", UUID: "u-ok", Owner: "owner"}}
	owners := Member{Beam: core.Beam{Alias: "all-roles", UUID: "u-all", Owner: "owner"}}
	spare := Member{Beam: core.Beam{Alias: "ember-gateway", UUID: "u-spare", Owner: "owner", Roles: []string{researcherRole}}}
	c := &Supervisor{
		Client: &Client{User: "owner", transport: func(_ context.Context, args []string, _ time.Duration) (Result, error) {
			if len(args) > 4 && args[1] == "exec" && args[4] == "uname" {
				if args[2] == "narrow-zone" {
					return Result{Code: 1}, fmt.Errorf("exit status 1")
				}
				return Result{Stdout: "x86_64"}, nil
			}
			if len(args) > 4 && args[1] == "exec" && args[4] == "sha256sum" {
				return Result{Stdout: sum + "  guest"}, nil
			}
			return Result{}, nil
		}},
		State: &State{Beams: []Member{fail, ok, owners, spare}},
		Run:   rc,
	}
	c.Run.Members = []Member{fail, ok}
	if err := c.pushGuest(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, m := range c.Run.Members {
		got[m.Alias] = true
	}
	if got["narrow-zone"] || got["all-roles"] || !got["ember-gateway"] || !got["open-orbit"] {
		t.Fatalf("roster %+v", c.Run.Members)
	}
}

func TestPushGuestDoesNotRescheduleFailedBeam(t *testing.T) {
	quietProvisionUI(t)
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	bin := filepath.Join(t.TempDir(), "guest")
	mustWrite(t, bin, "mock guest bytes")
	sum, _ := fileSHA256(bin)
	guestBuildMu.Lock()
	old, exists := guestBuildPath["amd64"]
	guestBuildPath["amd64"] = bin
	guestBuildMu.Unlock()
	t.Cleanup(func() {
		guestBuildMu.Lock()
		defer guestBuildMu.Unlock()
		if exists {
			guestBuildPath["amd64"] = old
		} else {
			delete(guestBuildPath, "amd64")
		}
	})
	rc, err := BeginRun("install")
	if err != nil {
		t.Fatal(err)
	}
	fail := Member{Beam: core.Beam{Alias: "narrow-zone", UUID: "u-fail", Owner: "owner"}}
	ok := Member{Beam: core.Beam{Alias: "open-orbit", UUID: "u-ok", Owner: "owner"}}
	c := &Supervisor{
		Client: &Client{User: "owner", transport: func(_ context.Context, args []string, _ time.Duration) (Result, error) {
			if len(args) > 1 && args[1] == "add" {
				return Result{Code: 1}, fmt.Errorf("quota")
			}
			if len(args) > 4 && args[1] == "exec" && args[4] == "uname" {
				if args[2] == "narrow-zone" {
					return Result{Code: 1}, fmt.Errorf("exit status 1")
				}
				return Result{Stdout: "x86_64"}, nil
			}
			if len(args) > 4 && args[1] == "exec" && args[4] == "sha256sum" {
				return Result{Stdout: sum + "  guest"}, nil
			}
			return Result{}, nil
		}},
		State: &State{Beams: []Member{fail, ok}},
		Run:   rc,
	}
	c.Run.Members = []Member{fail, ok}
	err = c.pushGuest(context.Background())
	if err == nil || !strings.Contains(err.Error(), "narrow-zone") {
		t.Fatalf("err %v", err)
	}
	if strings.Contains(err.Error(), "uname -m") {
		t.Fatalf("raw uname leaked as the run error: %v", err)
	}
}

func TestPushGuestReplacesFailedBeamsOnlyOnce(t *testing.T) {
	quietProvisionUI(t)
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	bin := filepath.Join(t.TempDir(), "guest")
	mustWrite(t, bin, "mock guest bytes")
	guestBuildMu.Lock()
	old, exists := guestBuildPath["amd64"]
	guestBuildPath["amd64"] = bin
	guestBuildMu.Unlock()
	t.Cleanup(func() {
		guestBuildMu.Lock()
		defer guestBuildMu.Unlock()
		if exists {
			guestBuildPath["amd64"] = old
		} else {
			delete(guestBuildPath, "amd64")
		}
	})
	rc, err := BeginRun("install")
	if err != nil {
		t.Fatal(err)
	}
	var adds atomic.Int32
	roster := []Member{
		{Beam: core.Beam{Alias: "first", UUID: "u-first", Owner: "owner"}},
		{Beam: core.Beam{Alias: "second", UUID: "u-second", Owner: "owner"}},
	}
	c := &Supervisor{
		Client: &Client{User: "owner", transport: func(_ context.Context, args []string, _ time.Duration) (Result, error) {
			if len(args) > 1 && args[1] == "add" {
				n := adds.Add(1)
				if n > 6 {
					return Result{Code: 1}, fmt.Errorf("quota")
				}
				return Result{Stdout: fmt.Sprintf(`{"id":"new-%d","uuid":"u-new-%d","owner":"owner"}`, n, n)}, nil
			}
			if len(args) > 4 && args[1] == "exec" && args[4] == "uname" {
				return Result{Code: 1}, fmt.Errorf("exit status 1")
			}
			return Result{}, nil
		}},
		State: &State{Beams: roster},
		Run:   rc,
	}
	c.Run.Members = roster
	err = c.pushGuest(context.Background())
	if err == nil || !strings.Contains(err.Error(), "new-") {
		t.Fatalf("err %v", err)
	}
	if adds.Load() != 2 {
		t.Fatalf("created %d replacement Beams for 2 researchers", adds.Load())
	}
}
