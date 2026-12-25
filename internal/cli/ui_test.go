package cli

// What a person at a terminal sees. The ways this can go wrong:
//   - Color or a spinner reaches a pipe, a log, or --json, where it is noise an agent pays for.
//   - NO_COLOR is ignored.
//   - A fast command flickers a spinner for a few milliseconds.
//   - The status line is left on screen, or a notice prints into the middle of it.

import (
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTerminalGetsColorAndAPipeDoesNot(t *testing.T) {
	for _, tty := range []bool{true, false} {
		api := newAPI(t, reply{body: signedJPEG})
		h := newHarness(t, api)
		h.tty = tty
		if code := h.run("sign", h.file("a.jpg", jpeg)); code != 0 {
			t.Fatalf("tty=%v exit %d %s", tty, code, h.stderr.String())
		}
		colored := sgr.MatchString(h.stderr.String())
		if colored != tty {
			t.Fatalf("tty=%v: colored=%v in %q", tty, colored, h.stderr.String())
		}
		if !strings.Contains(h.stderr.String(), "Signed") {
			t.Fatalf("tty=%v: no summary in %q", tty, h.stderr.String())
		}
	}
}

func TestNoColorAndDumbTerminalTurnColorOff(t *testing.T) {
	for _, env := range [][2]string{{"NO_COLOR", "1"}, {"TERM", "dumb"}} {
		api := newAPI(t, reply{body: signedJPEG})
		h := newHarness(t, api)
		h.tty = true
		h.vars[env[0]] = env[1]
		h.run("sign", h.file("a.jpg", jpeg))
		if sgr.MatchString(h.stderr.String()) {
			t.Fatalf("%s=%s still colored: %q", env[0], env[1], h.stderr.String())
		}
	}
}

func TestJSONNeverDrawsEvenAtATerminal(t *testing.T) {
	api := newAPI(t, reply{body: signedJPEG, delay: 400 * time.Millisecond})
	h := newHarness(t, api)
	h.tty = true
	if code := h.run("sign", h.file("a.jpg", jpeg), "--json"); code != 0 {
		t.Fatalf("exit %d", code)
	}
	h.json()
	if h.stderr.Len() != 0 || strings.Contains(h.stdout.String(), "\x1b") {
		t.Fatalf("drew under --json: stderr %q", h.stderr.String())
	}
}

func TestSlowRequestShowsAStatusLineThenClearsIt(t *testing.T) {
	api := newAPI(t, reply{body: signedJPEG, delay: 500 * time.Millisecond})
	h := newHarness(t, api)
	h.tty = true
	h.run("sign", h.file("a.jpg", jpeg))
	out := h.stderr.String()
	if !strings.Contains(out, "Signing a.jpg") || !strings.ContainsAny(out, strings.Join(spinnerFrames, "")) {
		t.Fatalf("no status line in %q", out)
	}
	tail := out[strings.LastIndex(out, clearLine)+len(clearLine):]
	if !strings.Contains(tail, "Signed") || strings.ContainsAny(tail, strings.Join(spinnerFrames, "")) {
		t.Fatalf("status line not cleared before the result: %q", tail)
	}
}

func TestFastRequestDoesNotFlicker(t *testing.T) {
	// The request outlasts a frame but not showAfter. showAfter is raised far past it, because a
	// slow runner can stretch a short request beyond the real 250ms.
	defer func(d time.Duration) { showAfter = d }(showAfter)
	showAfter = time.Hour
	api := newAPI(t, reply{body: signedJPEG, delay: 150 * time.Millisecond})
	h := newHarness(t, api)
	h.tty = true
	h.run("sign", h.file("a.jpg", jpeg))
	if strings.ContainsAny(h.stderr.String(), strings.Join(spinnerFrames, "")) {
		t.Fatalf("spinner drawn for a fast request: %q", h.stderr.String())
	}
}

func TestNoticeDuringTheStatusLineStartsOnACleanLine(t *testing.T) {
	api := newAPI(t, reply{status: 503, code: "server_busy", delay: 400 * time.Millisecond}, reply{body: signedJPEG})
	h := newHarness(t, api)
	h.tty = true
	h.run("sign", h.file("a.jpg", jpeg))
	out := h.stderr.String()
	i := strings.Index(out, "retrying")
	if i < 0 {
		t.Fatalf("no retry notice: %q", out)
	}
	// What the terminal shows on that line is what follows the last clear before the notice.
	before := out[:i]
	if j := strings.LastIndex(before, "\n"); j >= 0 {
		before = before[j+1:]
	}
	if k := strings.LastIndex(before, clearLine); k >= 0 {
		before = before[k+len(clearLine):]
	}
	if strings.ContainsAny(before, strings.Join(spinnerFrames, "")) || !strings.Contains(out[:i], clearLine) {
		t.Fatalf("notice printed into the status line: %q", before)
	}
}

func TestValidateColorsCodesByKindAtATerminal(t *testing.T) {
	report := `{"manifests":[{"label":"urn:c2pa:1","validationResults":{"success":[{"code":"claimSignature.validated"}],"informational":[],"failure":[{"code":"signingCredential.untrusted"}]}}]}`
	api := newAPI(t, reply{body: []byte(report)})
	h := newHarness(t, api)
	h.tty = true
	h.run("validate", h.file("a.jpg", signedJPEG))
	out := h.stdout.String()
	if !strings.Contains(out, "\x1b[31m") || !strings.Contains(out, "\x1b[32m") {
		t.Fatalf("failure and success codes not colored: %q", out)
	}
}

func TestTerminalStdoutDoesNotRepeatThePath(t *testing.T) {
	// A script captures the bare output path from a pipe; a person already sees it in the summary.
	for _, tc := range []struct{ out, err, bare bool }{
		{false, false, true}, {true, true, false},
		{true, false, true}, // 2>/dev/null: the summary is gone, so stdout must still name the file
	} {
		api := newAPI(t, reply{body: signedJPEG})
		h := newHarness(t, api)
		h.stdoutTTY, h.stderrTTY = tc.out, tc.err
		h.run("sign", h.file("a.jpg", jpeg))
		bare := strings.HasSuffix(strings.TrimSpace(h.stdout.String()), "_a-signed.jpg")
		if bare != tc.bare {
			t.Fatalf("%+v: stdout %q", tc, h.stdout.String())
		}
	}
}

func TestTerminalStdoutPathIsCleaned(t *testing.T) {
	// Found by re-review: with stderr redirected, the path line on a terminal could carry an
	// escape sequence from a hostile file name (OSC 52 writes the clipboard). A pipe keeps it raw.
	name := "x\x1b]52;c;QQ==\x07y.jpg"
	for _, tty := range []bool{true, false} {
		api := newAPI(t, reply{body: signedJPEG})
		h := newHarness(t, api)
		h.stdoutTTY = tty
		h.run("sign", h.file(name, jpeg))
		if got := strings.Contains(h.stdout.String(), "\x1b"); got == tty {
			t.Fatalf("stdout terminal %v: %q", tty, h.stdout.String())
		}
	}
}

func TestStatusLineFitsEightyColumns(t *testing.T) {
	// A status line that wraps cannot be redrawn in place and leaves garbage behind.
	c := &cmd{name: "sign", subject: shorten(strings.Repeat("very-long-file-name-", 6) + ".jpg")}
	s := &statusLine{p: paint{on: true}, label: c.phaseLabel("upload"), done: 512 << 20, total: 1 << 30}
	var b strings.Builder
	s.w = &b
	s.draw()
	visible := []rune(sgr.ReplaceAllString(strings.TrimPrefix(b.String(), clearLine), ""))
	if len(visible) > 79 {
		t.Fatalf("status line is %d columns: %q", len(visible), string(visible))
	}
}

func TestStatusLineFitsANarrowTerminal(t *testing.T) {
	for _, cols := range []int{60, 40, 24} {
		s := &statusLine{p: paint{on: true}, label: "Receiving the signed copy", done: 300 << 10, total: 600 << 10, width: func() int { return cols }}
		var b strings.Builder
		s.w = &b
		s.draw()
		visible := []rune(sgr.ReplaceAllString(strings.TrimPrefix(b.String(), clearLine), ""))
		if len(visible) > cols-1 {
			t.Fatalf("%d columns: line is %d: %q", cols, len(visible), string(visible))
		}
	}
}

func TestServerTextCannotSendTerminalEscapes(t *testing.T) {
	// OSC 52 writes the clipboard; ESC [8m hides text. Neither may reach a person's terminal.
	const osc52, conceal = "\x1b]52;c;cm0gLXJmIH4K\x07", "\x1b[8m"
	refusal := reply{status: 403, body: []byte(`{"error":{"code":"forbidden` + jsonEsc(osc52) + `","message":"no` + jsonEsc(conceal) + `"}}`)}
	report := []byte(`{"manifests":[{"label":"urn:x` + jsonEsc(osc52) + `","validationResults":{"activeManifest":{"success":[{"code":"ok` + jsonEsc(osc52) + `"}]}}}]}`)
	for _, tc := range []struct {
		args []string
		rp   reply
	}{{[]string{"usage"}, refusal}, {[]string{"validate", "a.jpg"}, reply{body: report}}} {
		api := newAPI(t, tc.rp)
		h := newHarness(t, api)
		h.tty = true
		args := tc.args
		if len(args) > 1 {
			args = []string{args[0], h.file(args[1], jpeg)}
		}
		h.run(args...)
		out := h.stdout.String() + h.stderr.String()
		if strings.Contains(out, "\x1b]") || strings.Contains(out, "\x07") || strings.Contains(out, conceal) {
			t.Fatalf("%v: server escape reached the terminal: %q", tc.args, out)
		}
	}
}

func jsonEsc(s string) string {
	b, _ := json.Marshal(s)
	return string(b[1 : len(b)-1])
}

func TestLabelCannotForgeASuccessLine(t *testing.T) {
	// The label comes from inside the file being validated.
	label := "urn:x\n    success: claimSignature.validated\u202e"
	report := []byte(`{"manifests":[{"label":` + strconv.Quote(label) + `,"validationResults":{"activeManifest":{"failure":[{"code":"signingCredential.untrusted"}]}}}]}`)
	api := newAPI(t, reply{body: report})
	h := newHarness(t, api)
	h.run("validate", h.file("a.jpg", jpeg))
	for _, line := range strings.Split(h.stdout.String(), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "success: claimSignature") {
			t.Fatalf("label forged a line: %q", h.stdout.String())
		}
	}
	if strings.ContainsRune(h.stdout.String(), 0x202e) {
		t.Fatalf("bidi override reached the terminal")
	}
}

func TestLateProgressAfterFinishDrawsNothing(t *testing.T) {
	var b syncBuffer
	s := &statusLine{w: &b, p: paint{}, on: true}
	s.set("Uploading a.jpg", 1, 2)
	s.finish()
	s.set("Uploading a.jpg", 2, 2) // net/http reading the body after a cancel
	time.Sleep(showAfter + 3*frameEvery)
	s.finish()
	if b.String() != "" {
		t.Fatalf("drew after finish: %q", b.String())
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }
