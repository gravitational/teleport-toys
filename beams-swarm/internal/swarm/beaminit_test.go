package swarm

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestBeamInitLifecycleClient(t *testing.T) {
	oldSocket := beamInitSocket
	// macOS test directories can exceed the Unix socket path length limit.
	socketDir, err := os.MkdirTemp("/tmp", "swarm-beam-init-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	beamInitSocket = filepath.Join(socketDir, "beam-init.sock")
	t.Cleanup(func() { beamInitSocket = oldSocket })

	var (
		mu      sync.Mutex
		created int
		deleted int
		service *beamInitService
	)
	mux := http.NewServeMux()
	mux.HandleFunc("/services", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		out := map[string]json.RawMessage{}
		if service != nil {
			out["researcher"] = service.Status
		}
		_ = json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("/service/researcher", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodPost:
			var spec beamInitCreateService
			if err := json.NewDecoder(r.Body).Decode(&spec); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			created++
			service = &beamInitService{
				Cmd:    spec.Cmd,
				Args:   spec.Args,
				Status: json.RawMessage(`{"Running":{"main_pid":42,"pty":null}}`),
				Labels: spec.Labels,
			}
		case http.MethodDelete:
			deleted++
			service = nil
		default:
			http.Error(w, "method", http.StatusMethodNotAllowed)
		}
	})
	mux.HandleFunc("/service/researcher/show", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if service == nil {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(service)
	})
	mux.HandleFunc("/service/researcher/logs", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("hello from beam-init\n"))
	})

	ln, err := net.Listen("unix", beamInitSocket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	labels := map[string]string{"managed-by": "beam-swarm", "component": "researcher"}
	if err := beamInitEnsureService(ctx, "researcher", "/bin/echo", []string{"hello"}, map[string]string{"HOME": "/home/beams"}, labels); err != nil {
		t.Fatal(err)
	}
	if err := beamInitEnsureService(ctx, "researcher", "/bin/echo", []string{"hello"}, nil, labels); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if created != 1 || service == nil || service.Cmd != "/bin/echo" || service.Labels["component"] != "researcher" {
		t.Fatalf("create state created=%d service=%+v", created, service)
	}
	mu.Unlock()

	logs, err := beamInitLogs(ctx, "researcher")
	if err != nil || !strings.Contains(logs, "hello from beam-init") {
		t.Fatalf("logs %q err=%v", logs, err)
	}
	if err := beamInitPruneManaged(ctx, map[string]string{"component": "researcher"}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if deleted != 1 || service != nil {
		t.Fatalf("prune deleted=%d service=%+v", deleted, service)
	}
}

func TestBeamInitServiceOutcome(t *testing.T) {
	cases := []struct {
		raw     string
		done    bool
		success bool
	}{
		{`{"Running":{"main_pid":1,"pty":null}}`, false, false},
		{`{"Frozen":{"main_pid":1,"pty":null}}`, false, false},
		{`{"Exited":0}`, true, true},
		{`{"Exited":256}`, true, false},
		{`{"Error":"boom"}`, true, false},
		{`"Stopped"`, true, false},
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
	if _, err := os.Stat(defaultBeamInitSocket); err != nil {
		t.Fatalf("beam-init socket: %v", err)
	}
	oldSocket := beamInitSocket
	beamInitSocket = defaultBeamInitSocket
	t.Cleanup(func() { beamInitSocket = oldSocket })

	name := "swarm-smoke-" + newID()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := beamInitEnsureService(ctx, name, "/bin/sh", []string{"-lc", "sleep 2"}, nil, map[string]string{
		"managed-by": "beam-swarm",
		"component":  "smoke-test",
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		_ = beamInitStopService(cleanup, name, true)
	})
	svc, err := beamInitShow(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	if !beamInitServiceActive(svc) {
		t.Fatalf("service not active: %s", svc.Status)
	}
}
