package swarm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func isolateLiveStore(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	t.Setenv("BEAM_SWARM_DIR", root)
	t.Setenv("BEAM_ALIAS", "")
	t.Setenv("BEAM_ID", "")
	t.Setenv("SWARM_CONTROLLER_BEAM", "")
	t.Chdir(root)
	return root
}

func TestControllerWritesAllowedOnLaptop(t *testing.T) {
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	t.Setenv("BEAM_ALIAS", "")
	t.Setenv("BEAM_ID", "")
	t.Setenv("SWARM_CONTROLLER_BEAM", "")
	if err := ControllerWritesAllowed(); err != nil {
		t.Fatal(err)
	}
}

func TestControllerWritesDeniedOnLaptopWhenControllerExists(t *testing.T) {
	root := t.TempDir()
	t.Setenv("BEAM_SWARM_DIR", root)
	t.Setenv("BEAM_ALIAS", "")
	t.Setenv("BEAM_ID", "")
	t.Setenv("SWARM_CONTROLLER_BEAM", "")
	rec := SwarmRecord{
		ID:        "swarm-1",
		Role:      rolePrimary,
		Beam:      "mighty-vault",
		Dashboard: "https://mighty-vault.example.beams.run/",
	}
	data, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "swarm.json"), append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	err = ControllerWritesAllowed()
	if !errors.Is(err, errLaptopNotStore) {
		t.Fatalf("writes: %v", err)
	}
	if !strings.Contains(err.Error(), rec.Dashboard) {
		t.Fatalf("error should name the controller dashboard: %v", err)
	}
	v := ControllerStatus()
	if v.Writes != "denied" || v.Host != "laptop" || v.URL != rec.Dashboard {
		t.Fatalf("%+v", v)
	}
	if _, err := CreateExperimentDraft(ExperimentDraft{ID: "laptop-study", Goal: "Should not write."}); !errors.Is(err, errLaptopNotStore) {
		t.Fatalf("draft: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, experimentsDir, "laptop-study.yaml")); !os.IsNotExist(err) {
		t.Fatal("laptop wrote an experiment into the local store")
	}
}

