package cli

import (
	"strings"
	"testing"
)

// Server text and file names are untrusted. Human output must not carry a terminal control
// sequence (OSC 52 writes the clipboard, CSI clears the screen), a C1 control, or a bidi
// override from any of them. JSON escapes them, so it may keep the value.
const hostile = "\x1b]52;c;ZXZpbA==\x07\x1b[2J\u202e\u009bX"

func assertTerminalSafe(t *testing.T, name, out string) {
	t.Helper()
	for _, bad := range []string{"\x1b", "\x07", "\u202e", "\u009b"} {
		if strings.Contains(out, bad) {
			t.Fatalf("%s carries %q:\n%q", name, bad, out)
		}
	}
}

func TestHumanOutputDropsHostileServerText(t *testing.T) {
	t.Run("usage warnings and orgId from the body", func(t *testing.T) {
		body := []byte(`{"orgId":"` + jsonEscape(hostile) + `","status":"approved","warnings":["` + jsonEscape(hostile) + `"]}`)
		onlyCtrl := []byte(`{"orgId":"\u001b\u0007\u202e\u009b","status":"approved","warnings":[]}`)
		api := newAPI(t, reply{body: body}, reply{body: body}, reply{body: body}, reply{body: onlyCtrl}, reply{body: onlyCtrl})
		h := newHarness(t, api)
		if code := h.run("usage"); code != 0 {
			t.Fatalf("usage exit %d: %s", code, h.stderr.String())
		}
		assertTerminalSafe(t, "usage stdout", h.stdout.String())
		assertTerminalSafe(t, "usage stderr", h.stderr.String())
		if code := h.run("status"); code != 0 {
			t.Fatalf("status exit %d: %s", code, h.stderr.String())
		}
		assertTerminalSafe(t, "status stdout", h.stdout.String())
		assertTerminalSafe(t, "status stderr", h.stderr.String())
		lh, _ := loginHarness(t, api)
		lh.stdin = loginKey + "\n"
		if code := lh.run("login", "--with-key"); code != 0 {
			t.Fatalf("login exit %d: %s", code, lh.stderr.String())
		}
		assertTerminalSafe(t, "login stdout", lh.stdout.String())
		assertTerminalSafe(t, "login stderr", lh.stderr.String())
		// An orgId made only of stripped control characters must not print an empty Organization line.
		if code := h.run("usage"); code != 0 || strings.Contains(h.stdout.String(), "Organization:") {
			t.Fatalf("control-only usage: exit %d, stdout %q", code, h.stdout.String())
		}
		if code := h.run("status"); code != 0 || strings.Contains(h.stdout.String(), "Organization:") {
			t.Fatalf("control-only status: exit %d, stdout %q", code, h.stdout.String())
		}
	})
	t.Run("X-Lens-Warnings and X-Request-Id on a signed file", func(t *testing.T) {
		api := newAPI(t, reply{body: signedJPEG, headers: map[string]string{"X-Lens-Warnings": "\u202eevil", "X-Request-Id": "r\u202eid\u009b"}})
		h := newHarness(t, api)
		in := h.file("a.jpg", jpeg)
		if code := h.run("sign", in); code != 0 {
			t.Fatalf("exit %d: %s", code, h.stderr.String())
		}
		assertTerminalSafe(t, "stderr", h.stderr.String())
	})
	t.Run("X-Request-Id on an API error", func(t *testing.T) {
		api := newAPI(t, reply{status: 400, code: "bad_thing", headers: map[string]string{"X-Request-Id": "r\u202eid\u009b"}})
		h := newHarness(t, api)
		in := h.file("a.jpg", jpeg)
		if code := h.run("sign", in); code == 0 {
			t.Fatal("want failure")
		}
		assertTerminalSafe(t, "stderr", h.stderr.String())
	})
	t.Run("file names in refusals and summaries", func(t *testing.T) {
		name := "a\u202e\u009bb.txt"
		api := newAPI(t, reply{body: signedJPEG})
		h := newHarness(t, api)
		bad := h.file(name, []byte("hello"))
		if code := h.run("sign", bad); code != 5 {
			t.Fatalf("exit %d", code)
		}
		assertTerminalSafe(t, "unrecognized_file", h.stderr.String())
		if code := h.run("sign", h.dir+"/no\u202esuch.jpg"); code != 5 {
			t.Fatalf("exit %d", code)
		}
		assertTerminalSafe(t, "input_unreadable", h.stderr.String())
		ok := h.file("p\u202eq.jpg", jpeg)
		if code := h.run("sign", ok, "--dry-run"); code != 0 {
			t.Fatalf("exit %d", code)
		}
		assertTerminalSafe(t, "dry run", h.stderr.String())
		if code := h.run("sign", ok, "-o", h.dir+"/o\u202e.jpg"); code != 0 {
			t.Fatalf("exit %d: %s", code, h.stderr.String())
		}
		assertTerminalSafe(t, "signed summary", h.stderr.String())
	})
	t.Run("JSON keeps the value, escaped", func(t *testing.T) {
		api := newAPI(t, reply{body: []byte(`{"status":"approved","warnings":["` + jsonEscape(hostile) + `"]}`)})
		h := newHarness(t, api)
		if code := h.run("usage", "--json"); code != 0 {
			t.Fatalf("exit %d", code)
		}
		if strings.ContainsAny(h.stdout.String(), "\x1b\x07") {
			t.Fatalf("json stdout holds a raw control character: %q", h.stdout.String())
		}
		w := h.json()["usage"].(map[string]any)["warnings"].([]any)[0].(string)
		if w != hostile {
			t.Fatalf("json warning = %q, want it unchanged", w)
		}
	})
}

func jsonEscape(s string) string {
	var b strings.Builder
	for _, r := range s {
		b.WriteString(`\u` + strings.Repeat("0", 4-len(hex(r))) + hex(r))
	}
	return b.String()
}

func hex(r rune) string {
	const d = "0123456789abcdef"
	if r == 0 {
		return "0"
	}
	s := ""
	for ; r > 0; r >>= 4 {
		s = string(d[r&15]) + s
	}
	return s
}
