package keyring

import (
	"fmt"
	"strings"
	"testing"
)

// tokenize models how security -i splits a command line, conservatively: it reads one
// command per line, splits on spaces and tabs, and honors double quotes with backslash
// escapes. It also reports when '#' (comment) or ';' could end or add a command.
func tokenize(line string) (tokens []string, extraCommand bool) {
	var cur strings.Builder
	inTok, inQuote := false, false
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case inQuote && c == '\\' && i+1 < len(line):
			i++
			cur.WriteByte(line[i])
		case c == '"':
			inQuote, inTok = !inQuote, true
		case inQuote:
			cur.WriteByte(c)
		case c == ' ' || c == '\t':
			if inTok {
				tokens, inTok = append(tokens, cur.String()), false
				cur.Reset()
			}
		case c == '\n' || c == '\r' || c == ';' || c == '#' || c == '\\' || c == '\'' || c == '`':
			// A newline starts another command; the rest can quote, escape, or comment.
			// Only a final newline is the end of this command.
			if c == '\n' && i == len(line)-1 {
				continue
			}
			return nil, true
		default:
			cur.WriteByte(c)
			inTok = true
		}
	}
	if inQuote {
		return nil, true
	}
	if inTok {
		tokens = append(tokens, cur.String())
	}
	return tokens, false
}

func FuzzMacOSSetQuoting(f *testing.F) {
	for _, p := range [][2]string{
		{"https://sign.lensproof.app", "lps_abcDEF123"}, {"", ""}, {"a", "b c"}, {"a b", "k"},
		{"o", "k\nadd-generic-password -s evil"}, {"o\n", "k"}, {"o", `k" -w "x`}, {"o", "k;x"},
		{"o", "k#x"}, {"o", `k\`}, {"-w", "key"}, {"o", "-U"}, {"o", "-"}, {"-", "k"},
		{"o", "k\x00"}, {"o", "k\r"}, {"o\t", "k"}, {"ö", "k"}, {"o", "\xff"}, {"o", "k'x"},
		{"o", "k`x"}, {"o", "k$(x)"}, {"[a]", "[b]"}, {strings.Repeat("a", 1<<20), "k"},
	} {
		f.Add(p[0], p[1])
	}
	f.Fuzz(func(t *testing.T, origin, key string) {
		var stdin string
		m := MacOS{run: func(in, name string, args ...string) ([]byte, int, error) {
			if name == "security" && len(args) == 1 && args[0] == "-i" {
				stdin = in
			}
			return nil, 0, nil
		}}
		_ = m.Set(origin, key) // refusing is fine; whatever it sends must be safe
		if stdin == "" {
			return
		}
		toks, extra := tokenize(stdin)
		want := []string{"add-generic-password", "-U", "-s", service, "-a", origin, "-l", label, "-w", key}
		if extra || fmt.Sprint(toks) != fmt.Sprint(want) || len(toks) != len(want) {
			t.Fatalf("origin %q key %q sent %q, which tokenizes to %q (extra command: %v), want %q", origin, key, stdin, toks, extra, want)
		}
		for _, v := range []string{origin, key} {
			if strings.HasPrefix(v, "-") {
				t.Fatalf("value %q starts with '-', so security could read it as an option; sent %q", v, stdin)
			}
		}
	})
}
