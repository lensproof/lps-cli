package cli

import (
	"bytes"
	"strings"
	"testing"
)

// FuzzRedactor splits an arbitrary stream into arbitrary Write chunks. The output must be
// exactly the whole stream with each whole key replaced, so a key that arrives split across
// Write calls is still caught.
func FuzzRedactor(f *testing.F) {
	for _, s := range []struct {
		key, in string
		cut     uint8
	}{
		{"lps_secret", "error: lps_secret rejected", 7},
		{"lps_secret", "error: lps_secret rejected", 13},
		{"lps_secret", "lps_secretlps_secret", 4},
		{"aa", "aaaa", 1}, {"aa", "aaa", 2}, {"abab", "ababab", 3},
		{"k", "", 0}, {"", "anything", 3}, {"d", "[redacted]", 5},
		{"\xff\xfe", "x\xff\xfey", 2}, {"key", "ke", 1}, {"key", "ke", 0},
		{"lps_secret", "x lps_live_0123456789abcdef_" + strings.Repeat("A", 43) + " y", 11},
		{"lps_secret", "lps_live_0123456789abcdef_" + strings.Repeat("A", 42), 5},
		{"lps_secret", "\x1b]52;c;bHBzX3NlY3JldA==\x07 lps_secret", 9},
	} {
		f.Add(s.key, s.in, s.cut)
	}
	f.Fuzz(func(t *testing.T, key, in string, cut uint8) {
		var sink bytes.Buffer
		k := key
		r := newRedactor(&sink, &k)
		// Chunk sizes come from cut and the data itself, so the fuzzer can steer them.
		rest := []byte(in)
		for i := 0; len(rest) > 0; i++ {
			n := int(cut)%7 + 1
			if i%2 == 1 && len(rest) > 0 {
				n = int(rest[0])%5 + 1
			}
			n = min(n, len(rest))
			wrote, err := r.Write(rest[:n])
			if err != nil || wrote != n {
				t.Fatalf("Write returned %d, %v for %d bytes", wrote, err, n)
			}
			rest = rest[n:]
		}
		r.Flush()
		// Chunking must not change the answer, and no whole key, the active one or a
		// key-shaped string, may reach the writer. Overlapping matches collapse into one
		// "[redacted]", so the oracle is the one-write result, not strings.ReplaceAll.
		var whole bytes.Buffer
		w := newRedactor(&whole, &k)
		w.Write([]byte(in))
		w.Flush()
		want := whole.String()
		if !strings.Contains(in, "[redacted]") {
			visible := strings.ReplaceAll(want, "[redacted]", "\x00")
			if key != "" && !strings.Contains(key, "\x00") && strings.Contains(visible, key) {
				t.Fatalf("key %q survived in %q", key, want)
			}
			if keyShapeAnywhere.MatchString(visible) {
				t.Fatalf("a key-shaped string survived in %q", want)
			}
		}
		if sink.String() != want {
			t.Fatalf("key %q, stream %q: wrote %q, want %q", key, in, sink.String(), want)
		}
	})
}

// Found by FuzzRedactor: the redactor looked at each Write alone, so a key split across two
// Writes went through whole.
func TestRedactorCatchesAKeySplitAcrossWrites(t *testing.T) {
	var sink bytes.Buffer
	key := "lps_secret"
	r := newRedactor(&sink, &key)
	r.Write([]byte("bad key lps_se"))
	r.Write([]byte("cret, again lps_"))
	r.Write([]byte("sec"))
	r.Write([]byte("ret."))
	r.Write([]byte(" lps_se")) // a real prefix that never completes
	r.Flush()
	if got, want := sink.String(), "bad key [redacted], again [redacted]. lps_se"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
