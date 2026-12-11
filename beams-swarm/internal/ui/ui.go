package ui

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/term"
	"github.com/muesli/termenv"
)

type ColorMode string

const (
	ColorAuto   ColorMode = "auto"
	ColorAlways ColorMode = "always"
	ColorNever  ColorMode = "never"
)

var ErrUserCancelled = errors.New("cancelled")

type Options struct {
	Color ColorMode
	Quiet bool
	Debug bool
}

const fieldLabelWidth = 18

type UI struct {
	out          io.Writer
	errOut       io.Writer
	interactive  bool
	quiet        bool
	debug        bool
	width        int
	primary      lipgloss.Style
	heading      lipgloss.Style
	label        lipgloss.Style
	value        lipgloss.Style
	muted        lipgloss.Style
	success      lipgloss.Style
	warning      lipgloss.Style
	failure      lipgloss.Style
	spin         lipgloss.Style
	lastBanner   string
	sessionShown bool
	progress     *Progress
	status       *Spinner
	mu           sync.Mutex
}

var Active = New(os.Stdout, os.Stderr, Options{Color: ColorAuto})

func New(out, errOut io.Writer, opts Options) *UI {
	interactive := writerIsTerminal(errOut) && os.Getenv("TERM") != "dumb"
	useColor := opts.Color == ColorAlways ||
		(opts.Color == ColorAuto && interactive && colorsAllowed())

	renderer := lipgloss.NewRenderer(errOut)
	if useColor {
		renderer.SetColorProfile(termenv.TrueColor)
	} else {
		renderer.SetColorProfile(termenv.Ascii)
	}

	u := &UI{
		out:         out,
		errOut:      errOut,
		interactive: interactive,
		quiet:       opts.Quiet,
		debug:       opts.Debug,
		width:       terminalWidth(errOut),
	}
	// Use the terminal's ANSI palette, as Pulumi does: green creates,
	// yellow updates/waits, red failures, and bright magenta headlines.
	// This also respects the user's light/dark terminal theme.
	u.primary = renderer.NewStyle().Foreground(lipgloss.Color("13")).Bold(true)
	u.heading = renderer.NewStyle().Bold(true)
	u.label = renderer.NewStyle().Foreground(lipgloss.Color("6"))
	u.value = renderer.NewStyle()
	u.muted = renderer.NewStyle().Foreground(lipgloss.Color("8"))
	u.success = renderer.NewStyle().Foreground(lipgloss.Color("2"))
	u.warning = renderer.NewStyle().Foreground(lipgloss.Color("3"))
	u.failure = renderer.NewStyle().Foreground(lipgloss.Color("1"))
	u.spin = renderer.NewStyle().Foreground(lipgloss.Color("6")).Bold(true)
	return u
}

func Configure(opts Options) {
	Active = New(os.Stdout, os.Stderr, opts)
}

func writerIsTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	return ok && term.IsTerminal(f.Fd())
}

func StdinIsTerminal() bool {
	info, err := os.Stdin.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func terminalWidth(w io.Writer) int {
	f, ok := w.(*os.File)
	if !ok {
		return 80
	}
	width, _, err := term.GetSize(f.Fd())
	if err != nil || width < 8 {
		return 80
	}
	return width
}

func colorsAllowed() bool {
	if os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		return false
	}
	return os.Getenv("CLICOLOR") != "0"
}

func (u *UI) Banner(name, tagline string) {
	if u.quiet {
		return
	}
	key := name + "\x00" + tagline
	u.mu.Lock()
	if u.lastBanner == key {
		u.mu.Unlock()
		return
	}
	u.lastBanner = key
	defer u.mu.Unlock()
	if strings.TrimSpace(tagline) == "" {
		u.writeLocked("\n" + u.primary.Render(name) + "\n")
		return
	}
	u.writeLocked(fmt.Sprintf("\n%s  %s\n", u.primary.Render(name), u.muted.Render(tagline)))
}

// Welcome prints a Beams-style MOTD box. Call it after the spinner stops so it
// lands on a normal terminal, the same way a new Beam shows its greeting.
func (u *UI) Welcome(title string, body []string) {
	if u.quiet {
		return
	}
	inner := 62
	if u.width > 0 && u.width < inner+4 {
		inner = max(40, u.width-4)
	}
	var lines []string
	lines = append(lines, "", u.heading.Render("# "+strings.TrimSpace(title)+" #"), "")
	for _, part := range body {
		switch strings.TrimSpace(part) {
		case "":
			lines = append(lines, "")
		case "---":
			lines = append(lines, "", u.muted.Render("---"), "")
		default:
			lines = append(lines, u.value.Render(part))
		}
	}
	lines = append(lines, "")
	box := lipgloss.NewStyle().
		Border(lipgloss.DoubleBorder()).
		Padding(0, 2).
		Width(inner).
		Align(lipgloss.Center)
	if u.interactive {
		box = box.BorderForeground(lipgloss.Color("13"))
	}
	u.write("\n" + box.Render(strings.Join(lines, "\n")) + "\n")
}

func (u *UI) Section(title string) {
	if u.quiet {
		return
	}
	u.write("\n" + u.heading.Render(title) + "\n")
}

