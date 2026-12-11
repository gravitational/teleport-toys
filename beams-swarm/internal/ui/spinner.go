package ui

import (
	"fmt"
	"sync"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/x/ansi"
)

// Spinner is the status line tsh beams add shows while it works: a bold
// cyan MiniDot frame and a message, redrawn in place and erased by Stop.
// Off a terminal each message is printed once instead.
type Spinner struct {
	u             *UI
	msg           string
	frame         int
	live, drawn   bool
	paused, done  bool
	stop, stopped chan struct{}
	stopOnce      sync.Once
}

func (u *UI) Spin(msg string) *Spinner {
	s := &Spinner{u: u, msg: cleanText(msg), stop: make(chan struct{}), stopped: make(chan struct{})}
	u.mu.Lock()
	if u.status != nil {
		u.mu.Unlock()
		panic("UI spinners must not overlap")
	}
	s.live = u.interactive && !u.quiet && !u.debug
	if s.live {
		u.status = s
		s.drawLocked()
	} else if !u.quiet {
		fmt.Fprintln(u.errOut, s.msg)
	}
	u.mu.Unlock()
	if s.live {
		go s.run()
	} else {
		close(s.stopped)
	}
	return s
}

func (s *Spinner) run() {
	defer close(s.stopped)
	ticker := time.NewTicker(spinner.MiniDot.FPS)
	defer ticker.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-ticker.C:
			s.u.mu.Lock()
			s.frame++
			if !s.paused && !s.done {
				s.drawLocked()
			}
			s.u.mu.Unlock()
		}
	}
}

// Set replaces the message without moving to a new line.
func (s *Spinner) Set(msg string) {
	msg = cleanText(msg)
	s.u.mu.Lock()
	defer s.u.mu.Unlock()
	if s.done || msg == s.msg {
		return
	}
	s.msg = msg
	if !s.live {
		if !s.u.quiet {
			fmt.Fprintln(s.u.errOut, msg)
		}
		return
	}
	if !s.paused {
		s.drawLocked()
	}
}

// Stop erases the spinner line. Safe to call more than once.
func (s *Spinner) Stop() {
	s.stopOnce.Do(func() {
		s.u.mu.Lock()
		s.done = true
		s.clearLocked()
		if s.u.status == s {
			s.u.status = nil
		}
		s.u.mu.Unlock()
		if s.live {
			close(s.stop)
		}
		<-s.stopped
	})
}

func (s *Spinner) drawLocked() {
	frames := spinner.MiniDot.Frames
	line := s.u.spin.Render(frames[s.frame%len(frames)]) + " " + s.msg
	// A wrapped line cannot be redrawn with a carriage return.
	width := max(8, terminalWidth(s.u.errOut)-1)
	fmt.Fprint(s.u.errOut, "\r\x1b[2K"+ansi.Truncate(line, width, "…"))
	s.drawn = true
}

func (s *Spinner) clearLocked() {
	if !s.drawn {
		return
	}
	fmt.Fprint(s.u.errOut, "\r\x1b[2K")
	s.drawn = false
}

func (s *Spinner) pauseLocked() {
	s.clearLocked()
	s.paused = true
}

func (s *Spinner) resumeLocked() {
	s.paused = false
	if !s.done {
		s.drawLocked()
	}
}
