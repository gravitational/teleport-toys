package ui

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

func TestProgressLayout(t *testing.T) {
	u, _, _ := testUI(80)
	u.interactive = true
	p := u.BeginProgress("Provisioning Beams", []Resource{
		{ID: "one", Type: "Beam", Name: "central-wing", Operation: "creating", Done: "created"},
		{ID: "two", Type: "Beam", Name: "spiral-battery", Operation: "creating", Done: "created"},
	}, ProgressOptions{Target: 3 * time.Minute})
	defer p.Close()
	p.Start("one", "requesting VM")
	p.Wait("two", time.Now().Add(40*time.Second), "tenant create limit")
	u.mu.Lock()
	view := ansi.Strip(p.viewLocked(time.Now(), true))
	u.mu.Unlock()
	lines := strings.Split(view, "\n")
	for _, word := range []string{"Beam", "Status", "Wait", "Detail", "central-wing", "creating", "spiral-battery", "waiting", "tenant create limit", "3m00s target"} {
		if !strings.Contains(view, word) {
			t.Fatalf("missing %q:\n%s", word, view)
		}
	}
	nameCol, statusCol := strings.Index(lines[0], "Beam"), strings.Index(lines[0], "Status")
	if strings.Index(lines[1], "central-wing") != nameCol || strings.Index(lines[2], "spiral-battery") != nameCol || strings.Index(lines[1], "creating") != statusCol || strings.Index(lines[2], "waiting") != statusCol {
		t.Fatalf("misaligned resource columns:\n%s", view)
	}
	for _, line := range lines {
		if lipgloss.Width(line) > 79 {
			t.Fatalf("line wraps: %q", line)
		}
	}
}

func TestProgressNarrowAndShortTerminal(t *testing.T) {
	u, _, _ := testUI(40)
	resources := make([]Resource, 20)
	for i := range resources {
		resources[i] = Resource{ID: string(rune('a' + i)), Type: "Beam", Name: strings.Repeat("界", 15), Operation: "installing", Done: "ready"}
	}
	p := u.BeginProgress("Runtime", resources, ProgressOptions{})
	defer p.Close()
	p.Start("t", "uploading runtime")
	u.mu.Lock()
	view := ansi.Strip(p.viewLocked(time.Now(), true))
	u.mu.Unlock()
	for _, line := range strings.Split(view, "\n") {
		if lipgloss.Width(line) > 39 {
			t.Fatalf("wide line: %q", line)
		}
	}
	if !strings.Contains(view, "uploading") || !strings.Contains(view, "more Beams") || !strings.Contains(view, "19 pending") || strings.Count(view, "\n")+1 > 23 {
		t.Fatalf("active work hidden or viewport overflow:\n%s", view)
	}
}

func TestProgressDiagnosticsAndCleanup(t *testing.T) {
	u, _, errOut := testUI(80)
	u.interactive = true
	p := u.BeginProgress("Runtime", []Resource{{ID: "a", Type: "Beam", Name: "alpha", Operation: "installing", Done: "ready"}}, ProgressOptions{})
	p.Start("a", "copying roster")
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); u.Warn("persistent diagnostic"); p.Update("a", "", "uploading runtime") }()
	}
	wg.Wait()
	p.Finish("a", "", "", context.Canceled)
	p.Close()
	p.Close() // Idempotent; no orphan ticker or duplicate final output.
	u.Info("after progress")
	got := errOut.String()
	if strings.Count(got, "persistent diagnostic") != 8 || !strings.Contains(got, "cancelled") || !strings.HasSuffix(got, "after progress\n") || strings.Contains(got, "\x1b[?25l") {
		t.Fatalf("diagnostics/cursor/cleanup:\n%s", got)
	}
	if u.progress != nil {
		t.Fatal("progress left attached")
	}
}

func TestProgressPlainLogsQuietAndIndependentCounts(t *testing.T) {
	u, out, errOut := testUI(80)
	for i := 0; i < 2; i++ {
		p := u.BeginProgress("Runtime", []Resource{{ID: "a", Name: "alpha", Operation: "installing", Done: "ready"}}, ProgressOptions{})
		p.Start("a", "detecting CPU architecture")
		if !strings.Contains(errOut.String(), "detecting CPU architecture") {
			t.Fatal("no feedback before completion")
		}
		p.Finish("a", "", "amd64", nil)
		p.Close()
	}
	if strings.Contains(errOut.String(), "\x1b") || strings.Count(errOut.String(), "1 ready") != 2 || strings.Contains(errOut.String(), "2 ready") || out.Len() > 0 {
		t.Fatalf("logs/counts/stdout:\n%s", errOut.String())
	}
	u.quiet = true
	errOut.Reset()
	p := u.BeginProgress("hidden", []Resource{{ID: "b", Name: "beta", Operation: "creating", Done: "created"}}, ProgressOptions{})
	p.Start("b", "hidden")
	p.Close()
	if errOut.Len() != 0 {
		t.Fatal("quiet progress leaked")
	}
	u.Error("still visible")
	if !strings.Contains(errOut.String(), "still visible") {
		t.Fatal("quiet errors hidden")
	}
}

