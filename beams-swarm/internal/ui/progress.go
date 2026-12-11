package ui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
	"unicode"

	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/core"
)

// Resource identifies a row throughout an operation. Name can change once the
// service assigns a Beam alias; ID stays stable even when completions reorder.
type Resource struct {
	ID, Type, Name string
	Operation      string // creating, installing, checking, running
	Done           string // created, ready, done
	Created        time.Time
	Expires        time.Time
	Persona        string // assigned personality, not the Beam alias
	Runner         string
	Posts          int
}

type ProgressOptions struct {
	Started time.Time
	Target  time.Duration
}

type resourceRow struct {
	Resource
	status, detail             string
	started, finished, retryAt time.Time
}

// Progress owns one resource table. All state and stderr writes use UI.mu.
// On a terminal it redraws the table in place below earlier output; off one
// it prints a line per change. Interrupt handling stays with InterruptContext.
type Progress struct {
	u              *UI
	rows           []resourceRow
	byID           map[string]int
	options        ProgressOptions
	spinner        spinner.Model
	frameLines     int
	paused, closed bool
	done           chan struct{}
	stopped        chan struct{}
	lastHeartbeat  time.Time
	targetWarned   bool
}

func (u *UI) BeginProgress(title string, resources []Resource, options ProgressOptions) *Progress {
	u.mu.Lock()
	if u.progress != nil {
		u.mu.Unlock()
		panic("UI progress groups must not overlap")
	}
	if options.Started.IsZero() {
		options.Started = time.Now()
	}
	p := &Progress{u: u, byID: make(map[string]int), options: options,
		spinner: spinner.New(spinner.WithSpinner(spinner.Dot)), done: make(chan struct{}), stopped: make(chan struct{}),
		lastHeartbeat: time.Now()}
	for _, r := range resources {
		if _, exists := p.byID[r.ID]; exists {
			u.mu.Unlock()
			panic("duplicate UI resource ID: " + r.ID)
		}
		p.byID[r.ID] = len(p.rows)
		p.rows = append(p.rows, resourceRow{Resource: r, status: "pending", detail: "waiting for a worker"})
	}
	if !u.quiet {
		fmt.Fprintln(u.errOut, "\n"+u.heading.Render(cleanText(title)))
	}
	u.progress = p
	if p.live() {
		p.renderLocked(time.Now())
	}
	u.mu.Unlock()
	go p.run()
	return p
}

func (p *Progress) live() bool { return p.u.interactive && !p.u.debug && !p.u.quiet && !p.paused }

func (p *Progress) run() {
	defer close(p.stopped)
	ticker := time.NewTicker(spinner.Dot.FPS)
	defer ticker.Stop()
	for {
		select {
		case <-p.done:
			return
		case now := <-ticker.C:
			p.u.mu.Lock()
			if !p.closed && !p.paused && !p.u.quiet {
				if p.live() {
					p.spinner, _ = p.spinner.Update(p.spinner.Tick())
					p.renderLocked(now)
				} else if now.Sub(p.lastHeartbeat) >= 15*time.Second {
					fmt.Fprintln(p.u.errOut, "  "+p.summaryLocked(now))
					for i := range p.rows {
						if p.rows[i].finished.IsZero() && !p.rows[i].started.IsZero() {
							p.printRowLocked(&p.rows[i], now)
						}
					}
					p.lastHeartbeat = now
				}
				if p.options.Target > 0 && now.Sub(p.options.Started) >= p.options.Target && !p.targetWarned {
					p.targetWarned = true
					text := "Provisioning has exceeded the " + clockDuration(p.options.Target) + " target; current waits are shown below."
					p.u.writeLocked(p.u.warning.Render("warning:") + " " + text + "\n")
				}
			}
			p.u.mu.Unlock()
		}
	}
}

func (p *Progress) Start(id, detail string) { p.Update(id, "", detail) }

func (p *Progress) Add(resources []Resource) {
	p.u.mu.Lock()
	if p.closed {
		p.u.mu.Unlock()
		return
	}
	for _, r := range resources {
		if r.ID == "" {
			continue
		}
		if _, exists := p.byID[r.ID]; exists {
			p.u.mu.Unlock()
			panic("duplicate UI resource ID: " + r.ID)
		}
		p.byID[r.ID] = len(p.rows)
		p.rows = append(p.rows, resourceRow{Resource: r, status: "pending", detail: "waiting for a worker"})
	}
	if p.live() {
		p.renderLocked(time.Now())
	}
	p.u.mu.Unlock()
}

