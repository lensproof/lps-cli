package cli

import (
	"fmt"
	"io"
	"regexp"
	"strings"
	"sync"
	"time"
)

// What a person at a terminal sees: color, and one status line with a spinner and progress
// while a request runs. setupUI turns each part on only for a terminal: --json, a pipe,
// NO_COLOR, TERM=dumb, and CI turn color, motion, or both off, so agents and logs get plain text.

const (
	clearLine  = "\r\x1b[2K"
	frameEvery = 80 * time.Millisecond
)

// showAfter keeps a fast request from flashing a spinner. A variable so a test can raise it.
var showAfter = 250 * time.Millisecond

var sgr = regexp.MustCompile(`\x1b\[[0-9;]*m`)

var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// paint colors text with ANSI codes when on, and returns it unchanged when off.
type paint struct{ on bool }

func (p paint) wrap(code, s string) string {
	if !p.on || s == "" {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}

func (p paint) ok(s string) string     { return p.wrap("32", s) }
func (p paint) warn(s string) string   { return p.wrap("33", s) }
func (p paint) bad(s string) string    { return p.wrap("31", s) }
func (p paint) dim(s string) string    { return p.wrap("2", s) }
func (p paint) bold(s string) string   { return p.wrap("1", s) }
func (p paint) accent(s string) string { return p.wrap("38;5;216", s) }

// mark is a leading glyph for a person at a terminal, and nothing for a pipe.
func (p paint) mark(glyph string, color func(string) string) string {
	if !p.on {
		return ""
	}
	return color(glyph) + " "
}

func (c *cmd) setupUI() {
	plain := c.asJSON || c.env.Getenv("TERM") == "dumb"
	color := !plain && c.env.Getenv("NO_COLOR") == ""
	c.out = paint{on: color && c.env.StdoutTTY}
	c.errp = paint{on: color && c.env.StderrTTY}
	c.status = &statusLine{w: c.stderr, p: c.errp, on: !plain && c.env.StderrTTY && c.env.Getenv("CI") == "", width: c.env.Width}
}

// statusLine is the one live line on stderr. Notices print above it; finish clears it.
type statusLine struct {
	mu          sync.Mutex
	w           io.Writer
	p           paint
	on          bool
	label       string
	done, total int64
	since       time.Time
	shown       bool
	frame       int
	stop        chan struct{}
	wg          sync.WaitGroup
	width       func() int
	ended       bool // finish ran; later progress reports are dropped
}

// set changes what the line says, and starts the spinner the first time.
func (s *statusLine) set(label string, done, total int64) {
	if s == nil || !s.on {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// net/http can still read the request body after Do returns on a cancel; that late
	// report must not start a second spinner under the final summary.
	if s.ended {
		return
	}
	s.label, s.done, s.total = label, done, total
	if s.stop == nil {
		s.stop, s.since = make(chan struct{}), time.Now()
		s.wg.Add(1)
		go s.loop(s.stop)
	}
}

func (s *statusLine) loop(stop <-chan struct{}) {
	defer s.wg.Done()
	tick := time.NewTicker(frameEvery)
	defer tick.Stop()
	for {
		select {
		case <-stop:
			return
		case <-tick.C:
			s.mu.Lock()
			if time.Since(s.since) >= showAfter {
				s.frame++
				s.draw()
			}
			s.mu.Unlock()
		}
	}
}

// draw writes the line, dropping the sizes, then the bar, then the end of the label until it
// fits the terminal. A line that wraps cannot be redrawn in place.
func (s *statusLine) draw() {
	cols := 80
	if s.width != nil {
		if w := s.width(); w > 0 {
			cols = w
		}
	}
	fit := cols - 1 // the cursor needs a column, or some terminals wrap
	frame := s.p.accent(spinnerFrames[s.frame%len(spinnerFrames)]) + " "
	label := []rune(s.label)
	parts := []string{}
	if s.total > 0 {
		parts = []string{"  " + s.bar(), "  " + s.p.dim(size(s.done)+" / "+size(s.total))}
	}
	visible := func(ps []string) int {
		n := 2 + len(label)
		for _, p := range ps {
			n += len([]rune(sgr.ReplaceAllString(p, "")))
		}
		return n
	}
	for len(parts) > 0 && visible(parts) > fit {
		parts = parts[:len(parts)-1]
	}
	if over := visible(parts) - fit; over > 0 {
		label = append(label[:max(len(label)-over-1, 0)], '…')
	}
	fmt.Fprint(s.w, clearLine+frame+string(label)+strings.Join(parts, ""))
	s.shown = true
}

func (s *statusLine) bar() string {
	const cells = 16
	filled := min(int(s.done*cells/s.total), cells)
	return s.p.accent(strings.Repeat("━", filled)) + s.p.dim(strings.Repeat("━", cells-filled))
}

// println prints msg on its own line, above the status line.
func (s *statusLine) println(msg string) {
	if s == nil || !s.on {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.shown {
		fmt.Fprint(s.w, clearLine)
	}
	fmt.Fprintln(s.w, msg)
	if s.shown {
		s.draw()
	}
}

// finish stops the spinner and leaves the line empty for the result.
func (s *statusLine) finish() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.ended = true
	stop := s.stop
	s.stop = nil
	s.mu.Unlock()
	if stop == nil {
		return
	}
	close(stop)
	s.wg.Wait()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.shown {
		fmt.Fprint(s.w, clearLine)
		s.shown = false
	}
}

// shorten keeps a file name short enough that the status line fits 80 columns.
func shorten(name string) string {
	const most = 24
	r := []rune(name)
	if len(r) <= most {
		return name
	}
	return string(r[:most/2-1]) + "…" + string(r[len(r)-most/2:])
}

func size(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}