func TestControllerWritesAllowedOnBeam(t *testing.T) {
	root := t.TempDir()
	t.Setenv("BEAM_SWARM_DIR", root)
	t.Setenv("BEAM_ALIAS", "mighty-vault")
	t.Setenv("BEAM_ID", "uuid-1")
	t.Setenv("SWARM_CONTROLLER_BEAM", "mighty-vault")
	write := func(rec SwarmRecord) {
		t.Helper()
		data, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "swarm.json"), append(data, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(SwarmRecord{ID: "swarm-1", Generation: 1, Role: rolePrimary, Beam: "mighty-vault", Expires: time.Now().Add(20 * time.Hour).UTC().Format(time.RFC3339)})
	if err := ControllerWritesAllowed(); err != nil {
		t.Fatal(err)
	}
	write(SwarmRecord{ID: "swarm-1", Role: rolePrimary, DrainAt: time.Now().Add(-time.Minute).UTC().Format(time.RFC3339), Expires: time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	if !errors.Is(ControllerWritesAllowed(), errControllerDraining) {
		t.Fatalf("draining: %v", ControllerWritesAllowed())
	}
	write(SwarmRecord{ID: "swarm-1", Role: roleStandby, Beam: "next-beam"})
	if !errors.Is(ControllerWritesAllowed(), errControllerStandby) {
		t.Fatalf("standby: %v", ControllerWritesAllowed())
	}
	write(SwarmRecord{ID: "swarm-1", Role: roleHandedOff, Successor: "next-beam"})
	if !errors.Is(ControllerWritesAllowed(), errControllerHandedOff) {
		t.Fatalf("handed off: %v", ControllerWritesAllowed())
	}
}

func TestControllerCanFitRun(t *testing.T) {
	root := t.TempDir()
	t.Setenv("BEAM_SWARM_DIR", root)
	t.Setenv("BEAM_ALIAS", "controller")
	t.Setenv("BEAM_ID", "controller-uuid")
	t.Setenv("SWARM_CONTROLLER_BEAM", "controller")
	write := func(expires time.Time) {
		t.Helper()
		data, err := json.Marshal(SwarmRecord{
			ID: "swarm-1", Generation: 1, Role: rolePrimary,
			Beam: "controller", Expires: expires.UTC().Format(time.RFC3339),
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "swarm.json"), append(data, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(time.Now().Add(5 * time.Hour))
	if err := ControllerCanFitRun(2 * time.Hour); err != nil {
		t.Fatalf("fit: %v", err)
	}
	write(time.Now().Add(90 * time.Minute))
	if err := ControllerCanFitRun(2 * time.Hour); !errors.Is(err, errControllerCapacity) {
		t.Fatalf("capacity: %v", err)
	}
}

func TestControllerStatusDoesNotCreateFiles(t *testing.T) {
	root := t.TempDir()
	t.Setenv("BEAM_SWARM_DIR", root)
	t.Setenv("BEAM_ALIAS", "")
	t.Setenv("SWARM_CONTROLLER_BEAM", "")
	v := ControllerStatus()
	if v.Host != "laptop" || v.Writes != "allowed" || v.Next == "" {
		t.Fatalf("%+v", v)
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatalf("status wrote %v %v", entries, err)
	}
}

func TestControllerViewFromStoreRoot(t *testing.T) {
	root := t.TempDir()
	rec := SwarmRecord{
		ID: "swarm-abc", Generation: 2, Role: rolePrimary, Beam: "mighty-vault",
		Expires: time.Now().Add(5 * time.Hour).UTC().Format(time.RFC3339),
		DrainAt: time.Now().Add(3 * time.Hour).UTC().Format(time.RFC3339),
	}
	data, _ := json.Marshal(rec)
	if err := os.WriteFile(filepath.Join(root, "swarm.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	v := controllerViewFrom(root)
	if v.ID != "swarm-abc" || v.Generation != 2 || v.Beam != "mighty-vault" || v.Writes != "allowed" {
		t.Fatalf("%+v", v)
	}
	if v.Remaining == "" {
		t.Fatal("missing remaining")
	}
}

func TestPeekSwarmMissingIsEmpty(t *testing.T) {
	rec, err := peekSwarm(t.TempDir())
	if err != nil || rec.ID != "" {
		t.Fatalf("%+v %v", rec, err)
	}
}

func TestWithSwarmSkipsUnchangedWrite(t *testing.T) {
	root := t.TempDir()
	t.Setenv("BEAM_SWARM_DIR", root)
	if _, err := os.Stat(filepath.Join(root, "swarm.json")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := withSwarm(func(rec *SwarmRecord) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "swarm.json")); !os.IsNotExist(err) {
		t.Fatal("empty mutation created swarm.json")
	}
}

func TestFormatHorizon(t *testing.T) {
	if got := formatHorizon(90 * time.Minute); got != "1h 30m" {
		t.Fatal(got)
	}
	if got := formatHorizon(40 * time.Second); got != "under a minute" {
		t.Fatal(got)
	}
}

func TestParsePublishURL(t *testing.T) {
	cases := map[string]string{
		"Beam service exposed.\n\nURL:    https://warm-orbit.example.teleport.sh/\n": "https://warm-orbit.example.teleport.sh/",
		`{"url":"https://mighty-vault.example.beams.run/"}`:                          "https://mighty-vault.example.beams.run/",
		`{"public_addr":"mighty-vault.example.beams.run"}`:                           "https://mighty-vault.example.beams.run",
		"dashboard http://127.0.0.1:7777":                                            "",
		"":                                                                           "",
	}
	for in, want := range cases {
		if got := parsePublishURL(in); got != want {
			t.Errorf("parsePublishURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestInitSpinMatchesTshStatusLines(t *testing.T) {
	cases := []struct {
		status, detail, name, want string
		retry                      time.Time
	}{
		{status: "creating", want: "Creating controller Beam..."},
		{status: "creating", detail: "retry 2", want: "Creating controller Beam (retry 2)..."},
		{status: "creating", name: "sonic-echo", want: "Creating sonic-echo..."},
		{status: "waiting", want: "Waiting on tenant create limit..."},
	}
	for _, tc := range cases {
		got := initSpin(tc.status, tc.detail, tc.retry, tc.name)
		if got != tc.want {
			t.Errorf("initSpin(%q,%q,%v,%q) = %q, want %q", tc.status, tc.detail, tc.retry, tc.name, got, tc.want)
		}
	}
	got := initSpin("waiting", "tenant create limit", time.Now().Add(90*time.Second), "")
	if !strings.HasPrefix(got, "Waiting on tenant create limit (1m") || !strings.HasSuffix(got, ")...") {
		t.Fatalf("retry wait: %q", got)
	}
}

func TestFailedSuccessorInstallRetriesOnTheSameBeam(t *testing.T) {
	isolateLiveStore(t)
	t.Setenv("BEAM_ALIAS", "ctl")
	now := time.Now()
	if err := withSwarm(func(r *SwarmRecord) error {
		r.Role, r.Beam, r.Expires = rolePrimary, "ctl", now.Add(time.Hour).UTC().Format(time.RFC3339)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	adds := 0
	c := &Supervisor{State: &State{}, Client: &Client{User: "owner@example.test", transport: func(_ context.Context, args []string, _ time.Duration) (Result, error) {
		switch {
		case len(args) > 1 && args[1] == "add":
			adds++
			return Result{Stdout: `{"id":"next","uuid":"u-next","owner":"owner@example.test"}`}, nil
		case len(args) > 1 && args[1] == "ls":
			return Result{Stdout: `[{"id":"ctl","uuid":"u-ctl","owner":"owner@example.test"},{"id":"next","uuid":"u-next","owner":"owner@example.test"}]`}, nil
		}
		return Result{Code: 1, Stderr: `ERROR: beam "next" is not ready to accept SSH connections`}, fmt.Errorf("exit status 1")
	}}}
	for attempt := 1; attempt <= 2; attempt++ {
		rec, err := LoadSwarmRecord()
		if err != nil {
			t.Fatal(err)
		}
		if err := c.maybeSpawnSuccessor(context.Background(), rec, now); err == nil {
			t.Fatal("install on an unready Beam succeeded")
		}
		rec, _ = LoadSwarmRecord()
		if rec.Successor != "" || rec.SuccessorUUID != "u-next" || adds != 1 {
			t.Fatalf("attempt %d: successor=%q uuid=%q adds=%d", attempt, rec.Successor, rec.SuccessorUUID, adds)
		}
	}
}

func TestControllerShellFindsTheStoreOutsideACheckout(t *testing.T) {
	home := t.TempDir()
	old := remoteSwarmHome
	remoteSwarmHome = home
	t.Cleanup(func() { remoteSwarmHome = old })
	for _, k := range []string{"BEAM_SWARM_DIR", "SWARM_CONTROLLER_BEAM", "BEAM_ALIAS", "BEAM_ID"} {
		t.Setenv(k, "")
	}
	t.Chdir(t.TempDir())
	if _, err := SwarmDir(); err == nil || onControllerBeam() {
		t.Fatal("a plain directory is not a controller")
	}
	mustWrite(t, filepath.Join(home, ".swarm", "swarm.json"), "{}")
	if dir, err := SwarmDir(); err != nil || dir != filepath.Join(home, ".swarm") {
		t.Fatalf("store %q %v", dir, err)
	}
	if got := storeExperimentsDir(); got != filepath.Join(home, ".swarm", experimentsDir) {
		t.Fatalf("catalog %q", got)
	}
}
