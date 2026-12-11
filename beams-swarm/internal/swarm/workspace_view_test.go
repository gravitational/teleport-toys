package swarm

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/core"
)

func TestWorkspacePoolSeparatesAvailabilityFromRunActivity(t *testing.T) {
	root, catalog := t.TempDir(), t.TempDir()
	now := time.Now().UTC()
	write := func(path string, value any) {
		t.Helper()
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	st := State{User: "alice", Proxy: "example.teleport.sh", LabBeam: LabBeam{Alias: "lab"}}
	for _, alias := range []string{"available", "assigned", "quarantined", "stale", "expired", "lab", "cleaning"} {
		end := now.Add(time.Hour)
		if alias == "expired" {
			end = now.Add(-time.Minute)
		}
		st.Beams = append(st.Beams, Member{Beam: core.Beam{Alias: alias, UUID: alias + "-uuid", Expires: end}})
	}
	write(filepath.Join(root, "state.json"), st)
	write(filepath.Join(root, "runs/run-active001/run.json"), RunRecord{RunID: "run-active001"})
	write(filepath.Join(root, "runs/run-quarantine001/run.json"), RunRecord{RunID: "run-quarantine001", Quarantined: true})
	write(filepath.Join(root, "runs/run-stale001/run.json"), RunRecord{RunID: "run-stale001", TerminatedAt: "2026-10-05T12:00:00Z"})
	write(filepath.Join(root, "runs/run-stale001/supervisor.lock"), "")
	write(filepath.Join(root, "runs/run-cleaning001/run.json"), RunRecord{RunID: "run-cleaning001", Quarantined: true, TerminatedAt: "2026-10-05T12:00:00Z"})
	for _, id := range []string{"run-active001", "run-quarantine001"} {
		lock, err := processLock(filepath.Join(root, "runs", id, "supervisor.lock"))
		if err != nil {
			t.Fatal(err)
		}
		defer unlockProcess(lock)
	}
	book := leaseBook{Beams: map[string]BeamLease{"assigned": {RunID: "run-active001"}, "expired": {RunID: "run-active001"}, "quarantined": {RunID: "run-quarantine001"}, "stale": {RunID: "run-stale001"}, "cleaning": {RunID: "run-cleaning001"}}}
	leasePath := filepath.Join(root, "leases.json")
	write(leasePath, book)
	before, _ := os.ReadFile(leasePath)
	store := &RunStore{root: root}
	v := store.workspaceAt(catalog, now)
	if v.User != "alice" || v.Cluster != "example.teleport.sh" || len(v.Researchers) != 6 {
		t.Fatalf("workspace = %+v", v)
	}
	want := map[string]string{"available": "available", "assigned": "assigned", "quarantined": "reserved", "stale": "available", "expired": "expired", "cleaning": "reserved"}
	for _, p := range v.Researchers {
		if p.State != want[p.Alias] {
			t.Errorf("%s state = %s", p.Alias, p.State)
		}
	}
	after, _ := os.ReadFile(leasePath)
	if string(before) != string(after) {
		t.Fatal("observer rewrote leases")
	}
	if _, err := os.Stat(filepath.Join(root, "leases.lock")); !os.IsNotExist(err) {
		t.Fatal("observer created lease lock")
	}
	// An unreadable assignment book must never turn busy researchers into available ones.
	if err := os.WriteFile(leasePath, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, p := range store.workspaceAt(catalog, now).Researchers {
		if p.State == "available" {
			t.Fatal("invented availability with corrupt leases")
		}
	}
}

func TestWorkspaceCatalogProjectsBriefWithoutExecutingCommands(t *testing.T) {
	catalog := t.TempDir()
	definition := "id: documentation-review\ngoal: 'Review documents rt-0123456789abcdef'\nlimits:\n  agents: 4\n  deadline: 20m\nrunner:\n  env:\n    SECRET: do-not-publish\nsetup:\n  - command: touch /should-not-exist\n"
	if err := os.WriteFile(filepath.Join(catalog, "review.yaml"), []byte(definition), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(catalog, "broken.yml"), []byte("id: ["), 0600); err != nil {
		t.Fatal(err)
	}
	v := (&RunStore{root: t.TempDir()}).workspaceAt(catalog, time.Now())
	if len(v.Experiments) != 2 {
		t.Fatalf("definitions = %+v", v.Experiments)
	}
	var good DefinitionView
	for _, d := range v.Experiments {
		if d.Name == "review" {
			good = d
		}
		if d.Name == "broken" && d.Error == "" {
			t.Fatal("invalid YAML shown as usable")
		}
	}
	if good.ID != "documentation-review" || good.Agents != 4 || good.Deadline != "20m" || !strings.Contains(good.Goal, "[redacted]") {
		t.Fatalf("brief = %+v", good)
	}
	data, _ := json.Marshal(v)
	if strings.Contains(string(data), "do-not-publish") || strings.Contains(string(data), "touch") {
		t.Fatal("catalog exposed execution configuration")
	}
}

func TestWorkspaceCatalogHidesBundledLabExperiments(t *testing.T) {
	catalog := t.TempDir()
	files := map[string]string{
		"puffin.yaml":       "id: puffin\nexample: true\ngoal: Find a photo.\n",
		"smoke-single.yaml": "id: smoke-single\ngoal: Find the token.\n",
		"my-study.yaml":     "id: my-study\ngoal: Operator written goal.\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(catalog, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	v := (&RunStore{root: t.TempDir()}).workspaceAt(catalog, time.Now())
	got := map[string]bool{}
	for _, d := range v.Experiments {
		got[d.Name] = d.Example
	}
	if !got["puffin"] || got["smoke-single"] || !mapHas(got, "my-study") {
		t.Fatalf("catalog = %+v", v.Experiments)
	}
	if got["my-study"] {
		t.Fatal("operator experiment marked as example")
	}
}

func mapHas(m map[string]bool, key string) bool {
	_, ok := m[key]
	return ok
}

func TestDashboardWorkspaceDoesNotWriteState(t *testing.T) {
	root := t.TempDir()
	rr := httptest.NewRecorder()
	DashboardHandler(&RunStore{root: root}).ServeHTTP(rr, httptest.NewRequest("GET", "/api/workspace", nil))
	if rr.Code != 200 {
		t.Fatalf("status = %d", rr.Code)
	}
	var v WorkspaceView
	if err := json.Unmarshal(rr.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if v.Researchers == nil || v.Experiments == nil {
		t.Fatal("missing collections")
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatalf("observer wrote files: %v, %v", entries, err)
	}
}