func (p *Progress) Has(id string) bool {
	p.u.mu.Lock()
	defer p.u.mu.Unlock()
	_, ok := p.byID[id]
	return ok
}

func (p *Progress) BindID(oldID, newID string) {
	p.u.mu.Lock()
	defer p.u.mu.Unlock()
	if p.closed || newID == "" || newID == oldID {
		return
	}
	i, ok := p.byID[oldID]
	if !ok {
		return
	}
	if _, exists := p.byID[newID]; exists {
		return
	}
	delete(p.byID, oldID)
	p.rows[i].ID = newID
	p.byID[newID] = i
}

func (p *Progress) ArmInstall(id string) {
	p.change(id, func(r *resourceRow) {
		r.Operation = "installing"
		r.Done = "ready"
		r.status = "pending"
		r.detail = "scheduled"
		r.finished = time.Time{}
	})
}

func (p *Progress) SetLife(id string, created, expires time.Time) {
	p.change(id, func(r *resourceRow) {
		if !created.IsZero() {
			r.Created = created
		}
		if !expires.IsZero() {
			r.Expires = expires
		}
	})
}

func (p *Progress) Update(id, status, detail string) {
	p.change(id, func(r *resourceRow) {
		if r.started.IsZero() {
			r.started = time.Now()
		}
		if status == "" {
			status = r.Operation
		}
		r.status, r.detail, r.retryAt = status, cleanText(detail), time.Time{}
	})
}

func (p *Progress) Observe(id, status, runner string, posts int, extra string) {
	p.change(id, func(r *resourceRow) {
		if r.started.IsZero() {
			r.started = time.Now()
		}
		if status == "" {
			status = r.Operation
		}
		if runner != "" {
			r.Runner = cleanText(runner)
		}
		r.status, r.detail, r.retryAt, r.Posts = status, cleanText(extra), time.Time{}, posts
	})
}

func (p *Progress) Wait(id string, retryAt time.Time, detail string) {
	p.change(id, func(r *resourceRow) {
		if r.started.IsZero() {
			r.started = time.Now()
		}
		r.status, r.detail, r.retryAt = "waiting", cleanText(detail), retryAt
	})
}

func (p *Progress) Rename(id, name string) {
	p.change(id, func(r *resourceRow) {
		if name != "" {
			r.Name = cleanText(name)
		}
	})
}

func (p *Progress) Finish(id, name, detail string, err error) {
	p.change(id, func(r *resourceRow) {
		if name != "" {
			r.Name = cleanText(name)
		}
		r.finished, r.retryAt = time.Now(), time.Time{}
		r.status, r.detail = r.Done, cleanText(detail)
		if r.status == "" {
			r.status = "done"
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, ErrUserCancelled) {
			r.status = "cancelled"
		} else if err != nil {
			r.status = "failed"
		}
		if err != nil {
			r.detail = cleanText(err.Error())
		}
	})
}

func (p *Progress) change(id string, fn func(*resourceRow)) {
	p.u.mu.Lock()
	i, ok := p.byID[id]
	if p.closed || !ok || !p.rows[i].finished.IsZero() {
		p.u.mu.Unlock()
		return
	}
	status := p.rows[i].status
	fn(&p.rows[i])
	if !p.u.quiet && !p.paused {
		if p.live() {
			p.renderLocked(time.Now())
		} else if p.rows[i].status != status || !p.rows[i].finished.IsZero() {
			// Plain logs get a line per new status; the heartbeat repeats the rest.
			p.printRowLocked(&p.rows[i], time.Now())
		}
	}
	p.u.mu.Unlock()
}

// Pause leaves a static snapshot for interactive login, then resumes redraws.
func (p *Progress) Pause() {
	p.u.mu.Lock()
	defer p.u.mu.Unlock()
	if p.closed || p.paused {
		return
	}
	if p.live() {
		p.clearLocked()
		fmt.Fprintln(p.u.errOut, p.viewLocked(time.Now(), false))
	}
	p.paused = true
}

func (p *Progress) Resume() {
	p.u.mu.Lock()
	defer p.u.mu.Unlock()
	if p.closed || !p.paused {
		return
	}
	p.paused = false
	if p.live() {
		p.renderLocked(time.Now())
	}
}

// PauseProgress stops redrawing the progress table and spinner so another
// program, such as tsh login, can use the terminal. Call the result to resume.
func (u *UI) PauseProgress() func() {
	u.mu.Lock()
	p, st := u.progress, u.status
	pauseTable := p != nil && !p.paused
	pauseSpinner := st != nil && !st.paused
	if pauseSpinner {
		st.pauseLocked()
	}
	u.mu.Unlock()
	if pauseTable {
		p.Pause()
	}
	return func() {
		if pauseTable {
			p.Resume()
		}
		if pauseSpinner {
			u.mu.Lock()
			st.resumeLocked()
			u.mu.Unlock()
		}
	}
}

