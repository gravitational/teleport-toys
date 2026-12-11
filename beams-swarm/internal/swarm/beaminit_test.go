package swarm

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeBeamctl keeps services in memory and answers the beamctl calls the
// swarm makes, with the JSON and not-found message beamctl 0.2 prints.
func fakeBeamctl(t *testing.T) (services map[string]*beamInitService, env map[string][]string, calls *[][]string) {
	services, env, calls = map[string]*beamInitService{}, map[string][]string{}, &[][]string{}
	old := runBeamctl
	t.Cleanup(func() { runBeamctl = old })
	matches := func(svc *beamInitService, selector string) bool {
		for _, pair := range strings.Split(selector, ",") {
			key, value, _ := strings.Cut(pair, "=")
			if svc.Labels[key] != value {
				return false
			}
		}
		return true
	}
	runBeamctl = func(_ context.Context, args ...string) ([]byte, error) {
		*calls = append(*calls, args)
		name := args[len(args)-1]
		missing := fmt.Errorf("beamctl %s: exit status 1: Service %s was not found", args[0], name)
		switch args[0] {
		case "list":
			out := map[string]json.RawMessage{}
			for name, svc := range services {
				out[name] = svc.Status
			}
			return json.Marshal(out)
		case "show", "logs":
			svc := services[name]
			if svc == nil {
				return nil, missing
			}
			if args[0] == "logs" {
				return []byte("hello from " + name + "\n"), nil
			}
			return json.Marshal(svc)
		case "start":
			dash := slices.Index(args, "--")
			svc := &beamInitService{Cmd: args[dash+1], Args: args[dash+2:], Labels: map[string]string{},
				Status: json.RawMessage(`{"running":{"main_pid":42,"pty":null}}`)}
			name = args[2]
			for i := 3; i < dash; i += 2 {
				if args[i] == "--labels" {
					key, value, _ := strings.Cut(args[i+1], "=")
					svc.Labels[key] = value
				} else {
					env[name] = append(env[name], args[i+1])
				}
			}
			services[name] = svc
			return []byte("{}"), nil
		case "stop":
			if args[2] == "--selector" {
				for name, svc := range services {
					if matches(svc, args[3]) {
						delete(services, name)
					}
				}
				return nil, nil
			}
			if services[name] == nil {
				return nil, missing
			}
			delete(services, name)
			return nil, nil
		}
		t.Fatalf("unexpected beamctl %q", args)
		return nil, nil
	}
	return services, env, calls
}

func TestBeamInitLifecycleClient(t *testing.T) {
	services, env, calls := fakeBeamctl(t)
	ctx := context.Background()
	labels := map[string]string{"managed-by": "beam-swarm", "component": "researcher"}
	if err := beamInitEnsureService(ctx, "researcher", "/bin/echo", []string{"--name", "hello"}, map[string]string{"HOME": "/home/beams", "B": "x,y"}, labels); err != nil {
		t.Fatal(err)
	}
	if err := beamInitEnsureService(ctx, "researcher", "/bin/echo", []string{"other"}, nil, labels); err != nil {
		t.Fatal(err)
	}
	svc := services["researcher"]
	slices.Sort(env["researcher"])
	if len(*calls) != 3 || svc == nil || svc.Cmd != "/bin/echo" || !slices.Equal(svc.Args, []string{"--name", "hello"}) ||
		svc.Labels["component"] != "researcher" || !slices.Equal(env["researcher"], []string{"B=x,y", "HOME=/home/beams"}) {
		t.Fatalf("an active service must be kept: calls=%q service=%+v env=%q", *calls, svc, env["researcher"])
	}

	// A service that exited is replaced, not kept.
	svc.Status = json.RawMessage(`{"exited":{"reason":"exited","code":3}}`)
	if err := beamInitEnsureService(ctx, "researcher", "/bin/echo", []string{"again"}, nil, labels); err != nil {
		t.Fatal(err)
	}
	if svc := services["researcher"]; svc == nil || !slices.Equal(svc.Args, []string{"again"}) {
		t.Fatalf("exited service not replaced: %+v", svc)
	}

	shown, err := beamInitShow(ctx, "researcher")
	if err != nil || !beamInitServiceActive(shown) {
		t.Fatalf("show %+v err=%v", shown, err)
	}
	logs, err := beamInitLogs(ctx, "researcher")
	if err != nil || !strings.Contains(logs, "hello from researcher") {
		t.Fatalf("logs %q err=%v", logs, err)
	}
	if err := beamInitStopService(ctx, "missing"); err != nil {
		t.Fatalf("stopping a missing service: %v", err)
	}

	services["dashboard"] = &beamInitService{Labels: map[string]string{"managed-by": "beam-swarm", "component": "controller-dashboard"}}
	services["foreign"] = &beamInitService{Labels: map[string]string{"component": "researcher"}}
	if err := guestBeamService([]string{"prune-managed", "--label", "component=researcher"}); err != nil {
		t.Fatal(err)
	}
	if services["researcher"] != nil || services["dashboard"] == nil || services["foreign"] == nil {
		t.Fatalf("prune must remove only managed researchers: %v", services)
	}
}

