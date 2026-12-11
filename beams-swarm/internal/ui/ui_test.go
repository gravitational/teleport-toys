package ui

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
)

func testUI(width int) (*UI, *bytes.Buffer, *bytes.Buffer) {
	var out, errOut bytes.Buffer
	u := New(&out, &errOut, Options{Color: ColorNever})
	u.width = width
	u.interactive = false
	return u, &out, &errOut
}

func TestUISuccessSnapshot(t *testing.T) {
	u, out, errOut := testUI(80)
	previous := Active
	Active = u
	t.Cleanup(func() { Active = previous })

	u.Banner("Swarm", "")
	_ = u.RunStage(1, 4, "Preflight", func() (string, error) { return "4 beams", nil })
	_ = u.RunStage(2, 4, "Read-only matrix", func() (string, error) { return "12 commands", nil })
	u.Section("Run complete")
	u.Field("Evidence", "findings/evidence/2026-09-16T120000Z")
	u.Field("Commands", "12")
	u.OutputPath("findings/evidence/2026-09-16T120000Z")

	got := errOut.String()
	for _, want := range []string{
		"Swarm",
		"+ Preflight",
		"1/4",
		"done",
		"4 beams",
		"+ Read-only matrix",
		"2/4",
		"12 commands",
		"Run complete",
		"Evidence:",
		"findings/evidence/2026-09-16T120000Z",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("stderr missing %q\n%s", want, got)
		}
	}
	if strings.Contains(got, "[1/4]") || strings.Contains(got, "----") {
		t.Fatalf("old header leaked:\n%s", got)
	}
	if out.String() != "findings/evidence/2026-09-16T120000Z\n" {
		t.Fatalf("stdout=%q", out.String())
	}
}

func TestUIQuietAndErrorSnapshots(t *testing.T) {
	u, out, errOut := testUI(80)
	u.quiet = true
	u.Banner("Swarm", "")
	u.Section("hidden")
	u.Warn("hidden")
	u.OutputPath("/tmp/evidence")
	if errOut.Len() != 0 {
		t.Fatalf("quiet leaked stderr: %s", errOut.String())
	}
	if out.String() != "/tmp/evidence\n" {
		t.Fatalf("stdout=%q", out.String())
	}

	u, _, errOut = testUI(80)
	p := u.BeginProgress("Probe", []Resource{{ID: "probe", Name: "Deep probe", Operation: "checking", Done: "done"}}, ProgressOptions{})
	p.Finish("probe", "", "", context.Canceled)
	p.Close()
	u.Error("Deep probe failed because tsh returned an error")
	got := errOut.String()
	if !strings.Contains(got, "cancelled") || !strings.Contains(got, "error: Deep probe failed") {
		t.Fatalf("unexpected error snapshot:\n%s", got)
	}
}

func TestWrapText(t *testing.T) {
	lines := wrapText("one two three four", 8)
	if len(lines) < 2 {
		t.Fatalf("expected wrapping, got %#v", lines)
	}
}

func TestFinishStageCancelled(t *testing.T) {
	u, _, errOut := testUI(80)
	p := u.BeginProgress("Runtime", []Resource{{ID: "a", Name: "alpha", Operation: "installing", Done: "ready"}}, ProgressOptions{})
	p.Finish("a", "", "amd64", context.Canceled)
	p.Close()
	got := errOut.String()
	if !strings.Contains(got, "cancelled") || strings.Contains(got, "done") {
		t.Fatalf("finish cancelled:\n%s", got)
	}
	if !strings.Contains(got, ".") || !strings.Contains(got, "1 cancelled") || strings.Contains(got, "[1/2]") {
		t.Fatalf("expected pulumi-style cancel line:\n%s", got)
	}
}

func TestFieldClipsMultiline(t *testing.T) {
	u, _, errOut := testUI(80)
	u.Field("Goal", "Make as much money as possible.\nFollow the program policy below in full.")
	got := errOut.String()
	if !strings.Contains(got, "Goal:") || !strings.Contains(got, "Make as much money as possible.") {
		t.Fatalf("missing first line:\n%s", got)
	}
	if strings.Contains(got, "Follow the program") {
		t.Fatalf("dumped rest of goal:\n%s", got)
	}
}

func TestSpinnerOffTerminalPrintsEachMessageOnce(t *testing.T) {
	u, out, errOut := testUI(80)
	s := u.Spin("Creating controller Beam...")
	s.Set("Creating controller Beam...")
	s.Set("Installing Swarm on warm-orbit...")
	s.Stop()
	s.Stop()
	if got := errOut.String(); got != "Creating controller Beam...\nInstalling Swarm on warm-orbit...\n" || out.Len() != 0 {
		t.Fatalf("stderr=%q stdout=%q", got, out.String())
	}
	u.quiet = true
	errOut.Reset()
	u.Spin("hidden").Stop()
	if errOut.Len() != 0 {
		t.Fatalf("quiet leaked: %q", errOut.String())
	}
}