func (p *Progress) Close() {
	p.u.mu.Lock()
	if !p.closed {
		for i := range p.rows {
			r := &p.rows[i]
			if r.finished.IsZero() {
				r.status, r.detail, r.finished = "cancelled", "not completed", time.Now()
				if !p.u.quiet && !p.live() {
					p.printRowLocked(r, time.Now())
				}
			}
		}
		if p.live() {
			p.clearLocked()
			fmt.Fprintln(p.u.errOut, p.viewLocked(time.Now(), false))
		} else if !p.u.quiet {
			fmt.Fprintln(p.u.errOut, "  "+p.summaryLocked(time.Now()))
		}
		p.closed = true
		p.u.progress = nil
		close(p.done)
	}
	p.u.mu.Unlock()
	<-p.stopped
}

func (p *Progress) clearLocked() {
	if p.frameLines == 0 {
		return
	}
	_, height := p.size()
	lines := min(p.frameLines, max(1, height-1))
	fmt.Fprintf(p.u.errOut, "\r\x1b[%dA", lines)
	for i := 0; i < lines; i++ {
		fmt.Fprint(p.u.errOut, "\x1b[2K")
		if i+1 < lines {
			fmt.Fprint(p.u.errOut, "\x1b[1B\r")
		}
	}
	if lines > 1 {
		fmt.Fprintf(p.u.errOut, "\x1b[%dA", lines-1)
	}
	fmt.Fprint(p.u.errOut, "\r")
	p.frameLines = 0
}

func (p *Progress) renderLocked(now time.Time) {
	p.clearLocked()
	view := p.viewLocked(now, true)
	fmt.Fprintln(p.u.errOut, view)
	p.frameLines = strings.Count(view, "\n") + 1
}

func (p *Progress) size() (int, int) {
	if f, ok := p.u.errOut.(*os.File); ok {
		if w, h, err := term.GetSize(f.Fd()); err == nil {
			return max(8, w), max(4, h)
		}
	}
	return p.u.width, 24
}

func (p *Progress) viewLocked(now time.Time, animate bool) string {
	width, height := p.size()
	width-- // Avoid automatic wrap at the terminal's final column.
	kind := detectKind(p.rows)
	cols := progressCols(kind, max(20, width-4))
	var lines []string
	heads := make([]string, 0, len(cols))
	for _, c := range cols {
		heads = append(heads, padCells(c.Title, c.Width))
	}
	lines = append(lines, "    "+p.u.heading.Render(strings.Join(heads, "  ")))
	maxRows := len(p.rows)
	if animate {
		maxRows = max(1, height-5)
	}
	visible := make(map[int]bool)
	for i, r := range p.rows {
		if r.finished.IsZero() && r.status != "pending" && len(visible) < maxRows {
			visible[i] = true
		}
	}
	for i := range p.rows {
		if len(visible) < maxRows {
			visible[i] = true
		}
	}
	for i := range p.rows {
		if !visible[i] {
			continue
		}
		r := &p.rows[i]
		sign, style := p.rowStyle(r)
		spin := ""
		if animate && !r.started.IsZero() && r.finished.IsZero() {
			spin = p.spinner.View()
		}
		cells := rowCells(r, cols, now, spin)
		for i, cell := range cells {
			if cols[i].Title == "Status" {
				cells[i] = style.Render(cell)
			} else {
				cells[i] = p.u.muted.Render(cell)
			}
		}
		lines = append(lines, " "+style.Render(sign)+"  "+strings.Join(cells, "  "))
	}
	if hidden := len(p.rows) - len(visible); hidden > 0 {
		lines = append(lines, fmt.Sprintf("    … %d more Beams (included in totals)", hidden))
	}
	lines = append(lines, "", "  "+p.summaryLocked(now))
	for i, line := range lines {
		lines[i] = ansi.Truncate(line, max(1, width), "…")
	}
	return strings.Join(lines, "\n")
}

func (p *Progress) rowStyle(r *resourceRow) (string, lipgloss.Style) {
	if r.status == "failed" {
		return "x", p.u.failure
	}
	if r.status == "ready" || r.status == "created" || r.status == "done" {
		return "+", p.u.success
	}
	if r.status == "pending" || r.status == "queued" || r.status == "cancelled" {
		return ".", p.u.muted
	}
	if r.status == "waiting" || r.Operation == "installing" {
		return "~", p.u.warning
	}
	if r.status == "running" || r.Operation == "creating" || r.Operation == "running" {
		return "+", p.u.success
	}
	if r.Operation == "checking" {
		return " ", p.u.value
	}
	return "+", p.u.success
}