func TestBeamInitServiceOutcome(t *testing.T) {
	cases := []struct {
		raw     string
		done    bool
		success bool
	}{
		// Shapes beam-init 0.2.0-rc.2 reports.
		{`{"running":{"main_pid":1,"pty":null}}`, false, false},
		{`{"frozen":{"main_pid":1,"pty":null}}`, false, false},
		{`{"exited":{"reason":"exited","code":0}}`, true, true},
		{`{"exited":{"reason":"exited","code":3}}`, true, false},
		{`{"exited":{"reason":"signaled","signal":9,"core_dumped":false}}`, true, false},
		{`{"error":"No such file or directory (os error 2)"}`, true, false},
		{`"stopped"`, true, false},
		{``, false, false},
	}
	for _, tc := range cases {
		done, success, _ := beamInitServiceOutcome(beamInitService{Status: json.RawMessage(tc.raw)})
		if done != tc.done || success != tc.success {
			t.Fatalf("%s: got done=%v success=%v", tc.raw, done, success)
		}
	}
}

func TestLiveBeamInitSmoke(t *testing.T) {
	if os.Getenv("BEAM_SWARM_LIVE_BEAM_INIT") != "1" {
		t.Skip("set BEAM_SWARM_LIVE_BEAM_INIT=1 inside a Beam")
	}
	name := "swarm-smoke-" + newID()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := beamInitEnsureService(ctx, name, "/bin/sh", []string{"-c", "echo $SMOKE; sleep 1"}, map[string]string{"SMOKE": "a b,c"}, map[string]string{
		"managed-by": "beam-swarm",
		"component":  "smoke-test",
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		_ = beamInitStopService(cleanup, name)
	})
	svc, err := beamInitShow(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	if !beamInitServiceActive(svc) || svc.Labels["component"] != "smoke-test" {
		t.Fatalf("service not active: %s %v", svc.Status, svc.Labels)
	}
	for done := false; !done; time.Sleep(200 * time.Millisecond) {
		if svc, err = beamInitShow(ctx, name); err != nil {
			t.Fatal(err)
		}
		var success bool
		if done, success, _ = beamInitServiceOutcome(svc); done && !success {
			t.Fatalf("service failed: %s", svc.Status)
		}
	}
	if logs, err := beamInitLogs(ctx, name); err != nil || !strings.Contains(logs, "a b,c") {
		t.Fatalf("logs %q err=%v", logs, err)
	}
	if err := beamInitPruneManaged(ctx, map[string]string{"managed-by": "beam-swarm", "component": "smoke-test"}); err != nil {
		t.Fatal(err)
	}
	if _, err := beamInitShow(ctx, name); err == nil || !strings.Contains(err.Error(), "was not found") {
		t.Fatalf("prune left the service: %v", err)
	}
}