func TestProgressPlainLogsPrintOnlyStatusChanges(t *testing.T) {
	u, _, errOut := testUI(80)
	p := u.BeginProgress("Research", []Resource{{ID: "a", Name: "alpha", Operation: "running", Done: "done"}}, ProgressOptions{})
	for range 3 {
		p.Observe("a", "running", "claude", 1, "")
	}
	p.Observe("a", "waiting", "claude", 1, "hold")
	p.Finish("a", "", "", nil)
	p.Close()
	if n := strings.Count(errOut.String(), "alpha"); n != 3 {
		t.Fatalf("%d alpha lines:\n%s", n, errOut.String())
	}
}

func TestProgressColorsAndUntrustedText(t *testing.T) {
	var out, errOut bytes.Buffer
	u := New(&out, &errOut, Options{Color: ColorAlways})
	p := u.BeginProgress("Beams", []Resource{{ID: "a", Name: "alpha", Operation: "creating", Done: "created"}}, ProgressOptions{})
	p.Start("a", "requesting VM")
	p.Wait("a", time.Now().Add(time.Minute), "quota")
	p.Finish("a", "evil\x1b[2Jname\nnext", "", errors.New("denied\x1b[2J\rline"))
	p.Close()
	got := errOut.String()
	for _, color := range []string{"\x1b[32m", "\x1b[33m", "\x1b[31m"} {
		if !strings.Contains(got, color) {
			t.Fatalf("missing ANSI operation color %q: %q", color, got)
		}
	}
	if strings.Contains(got, "\x1b[2J") || strings.Contains(got, "\r") || !strings.Contains(got, "evilname next") {
		t.Fatalf("terminal injection: %q", got)
	}
}

func TestProgressAddKeepsFailedAndSchedulesNext(t *testing.T) {
	u, _, _ := testUI(120)
	u.interactive = true
	p := u.BeginProgress("Researchers", []Resource{{ID: "a", Type: "Beam", Name: "hidden-atlas", Operation: "installing", Done: "ready"}}, ProgressOptions{})
	defer p.Close()
	p.Finish("a", "", "", errors.New("uname -m on hidden-atlas: exit status 1"))
	p.Add([]Resource{{ID: "b", Type: "Beam", Name: "ember-gateway", Operation: "installing", Done: "ready"}})
	p.Finish("b", "", "amd64", nil)
	u.mu.Lock()
	view := ansi.Strip(p.viewLocked(time.Now(), false))
	u.mu.Unlock()
	if !strings.Contains(view, "hidden-atlas") || !strings.Contains(view, "failed") || !strings.Contains(view, "ember-gateway") || !strings.Contains(view, "ready") {
		t.Fatalf("replica table:\n%s", view)
	}
}

func TestProgressReadyShowsBeamAndLifetime(t *testing.T) {
	u, _, _ := testUI(120)
	u.interactive = true
	created := time.Now().Add(-90 * time.Minute)
	p := u.BeginProgress("Installing runtime", []Resource{{
		ID: "a", Type: "Beam", Name: "ancient-cargo", Operation: "installing", Done: "ready",
		Created: created, Expires: created.Add(24 * time.Hour),
	}}, ProgressOptions{})
	defer p.Close()
	p.Start("a", "detecting CPU architecture")
	p.Finish("a", "", "amd64 · eu-central-1", nil)
	u.mu.Lock()
	view := ansi.Strip(p.viewLocked(time.Now(), false))
	row := p.rows[0]
	sign, _ := p.rowStyle(&row)
	u.mu.Unlock()
	if sign != "+" {
		t.Fatalf("ready row sign %q:\n%s", sign, view)
	}
	for _, word := range []string{"Beam", "ancient-cargo", "ready", "amd64", "up 1h", "expires in 22h"} {
		if !strings.Contains(view, word) {
			t.Fatalf("missing %q:\n%s", word, view)
		}
	}
}

func TestProgressPauseAndResume(t *testing.T) {
	u, _, errOut := testUI(80)
	u.interactive = true
	p := u.BeginProgress("Beams", []Resource{{ID: "a", Name: "alpha", Operation: "creating", Done: "created"}}, ProgressOptions{})
	p.Start("a", "requesting VM")
	resume := u.PauseProgress()
	start := errOut.Len()
	p.Update("a", "waiting", "login required")
	u.Info("login prompt")
	if strings.Contains(errOut.String()[start:], "\x1b") {
		t.Fatal("redraw during interactive login")
	}
	resume()
	p.Finish("a", "", "", nil)
	p.Close()
	if !strings.Contains(errOut.String(), "login prompt") {
		t.Fatal("lost prompt")
	}
}