func (u *UI) Table(headers []string, rows [][]string) {
	if u.quiet {
		return
	}
	var buf strings.Builder
	writer := tabwriter.NewWriter(&buf, 0, 0, 2, ' ', 0)
	fmt.Fprintln(writer, strings.Join(headers, "\t"))
	for _, row := range rows {
		fmt.Fprintln(writer, strings.Join(row, "\t"))
	}
	if err := writer.Flush(); err != nil {
		return
	}
	lines := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
	if len(lines) == 0 {
		return
	}
	var rendered strings.Builder
	fmt.Fprintln(&rendered, u.heading.Render(lines[0]))
	for _, line := range lines[1:] {
		fmt.Fprintln(&rendered, u.value.Render(line))
	}
	u.write(rendered.String())
}

func (u *UI) Session(cluster, user string) {
	if u.quiet {
		return
	}
	u.mu.Lock()
	if u.sessionShown {
		u.mu.Unlock()
		return
	}
	u.sessionShown = true
	u.mu.Unlock()
	u.Field("Cluster", cluster)
	u.Field("Logged in as", user)
}

func (u *UI) Field(name, value string) {
	if u.quiet {
		return
	}
	text := clipOneLine(value, max(8, u.width-fieldLabelWidth-4))
	label := padRight(name+":", fieldLabelWidth)
	u.write(fmt.Sprintf("  %s %s\n", u.muted.Render(label), u.value.Render(text)))
}

func (u *UI) Info(format string, args ...any) {
	if u.quiet {
		return
	}
	msg := fmt.Sprintf(format, args...)
	u.write(u.value.Render(strings.Join(wrapText(msg, max(20, u.width)), "\n")) + "\n")
}

func (u *UI) Warn(format string, args ...any) {
	if u.quiet {
		return
	}
	u.prefixed(u.warning.Render("warning:"), fmt.Sprintf(format, args...))
}

func (u *UI) Error(format string, args ...any) {
	u.prefixed(u.failure.Render("error:"), fmt.Sprintf(format, args...))
}

func (u *UI) prefixed(prefix, message string) {
	prefixWidth := lipgloss.Width(prefix)
	lines := wrapText(message, max(20, u.width-prefixWidth-1))
	var rendered strings.Builder
	for index, line := range lines {
		if index == 0 {
			fmt.Fprintf(&rendered, "%s %s\n", prefix, line)
		} else {
			fmt.Fprintf(&rendered, "%s%s\n", strings.Repeat(" ", prefixWidth+1), line)
		}
	}
	u.write(rendered.String())
}

func (u *UI) OutputPath(path string) {
	fmt.Fprintln(u.out, path)
}

// CloseLive stops any spinner or progress table so a MOTD or prompt can
// occupy the terminal. Safe if nothing is live.
func (u *UI) CloseLive() {
	if u == nil {
		return
	}
	u.mu.Lock()
	st, p := u.status, u.progress
	u.mu.Unlock()
	if st != nil {
		st.Stop()
	}
	if p != nil {
		p.Close()
	}
}

func (u *UI) write(s string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.writeLocked(s)
}

// writeLocked prints above the live progress table or spinner line, then
// redraws it.
func (u *UI) writeLocked(s string) {
	p, st := u.progress, u.status
	if p != nil && p.live() {
		p.clearLocked()
	}
	if st != nil {
		st.clearLocked()
	}
	fmt.Fprint(u.errOut, s)
	if st != nil && !st.paused && !st.done {
		st.drawLocked()
	}
	if p != nil && p.live() {
		p.renderLocked(time.Now())
	}
}

func (u *UI) RunStage(index, total int, name string, action func() (string, error)) error {
	p := u.BeginProgress(name, []Resource{{ID: "stage", Type: "Task", Name: name, Operation: "running", Done: "done"}}, ProgressOptions{})
	defer p.Close()
	p.Start("stage", "")
	detail, err := action()
	if progress := stageProgress(index, total); progress != "" {
		if detail != "" {
			detail += " · "
		}
		detail += progress
	}
	p.Finish("stage", "", detail, err)
	return err
}

func stageProgress(index, total int) string {
	if total <= 0 || index <= 0 {
		return ""
	}
	return fmt.Sprintf("%d/%d", index, total)
}

func clipOneLine(value string, width int) string {
	value = strings.TrimSpace(value)
	if i := strings.IndexAny(value, "\n\r"); i >= 0 {
		value = strings.TrimSpace(value[:i])
	}
	if width < 8 {
		width = 8
	}
	runes := []rune(value)
	if len(runes) <= width {
		return value
	}
	return string(runes[:width-3]) + "..."
}

func wrapText(value string, width int) []string {
	if width <= 0 || len([]rune(value)) <= width {
		return []string{value}
	}
	words := strings.Fields(value)
	if len(words) == 0 {
		return []string{""}
	}
	var lines []string
	line := ""
	for _, word := range words {
		wordRunes := []rune(word)
		if line == "" {
			for len(wordRunes) > width {
				lines = append(lines, string(wordRunes[:width]))
				wordRunes = wordRunes[width:]
			}
			line = string(wordRunes)
			continue
		}
		if len([]rune(line))+1+len(wordRunes) <= width {
			line += " " + word
			continue
		}
		lines = append(lines, line)
		for len(wordRunes) > width {
			lines = append(lines, string(wordRunes[:width]))
			wordRunes = wordRunes[width:]
		}
		line = string(wordRunes)
	}
	if line != "" {
		lines = append(lines, line)
	}
	return lines
}

func padRight(value string, width int) string {
	runes := []rune(value)
	if len(runes) >= width {
		return value
	}
	return value + strings.Repeat(" ", width-len(runes))
}

func Info(format string, args ...any)  { Active.Info(format, args...) }
func Warn(format string, args ...any)  { Active.Warn(format, args...) }
func Error(format string, args ...any) { Active.Error(format, args...) }