type progressKind string

const (
	kindCreate  progressKind = "creating"
	kindInstall progressKind = "installing"
	kindCheck   progressKind = "checking"
	kindRun     progressKind = "running"
	kindWork    progressKind = "work"
)

type progressCol struct {
	Title string
	Width int
	Value func(*resourceRow, time.Time, string) string
}

func detectKind(rows []resourceRow) progressKind {
	for _, r := range rows {
		if r.Type != "" && !strings.EqualFold(r.Type, "Beam") {
			return kindWork
		}
	}
	for _, r := range rows {
		switch r.Operation {
		case "creating":
			return kindCreate
		case "installing":
			return kindInstall
		case "checking":
			return kindCheck
		case "running":
			return kindRun
		}
	}
	return kindWork
}

func progressCols(kind progressKind, width int) []progressCol {
	width = max(40, width)
	narrow := width < 70
	beamW := min(18, max(10, width/5))
	statusW := 11
	switch kind {
	case kindRun:
		if narrow {
			rest := max(8, width-beamW-statusW-12)
			personaW := max(8, rest/2)
			return fitCols(width, []progressCol{
				{Title: "Beam", Width: beamW, Value: func(r *resourceRow, _ time.Time, _ string) string { return cleanText(r.Name) }},
				{Title: "Persona", Width: personaW, Value: func(r *resourceRow, _ time.Time, _ string) string { return dash(r.Persona) }},
				{Title: "Status", Width: statusW, Value: rowStatus},
			})
		}
		personaW, runnerW, postsW, timeW := 12, 10, 5, 6
		return fitCols(width, []progressCol{
			{Title: "Beam", Width: beamW, Value: func(r *resourceRow, _ time.Time, _ string) string { return cleanText(r.Name) }},
			{Title: "Persona", Width: personaW, Value: func(r *resourceRow, _ time.Time, _ string) string { return dash(r.Persona) }},
			{Title: "Runner", Width: runnerW, Value: func(r *resourceRow, _ time.Time, _ string) string { return dash(r.Runner) }},
			{Title: "Posts", Width: postsW, Value: func(r *resourceRow, _ time.Time, _ string) string {
				if r.Posts <= 0 {
					return "0"
				}
				return fmt.Sprintf("%d", r.Posts)
			}},
			{Title: "Status", Width: statusW, Value: rowStatus},
			{Title: "Time", Width: timeW, Value: func(r *resourceRow, now time.Time, _ string) string { return rowTime(r, now) }},
		})
	case kindCreate:
		waitW := 12
		if narrow {
			return fitCols(width, []progressCol{
				{Title: "Beam", Width: beamW, Value: func(r *resourceRow, _ time.Time, _ string) string { return cleanText(r.Name) }},
				{Title: "Status", Width: statusW, Value: rowStatus},
				{Title: "Wait", Width: waitW, Value: rowWait},
			})
		}
		return fitCols(width, []progressCol{
			{Title: "Beam", Width: beamW, Value: func(r *resourceRow, _ time.Time, _ string) string { return cleanText(r.Name) }},
			{Title: "Status", Width: statusW, Value: rowStatus},
			{Title: "Wait", Width: waitW, Value: rowWait},
			{Title: "Detail", Width: 16, Value: func(r *resourceRow, _ time.Time, _ string) string { return dash(r.detail) }},
		})
	case kindInstall, kindCheck:
		stepTitle := "Step"
		if kind == kindCheck {
			stepTitle = "Check"
		}
		if narrow {
			return fitCols(width, []progressCol{
				{Title: "Beam", Width: beamW, Value: func(r *resourceRow, _ time.Time, _ string) string { return cleanText(r.Name) }},
				{Title: "Status", Width: statusW, Value: rowStatus},
				{Title: stepTitle, Width: 16, Value: func(r *resourceRow, _ time.Time, _ string) string { return dash(r.detail) }},
			})
		}
		return fitCols(width, []progressCol{
			{Title: "Beam", Width: beamW, Value: func(r *resourceRow, _ time.Time, _ string) string { return cleanText(r.Name) }},
			{Title: "Status", Width: statusW, Value: rowStatus},
			{Title: stepTitle, Width: 18, Value: func(r *resourceRow, _ time.Time, _ string) string { return dash(r.detail) }},
			{Title: "Life", Width: 18, Value: rowLife},
		})
	default:
		return fitCols(width, []progressCol{
			{Title: "Name", Width: beamW, Value: func(r *resourceRow, _ time.Time, _ string) string { return cleanText(r.Name) }},
			{Title: "Status", Width: statusW, Value: rowStatus},
			{Title: "Detail", Width: 16, Value: func(r *resourceRow, _ time.Time, _ string) string { return dash(r.detail) }},
		})
	}
}