func TestSpinnerRedrawsInPlaceLikeTsh(t *testing.T) {
	u, _, errOut := testUI(80)
	u.interactive = true
	s := u.Spin("Creating controller Beam...")
	u.Info("Logging in to example.beams.run")
	s.Stop()
	u.Info(`Beam "warm-orbit" created in us-east-1.`)
	got := errOut.String()
	if !strings.HasPrefix(got, "\r\x1b[2K⠋ Creating controller Beam...") {
		t.Fatalf("no MiniDot frame redrawn with a carriage return: %q", got)
	}
	if !strings.Contains(got, "\r\x1b[2KLogging in to example.beams.run\n") {
		t.Fatalf("message not printed on a cleared line: %q", got)
	}
	if !strings.HasSuffix(got, "\r\x1b[2K"+`Beam "warm-orbit" created in us-east-1.`+"\n") {
		t.Fatalf("spinner not erased before the result: %q", got)
	}
	if u.status != nil {
		t.Fatal("spinner left attached")
	}
}

func TestCloseLiveStopsSpinner(t *testing.T) {
	u, _, errOut := testUI(80)
	u.interactive = true
	u.Spin("Creating controller Beam...")
	u.CloseLive()
	if u.status != nil {
		t.Fatal("spinner left attached")
	}
	if !strings.HasSuffix(errOut.String(), "\r\x1b[2K") {
		t.Fatalf("spinner not erased: %q", errOut.String())
	}
	u.Welcome("Welcome to your Swarm", []string{"Open the dashboard in your browser."})
	if !strings.Contains(errOut.String(), "Welcome to your Swarm") {
		t.Fatalf("MOTD missing after CloseLive:\n%s", errOut.String())
	}
}

func TestSpinnerPausesForLogin(t *testing.T) {
	u, _, errOut := testUI(80)
	u.interactive = true
	s := u.Spin("Looking for Swarm controllers...")
	defer s.Stop()
	resume := u.PauseProgress()
	start := errOut.Len()
	time.Sleep(3 * spinner.MiniDot.FPS)
	u.Info("Logging in to example.beams.run")
	if paused := errOut.String()[start:]; strings.Contains(paused, "Looking") {
		t.Fatalf("spinner redrew during login: %q", paused)
	}
	resume()
	if !strings.HasSuffix(errOut.String(), "Looking for Swarm controllers...") {
		t.Fatalf("spinner did not resume: %q", errOut.String())
	}
}

func TestWelcomeMOTD(t *testing.T) {
	u, _, errOut := testUI(80)
	u.Welcome("Welcome to your Swarm", []string{
		"Collective research on Teleport Beams.",
		"---",
		"Open the dashboard in your browser.",
	})
	got := errOut.String()
	for _, want := range []string{"╔", "Welcome to your Swarm", "Collective research", "---", "dashboard"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q\n%s", want, got)
		}
	}
	u, _, errOut = testUI(80)
	u.quiet = true
	u.Welcome("Welcome to your Swarm", []string{"hidden"})
	if errOut.Len() != 0 {
		t.Fatalf("quiet leaked: %s", errOut.String())
	}
}

func TestBannerAndSessionOnce(t *testing.T) {
	u, _, errOut := testUI(80)
	u.Banner("Swarm", "")
	u.Banner("Swarm", "")
	u.Session("example.beams.run", "ada@example.com")
	u.Banner("Swarm", "again")
	u.Session("other", "other@example.com")
	got := errOut.String()
	if strings.Count(got, "Swarm") != 2 {
		t.Fatalf("banner repeats or skipped tagline:\n%s", got)
	}
	if !strings.Contains(got, "again") {
		t.Fatalf("distinct banner skipped:\n%s", got)
	}
	if strings.Count(got, "Cluster:") != 1 || strings.Contains(got, "other@example.com") {
		t.Fatalf("session repeats:\n%s", got)
	}
	if !strings.Contains(got, "Logged in as:") || !strings.Contains(got, "ada@example.com") {
		t.Fatalf("missing tsh-style session:\n%s", got)
	}
}

func TestClipOneLine(t *testing.T) {
	got := clipOneLine("first\nsecond", 80)
	if got != "first" {
		t.Fatalf("got %q", got)
	}
	long := strings.Repeat("a", 40)
	got = clipOneLine(long, 10)
	if got != "aaaaaaa..." {
		t.Fatalf("got %q", got)
	}
}
