package cli

import (
	"bytes"
	"strings"
	"testing"
)

// A key typed into argv by mistake is not the active key, so the exact-match redactor alone
// would echo it back in a usage error or a "Cannot read" message.
func TestKeyShapedArgvIsNeverEchoed(t *testing.T) {
	typed := "lps_live_" + strings.Repeat("a", 16) + "_" + strings.Repeat("Z", 43)
	for _, args := range [][]string{
		{"login", "--with-key=" + typed},
		{typed},
		{"sign", typed},
		{"validate", typed},
		{"usage", typed},
	} {
		for _, asJSON := range []bool{false, true} {
			h := newHarness(t, nil)
			a := args
			if asJSON {
				a = append(append([]string{}, args...), "--json")
			}
			h.run(a...)
			for name, out := range map[string]string{"stdout": h.stdout.String(), "stderr": h.stderr.String()} {
				if strings.Contains(out, typed) || strings.Contains(out, strings.Repeat("Z", 43)) {
					t.Fatalf("%v: key reached %s: %q", a, name, out)
				}
			}
		}
	}
}

func TestRedactorShapeMatchSurvivesAnySplit(t *testing.T) {
	shaped := "lps_live_0123456789abcdef_" + strings.Repeat("Q", 43)
	stream := "before " + shaped + " middle " + shaped + shaped + " tail lps_live_0123 end"
	want := "before [redacted] middle [redacted][redacted] tail lps_live_0123 end"
	other := "lps_live_" + strings.Repeat("0", 16) + "_" + strings.Repeat("s", 43) // the active key, a different one
	run := func(chunks func(int) int) string {
		var sink bytes.Buffer
		r := newRedactor(&sink, &other)
		for b := []byte(stream); len(b) > 0; {
			n := min(chunks(len(b)), len(b))
			r.Write(b[:n])
			b = b[n:]
		}
		r.Flush()
		return sink.String()
	}
	if got := run(func(int) int { return len(stream) }); got != want {
		t.Fatalf("one write: got %q, want %q", got, want)
	}
	for size := 1; size <= 80; size++ {
		if got := run(func(int) int { return size }); got != want {
			t.Fatalf("chunks of %d: got %q, want %q", size, got, want)
		}
	}
	// Limit, stated exactly: a shape match is held back only while its tail could still grow
	// into one, at most 68 bytes, and is released by Flush, redacted once it holds 20 or more
	// secret characters.
	var sink bytes.Buffer
	r := newRedactor(&sink, &other)
	r.Write([]byte("lps_live_0123456789abcdef_" + strings.Repeat("Q", 42)))
	if sink.Len() != 0 {
		t.Fatalf("a 68-byte partial key was written early: %q", sink.String())
	}
	r.Flush()
	if sink.String() != "[redacted]" {
		t.Fatalf("Flush did not release the partial, redacted: %q", sink.String())
	}
}

// A captive portal answers 200 with HTML. status must not report that as a working key.
func TestStatusNeedsAUsageReport(t *testing.T) {
	for name, body := range map[string]string{
		"html":           "<html><body>Sign in to the wifi</body></html>",
		"json no status": `{"hello":"world"}`,
		"other status":   `{"status":"suspended"}`,
		"empty":          "",
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, newAPI(t, reply{body: []byte(body)}))
			if code := h.run("status", "--json"); code != exitTryLater {
				t.Fatalf("exit %d, want %d: %s", code, exitTryLater, h.stdout.String())
			}
			if m := h.json(); errCode(m) != "unexpected_response" || m["ok"] != false {
				t.Fatalf("json = %v", m)
			}
		})
	}
}

// Overlapping and touching matches of the active key and of key-shaped text: no byte of either
// may survive, however the stream is cut into writes.
func TestRedactorOverlapsAndAdjacency(t *testing.T) {
	head := "lps_live_" + strings.Repeat("c", 16) + "_"
	active := "lps_live_" + strings.Repeat("a", 16) + "_" + strings.Repeat("T", 43)
	other := "lps_live_" + strings.Repeat("b", 16) + "_" + strings.Repeat("U", 43)
	cases := []struct {
		name, key, in, want string
		forbid              []string
	}{
		// A key-shaped string starts inside the active key and ends beyond it.
		{"shape starts inside active", "KK-" + head + strings.Repeat("V", 10), "x" + "KK-" + head + strings.Repeat("V", 43) + "y", "x[redacted]y", []string{"VVV", "KK-", "lps_live_cc"}},
		// A key-shaped string starts before the active key and ends inside it.
		{"shape ends inside active", strings.Repeat("V", 10) + "ZZ", "x" + head + strings.Repeat("V", 33) + strings.Repeat("V", 10) + "ZZ" + "y", "x[redacted]y", []string{"VVV", "ZZ", "lps_live_cc"}},
		// Two key-shaped strings, the second starting inside the first's secret part.
		{"shapes overlap each other", "unrelated", "x" + head + strings.Repeat("X", 17) + "lps_live_" + strings.Repeat("d", 16) + "_" + strings.Repeat("W", 43) + "y", "x[redacted]y", []string{"WWW", "XXX"}},
		{"touching", active, active + other + "|" + other + active, "[redacted][redacted]|[redacted][redacted]", []string{"TTT", "UUU"}},
		{"active key is itself shaped and repeated", active, "k=" + active + active, "k=[redacted][redacted]", []string{"TTT"}},
	}
	for _, tc := range cases {
		var whole bytes.Buffer
		k := tc.key
		w := newRedactor(&whole, &k)
		w.Write([]byte(tc.in))
		w.Flush()
		if tc.want != "" && whole.String() != tc.want {
			t.Fatalf("%s: got %q, want %q", tc.name, whole.String(), tc.want)
		}
		for size := 1; size <= 90; size++ {
			var sink bytes.Buffer
			r := newRedactor(&sink, &k)
			for b := []byte(tc.in); len(b) > 0; {
				n := min(size, len(b))
				r.Write(b[:n])
				b = b[n:]
			}
			r.Flush()
			for _, f := range tc.forbid {
				if strings.Contains(sink.String(), f) {
					t.Fatalf("%s (chunks of %d): %q survived in %q", tc.name, size, f, sink.String())
				}
			}
			if sink.String() != whole.String() {
				t.Fatalf("%s (chunks of %d): %q differs from one write %q", tc.name, size, sink.String(), whole.String())
			}
		}
	}
}

func TestTruncatedKeyIsRedactedToo(t *testing.T) {
	// A pasted key that lost characters still carries most of its secret.
	cut := "lps_live_0123456789abcdef_" + strings.Repeat("Q", 30)
	if got := string(redactKeys([]byte("unknown command "+cut+" here"), new(string))); strings.Contains(got, strings.Repeat("Q", 20)) {
		t.Fatalf("truncated key survived: %q", got)
	}
}