func fitCols(width int, cols []progressCol) []progressCol {
	if len(cols) == 0 {
		return cols
	}
	used := (len(cols) - 1) * 2
	for _, c := range cols {
		used += c.Width
	}
	if extra := width - used; extra > 0 {
		cols[len(cols)-1].Width += extra
	}
	return cols
}

func rowCells(r *resourceRow, cols []progressCol, now time.Time, spin string) []string {
	out := make([]string, len(cols))
	for i, c := range cols {
		val := c.Value(r, now, spin)
		if c.Title == "Status" && spin != "" && r.finished.IsZero() && !r.started.IsZero() {
			val = strings.TrimSpace(val + " " + spin)
		}
		out[i] = padCells(val, c.Width)
	}
	return out
}

func plainCells(r *resourceRow, cols []progressCol, now time.Time, spin string) []string {
	out := make([]string, len(cols))
	for i, c := range cols {
		out[i] = strings.TrimSpace(c.Value(r, now, spin))
	}
	return out
}

func rowStatus(r *resourceRow, _ time.Time, _ string) string {
	switch r.detail {
	case "hold", "retry", "stopping":
		return r.detail
	}
	return r.status
}

func rowWait(r *resourceRow, now time.Time, _ string) string {
	if r.retryAt.IsZero() {
		return "—"
	}
	return clockDuration(max(time.Duration(0), r.retryAt.Sub(now)))
}

func rowTime(r *resourceRow, now time.Time) string {
	if r.started.IsZero() {
		return "—"
	}
	end := now
	if !r.finished.IsZero() {
		end = r.finished
	}
	return clockDuration(end.Sub(r.started))
}

func rowLife(r *resourceRow, now time.Time, _ string) string {
	var parts []string
	if !r.Created.IsZero() {
		parts = append(parts, "up "+clockDuration(now.Sub(r.Created)))
	}
	expires := r.Expires
	if expires.IsZero() && !r.Created.IsZero() {
		expires = r.Created.Add(core.BeamTTL)
	}
	if !expires.IsZero() {
		if left := expires.Sub(now); left > 0 {
			parts = append(parts, "expires in "+clockDuration(left))
		} else {
			parts = append(parts, "expired")
		}
	}
	if len(parts) == 0 {
		return "—"
	}
	return strings.Join(parts, " · ")
}

func dash(s string) string {
	s = cleanText(s)
	if s == "" {
		return "—"
	}
	return s
}

func (p *Progress) printRowLocked(r *resourceRow, now time.Time) {
	sign, style := p.rowStyle(r)
	cols := progressCols(detectKind(p.rows), 72)
	fmt.Fprintf(p.u.errOut, " %s %s\n", style.Render(sign), strings.Join(plainCells(r, cols, now, ""), "  "))
}

func (p *Progress) summaryLocked(now time.Time) string {
	counts := map[string]int{}
	for _, r := range p.rows {
		counts[r.status]++
	}
	var parts []string
	for _, s := range []string{"created", "ready", "done", "creating", "installing", "checking", "running", "waiting", "pending", "queued", "failed", "cancelled"} {
		if n := counts[s]; n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, s))
		}
	}
	parts = append(parts, clockDuration(now.Sub(p.options.Started))+" elapsed")
	if p.options.Target > 0 {
		parts = append(parts, clockDuration(p.options.Target)+" target")
	}
	return p.u.muted.Render(strings.Join(parts, " · "))
}

func clockDuration(d time.Duration) string {
	seconds := max(0, int(d.Seconds()))
	if seconds < 60 {
		return fmt.Sprintf("%ds", seconds)
	}
	if seconds < 3600 {
		return fmt.Sprintf("%dm%02ds", seconds/60, seconds%60)
	}
	return fmt.Sprintf("%dh%02dm", seconds/3600, (seconds%3600)/60)
}

func padCells(s string, width int) string {
	s = ansi.Truncate(s, width, "…")
	return s + strings.Repeat(" ", max(0, width-lipgloss.Width(s)))
}

func cleanText(s string) string {
	s = ansi.Strip(s)
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }), " ")
}
