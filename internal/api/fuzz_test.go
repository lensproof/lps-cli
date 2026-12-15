package api

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"
)

func isHostile(r rune) bool {
	return r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) ||
		(r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) ||
		r == 0x200e || r == 0x200f || r == 0x061c
}

func FuzzPrintable(f *testing.F) {
	for _, s := range []string{
		"", "plain", "a\nb\rc\td", "\x1b]52;c;aGVsbG8=\x07", "\x1b[31mred\x1b[0m", "\x9b31m",
		"\u202eevil\u202c", "\u2066x\u2069", "\u200e\u200f\u061c", "\x7f", "\x00\x01\x1f",
		"\xff\xfe\xc3", "\xed\xa0\x80", "ok é 中 \U0001f600", "\u0085next",
		strings.Repeat("\x1b", 100000), strings.Repeat("a\n", 50000),
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		out := Printable(s)
		for _, r := range out {
			if isHostile(r) {
				t.Fatalf("Printable(%q) = %q still holds %U", s, out, r)
			}
		}
		if strings.ContainsAny(out, "\n\r\t") {
			t.Fatalf("Printable(%q) = %q kept a line break or tab", s, out)
		}
		if again := Printable(out); again != out {
			t.Fatalf("not idempotent: Printable(%q) = %q, then %q", s, out, again)
		}
		if utf8.ValidString(s) && !utf8.ValidString(out) {
			t.Fatalf("valid input %q became invalid %q", s, out)
		}
	})
}

type fakeTransport func(*http.Request) (*http.Response, error)

func (f fakeTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// FuzzErrorAnswer feeds arbitrary error bodies and Retry-After values through the real
// answer parser in (*Client).once.
func FuzzErrorAnswer(f *testing.F) {
	bodies := []string{
		"", `{}`, `{"error":{"code":"x","message":"y"}}`, `{"error":{"code":"","message":"y"}}`,
		`{"error":null}`, `{"error":"str"}`, `null`, `[]`, `{"error":{"code":1}}`,
		"\xff\xfe", `{"error":{"code":"a\u001b]52;c;AAAA\u0007","message":"\u202eboo\nbar"}}`,
		`{"error":{"code":"` + strings.Repeat("A", 1<<16) + `"}}`, strings.Repeat("[", 100000),
		`{"error":{"code":"x","code":"y"}}`,
	}
	afters := []string{
		"", "0", "1", "30", "86399", "86400", "86401", "18446744073709551615",
		"18446744073709551616", "99999999999999999999999", "-1", "+5", " 5", "5 ", "1.5", "1e3",
		"Wed, 21 Oct 2026 07:28:00 GMT", "0x10", "٣", "\x00", "9223372036854775807", "9223372036854775808",
	}
	for _, b := range bodies {
		for _, a := range afters {
			f.Add(b, a, 429)
		}
	}
	f.Add("", "5", 503)
	f.Add("", "5", 200+99)
	f.Fuzz(func(t *testing.T, body, retryAfter string, status int) {
		if status < 300 || status > 599 {
			status = 500
		}
		c := &Client{Origin: "http://x.invalid", HTTP: &http.Client{Transport: fakeTransport(func(*http.Request) (*http.Response, error) {
			h := http.Header{}
			if retryAfter != "" {
				h["Retry-After"] = []string{retryAfter}
			}
			return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body))}, nil
		})}}
		res, e := c.once(t.Context(), Request{Method: "GET", Path: "/"})
		if res != nil || e == nil {
			t.Fatalf("status %d must be an error, got res=%v err=%v", status, res, e)
		}
		if e.Status != status {
			t.Fatalf("status %d became %d", status, e.Status)
		}
		if e.RetryAfter < 0 || e.RetryAfter > maxRetryAfter {
			t.Fatalf("Retry-After %q gave %v, outside 0..%v", retryAfter, e.RetryAfter, maxRetryAfter)
		}
		if !e.HasRetryAfter && e.RetryAfter != 0 {
			t.Fatalf("Retry-After %q: wait %v set without HasRetryAfter", retryAfter, e.RetryAfter)
		}
		if e.Code == "" {
			t.Fatalf("empty error code for body %q", body)
		}
		for _, s := range []string{e.Code, e.Message, e.Error()} {
			if Printable(s) != s {
				t.Fatalf("error text %q is not terminal-safe (body %q)", s, body)
			}
		}
	})
}
