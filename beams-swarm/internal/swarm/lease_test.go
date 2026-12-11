package swarm

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/core"
)

func TestRunsAreIndependentDirectories(t *testing.T) {
	root := t.TempDir()
	t.Setenv("BEAM_SWARM_DIR", root)
	a, err := BeginRun("a")
	if err != nil {
		t.Fatal(err)
	}
	b, err := BeginRun("b")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Post(Message{Kind: KindDiscovery, From: "RESEARCHER-a", Text: "only a", Fact: &Fact{Evidence: "tsh status"}}); err != nil {
		t.Fatal(err)
	}
	if err := a.AppendJournal("start", "rising-trace", "hello"); err != nil {
		t.Fatal(err)
	}
	board, err := b.LoadBoard()
	if err != nil {
		t.Fatal(err)
	}
	if len(board) != 0 {
		t.Fatalf("run b saw run a board: %+v", board)
	}
	if err := os.RemoveAll(a.Dir); err != nil {
		t.Fatal(err)
	}
	if _, err := b.LoadControl(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(b.Dir, "control.json")); err != nil {
		t.Fatal(err)
	}
}

func TestLeasesDoNotOverlapActiveRuns(t *testing.T) {
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	a, err := BeginRun("a")
	if err != nil {
		t.Fatal(err)
	}
	release, err := a.holdSupervisor()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	b, err := BeginRun("b")
	if err != nil {
		t.Fatal(err)
	}
	beams := []core.Beam{
		{Alias: "rising-trace", UUID: "u1"},
		{Alias: "true-laser", UUID: "u2"},
		{Alias: "kind-point", UUID: "u3"},
	}
	if err := withLeases(func(book *leaseBook) error {
		return book.claim(a.ID, beams[:2])
	}); err != nil {
		t.Fatal(err)
	}
	err = withLeases(func(book *leaseBook) error {
		return book.claim(b.ID, beams[:1])
	})
	if err == nil || !strings.Contains(err.Error(), "leased by") {
		t.Fatalf("err %v", err)
	}
	loaded, err := loadLeases()
	if err != nil {
		t.Fatal(err)
	}
	got := loaded.available(beams, b.ID, LabBeam{})
	if len(got) != 1 || got[0].Alias != "kind-point" {
		t.Fatalf("free %+v", got)
	}
	if err := a.Finish("none", "operator_stop"); err != nil {
		t.Fatal(err)
	}
	n, err := CleanStaleLeases()
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("released Beams before cleanup confirmed researchers stopped: %d", n)
	}
	loaded, err = loadLeases()
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Beams) != 2 {
		t.Fatalf("leases %+v", loaded.Beams)
	}
}

func TestCleanKeepsLiveLease(t *testing.T) {
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	a, err := BeginRun("a")
	if err != nil {
		t.Fatal(err)
	}
	release, err := a.holdSupervisor()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	if err := withLeases(func(book *leaseBook) error {
		return book.claim(a.ID, []core.Beam{{Alias: "rising-trace", UUID: "u1"}})
	}); err != nil {
		t.Fatal(err)
	}
	n, err := CleanStaleLeases()
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("cleaned a live lease: %d", n)
	}
}

func TestCrashedSupervisorLeasesStayReserved(t *testing.T) {
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	a, err := BeginRun("a")
	if err != nil {
		t.Fatal(err)
	}
	release, err := a.holdSupervisor()
	if err != nil {
		t.Fatal(err)
	}
	beams := []core.Beam{{Alias: "ember-gateway", UUID: "u1"}, {Alias: "open-orbit", UUID: "u2"}}
	if err := withLeases(func(book *leaseBook) error {
		return book.claim(a.ID, beams)
	}); err != nil {
		t.Fatal(err)
	}
	release()
	b, err := BeginRun("b")
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := loadLeases()
	if err != nil {
		t.Fatal(err)
	}
	if got := loaded.available(beams, b.ID, LabBeam{}); len(got) != 0 {
		t.Fatalf("crashed run freed Beams before cleanup: %+v", got)
	}
	err = withLeases(func(book *leaseBook) error {
		return book.claim(b.ID, beams[:1])
	})
	if err == nil || !strings.Contains(err.Error(), "leased by") {
		t.Fatalf("claim during leftover cleanup = %v", err)
	}
}

func TestCleanKeepsLeasesOfInterruptedRuns(t *testing.T) {
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	a, err := BeginRun("a")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.SaveRecord(RunRecord{RunID: a.ID, Started: "2026-10-02T14:00:00Z", Agents: 20}); err != nil {
		t.Fatal(err)
	}
	if err := withLeases(func(book *leaseBook) error {
		return book.claim(a.ID, []core.Beam{{Alias: "stable-photon", UUID: "u1"}})
	}); err != nil {
		t.Fatal(err)
	}
	n, err := CleanStaleLeases()
	if err != nil || n != 0 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	loaded, err := loadLeases()
	if err != nil || len(loaded.Beams) != 1 {
		t.Fatalf("leases %+v %v", loaded.Beams, err)
	}
}

func TestCleanKeepsLeasesOfFinishedRunsUntilReconcile(t *testing.T) {
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	a, err := BeginRun("a")
	if err != nil {
		t.Fatal(err)
	}
	if err := withLeases(func(book *leaseBook) error {
		return book.claim(a.ID, []core.Beam{{Alias: "stable-photon", UUID: "u1"}})
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.Finish("pass", "completed"); err != nil {
		t.Fatal(err)
	}
	n, err := CleanStaleLeases()
	if err != nil || n != 0 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	loaded, err := loadLeases()
	if err != nil || len(loaded.Beams) != 1 {
		t.Fatalf("leases %+v %v", loaded.Beams, err)
	}
}

func TestResolveControlRunRequiresIDWhenMany(t *testing.T) {
	t.Setenv("BEAM_SWARM_DIR", t.TempDir())
	a, err := BeginRun("a")
	if err != nil {
		t.Fatal(err)
	}
	b, err := BeginRun("b")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.SaveRecord(RunRecord{RunID: a.ID, ExperimentID: "external-egress"}); err != nil {
		t.Fatal(err)
	}
	if err := b.SaveRecord(RunRecord{RunID: b.ID, ExperimentID: "smoke-collaboration"}); err != nil {
		t.Fatal(err)
	}
	_, err = resolveControlRun("")
	if err == nil || !strings.Contains(err.Error(), "Multiple runs are active") || !strings.Contains(err.Error(), a.ID) || !strings.Contains(err.Error(), b.ID) {
		t.Fatalf("err %v", err)
	}
	got, err := resolveControlRun(a.ID)
	if err != nil || got.ID != a.ID {
		t.Fatalf("got %+v %v", got, err)
	}
}
