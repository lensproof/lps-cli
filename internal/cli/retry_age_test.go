package cli

// Ways a send can cost a user money after the computer slept, or a wait or a check ran long:
//   - It sends a key that the API may have forgotten, 24 hours after admitting it, and the API
//     bills it as a new request.
//   - It reads the age of the key from the monotonic clock, which stands still during sleep.
//   - It tells the caller to run the same command again for a free replay, which the journal
//     then refuses, or which is billed when the caller's own key is in the command.
//   - It takes its own refusals to mean the key was never billed, when another run on the same
//     file has sent it since.
//   - It checks the age before a retry and not before the first send, which can come long after
//     the run took the key.
//   - It leaves a key that the API never admitted unusable.

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"time"
	"unsafe"
)

// sends counts the requests after the first from that the API can bill.
func sends(api *fakeAPI, from int) (n int) {
	for _, r := range api.requests()[from:] {
		if r.path == "/v1/sign" || r.path == "/v1/copies" {
			n++
		}
	}
	return n
}

// serve answers from replies and moves the harness clock by d while the at-th billable
// request from now is in flight.
func serve(h *harness, api *fakeAPI, replies []reply, at int, d time.Duration) {
	n := 0
	api.answer = func(g got) reply {
		if g.path != "/v1/usage" {
			if n++; n == at {
				h.pass(d)
			}
		}
		if len(replies) == 0 {
			return reply{status: 500, code: "out_of_replies"}
		}
		next := replies[0]
		replies = replies[1:]
		return next
	}
}

func hintOf(m map[string]any) string {
	e, _ := m["error"].(map[string]any)
	s, _ := e["hint"].(string)
	return s
}

func TestARetryNeverSendsAKeyTheAPIMayHaveForgotten(t *testing.T) {
	const slept = 25 * time.Hour
	lost := reply{hangUp: true}
	signed := reply{body: signedJPEG}
	refused := reply{status: 429, code: "rate_limited_per_minute", headers: map[string]string{"Retry-After": "30"}}
	for name, tc := range map[string]struct {
		// earlier is how long before this run another run sent the file and lost the answer.
		earlier time.Duration
		key     string // --idempotency-key
		replies []reply
		// The clock moves by inFlight during this run's at-th send, and by inWait during a wait.
		at               int
		inFlight, inWait time.Duration
		sends            int
	}{
		"slept during the request":                    {replies: []reply{lost, approvedUsage, signed}, at: 1, inFlight: slept, sends: 1},
		"slept during the wait":                       {replies: []reply{lost, approvedUsage, signed}, inWait: slept, sends: 1},
		"an earlier run's key passed 23h in a wait":   {earlier: 23*time.Hour - time.Minute, replies: []reply{lost, signed}, inWait: 2 * time.Minute, sends: 1},
		"refused, after an earlier run's lost send":   {earlier: 22 * time.Hour, replies: []reply{refused, signed}, inWait: 2 * time.Hour, sends: 1},
		"the caller's own key":                        {key: "job-42", replies: []reply{approvedUsage, lost, signed}, at: 1, inFlight: slept, sends: 1},
		"slept during the last attempt, with no more": {replies: []reply{lost, approvedUsage, lost, lost, lost, lost}, at: 5, inFlight: slept, sends: 5},
	} {
		t.Run(name, func(t *testing.T) {
			api := newAPI(t)
			h := newHarness(t, api)
			args := []string{"sign", h.file("a.jpg", jpeg), "--json"}
			if tc.key != "" {
				args = append(args, "--idempotency-key", tc.key)
			}
			if tc.earlier > 0 {
				api.replies = lostAnswer()
				h.run(args...)
				h.now = h.now.Add(tc.earlier)
			}
			before := len(api.requests())
			serve(h, api, tc.replies, tc.at, tc.inFlight)
			h.sleep = func(ctx context.Context, d time.Duration) error {
				h.pass(tc.inWait)
				return ctx.Err()
			}
			code := h.run(args...)
			if n := sends(api, before); n != tc.sends || code != exitNeedsNewKey {
				t.Fatalf("%d sends and exit %d, want %d and %d\n%s", n, code, tc.sends, exitNeedsNewKey, h.stdout.String())
			}
			hint := hintOf(h.json())
			if strings.Contains(hint, "replay") || strings.Contains(hint, "Run the same command") ||
				!strings.Contains(hint, "lps usage") || !strings.Contains(hint, "--new-key") {
				t.Fatalf("hint = %q", hint)
			}
			if tc.key != "" {
				if !strings.Contains(hint, "--idempotency-key") {
					t.Fatalf("hint does not warn against sending the caller's key again: %q", hint)
				}
				return
			}
			// The hint is true: the journal now refuses the same command.
			sent := len(api.requests())
			if code := h.run(args...); code != exitNeedsNewKey || errCode(h.json()) != "needs_new_key" || len(api.requests()) != sent {
				t.Fatalf("rerun: exit %d %s", code, h.stdout.String())
			}
		})
	}
}

// sleptMac is at as Go reads the clock after a Mac slept for d: the wall clock is d later and
// the monotonic reading has not moved. No public call makes such a time, so this adds to the
// seconds in the first word of a time.Time, and checks that it did what it says.
func sleptMac(t *testing.T, at time.Time, d time.Duration) time.Time {
	t.Helper()
	after := at
	*(*uint64)(unsafe.Pointer(&after)) += uint64(d/time.Second) << 30
	if after.Sub(at) != 0 || after.Round(0).Sub(at.Round(0)) != d {
		t.Fatalf("time.Time is laid out another way: monotonic %v, wall %v", after.Sub(at), after.Round(0).Sub(at.Round(0)))
	}
	return after
}

func TestTheAgeOfAKeyIsWallTime(t *testing.T) {
	api := newAPI(t)
	h := newHarness(t, api)
	h.now = time.Now() // with a monotonic reading, as in the built binary
	in := h.file("a.jpg", jpeg)
	serve(h, api, []reply{{hangUp: true}, approvedUsage, {body: signedJPEG}}, 0, 0)
	h.sleep = func(ctx context.Context, d time.Duration) error {
		h.now = sleptMac(t, h.now, 25*time.Hour)
		return ctx.Err()
	}
	if code := h.run("sign", in, "--json"); code != exitNeedsNewKey || sends(api, 0) != 1 {
		t.Fatalf("%d sends and exit %d, want 1 and %d\n%s", sends(api, 0), code, exitNeedsNewKey, h.stdout.String())
	}
}

func TestARunThatSleptDoesNotSendAKeyAnotherRunMayHaveBeenBilledFor(t *testing.T) {
	// Run a is refused before admission and waits. Run b, on the same file, takes the same key,
	// may be billed, and loses the answer. Then the computer sleeps past the key's life at the
	// API. Nothing of a's was admitted, and b's was.
	lost := reply{hangUp: true}
	api := newAPI(t, reply{status: 429, code: "rate_limited_per_minute", headers: map[string]string{"Retry-After": "30"}},
		approvedUsage, lost, lost, lost, lost, lost, reply{body: signedJPEG})
	a, b := newHarness(t, api), newHarness(t, api)
	b.vars["LPS_STATE_DIR"] = a.state
	a.sleep = func(ctx context.Context, d time.Duration) error {
		if code := b.run("sign", b.file("a.jpg", jpeg), "--json"); code != exitTryLater {
			t.Errorf("run b: exit %d %s", code, b.stdout.String())
		}
		a.pass(25 * time.Hour)
		return ctx.Err()
	}
	in := a.file("a.jpg", jpeg)
	code := a.run("sign", in, "--json")
	if n := sends(api, 0); n != 6 || code != exitTryLater {
		t.Fatalf("%d sends and exit %d, want 6 (1 of a, 5 of b) and %d\n%s", n, code, exitTryLater, a.stdout.String())
	}
	if hint := hintOf(a.json()); strings.Contains(hint, "replay") || strings.Contains(hint, "--idempotency-key") {
		t.Fatalf("hint = %q", hint)
	}
	// a's next run reads b's send from the journal.
	sent := len(api.requests())
	if code := a.run("sign", in, "--json"); code != exitNeedsNewKey || errCode(a.json()) != "needs_new_key" || len(api.requests()) != sent {
		t.Fatalf("rerun: exit %d %s", code, a.stdout.String())
	}
}

func TestAKeyTheAPINeverAdmittedIsSentByTheNextRunAfterALongSleep(t *testing.T) {
	// A refusal before admission binds no key. The run that slept stops, because it cannot
	// know what other runs did with the key. The next one reads the journal and sends it.
	api := newAPI(t, reply{status: 503, code: "server_busy", headers: map[string]string{"Retry-After": "2"}}, reply{body: signedJPEG})
	h := newHarness(t, api)
	h.sleep = func(ctx context.Context, d time.Duration) error {
		h.pass(25 * time.Hour)
		return ctx.Err()
	}
	in := h.file("a.jpg", jpeg)
	if code := h.run("sign", in, "--json"); code != exitTryLater || sends(api, 0) != 1 {
		t.Fatalf("%d sends and exit %d, want 1 and %d\n%s", sends(api, 0), code, exitTryLater, h.stdout.String())
	}
	key := h.json()["idempotencyKey"]
	if code := h.run("sign", in, "--json"); code != exitOK || sends(api, 0) != 2 || h.json()["idempotencyKey"] != key {
		t.Fatalf("rerun: %d sends, exit %d %s", sends(api, 0), code, h.stdout.String())
	}
}

func TestAFirstSendIsNotMadeWithAKeyThatGrewOldInTheUsageCheck(t *testing.T) {
	unanswered := reply{status: 500, code: "internal_error"}
	for name, tc := range map[string]struct {
		key   string        // --idempotency-key; without one, an earlier run lost its answer
		slept time.Duration // while the usage check is in flight
		usage reply         // what it answers after that
	}{
		"a rerun at 22h":                       {slept: 3 * time.Hour, usage: approvedUsage},
		"a rerun whose check then got none":    {slept: 3 * time.Hour, usage: unanswered},
		"the caller's own key, from the start": {key: "job-42", slept: 25 * time.Hour, usage: approvedUsage},
	} {
		t.Run(name, func(t *testing.T) {
			// The earlier run gets no answer from usage either, so this run has to ask again.
			api := newAPI(t, reply{hangUp: true}, unanswered)
			h := newHarness(t, api)
			args := []string{"sign", h.file("a.jpg", jpeg), "--json"}
			if tc.key != "" {
				args = append(args, "--idempotency-key", tc.key)
			} else {
				h.run(args...)
				h.pass(22 * time.Hour)
			}
			before := len(api.requests())
			api.answer = func(g got) reply {
				if g.path == "/v1/usage" {
					h.pass(tc.slept)
					return tc.usage
				}
				return reply{body: signedJPEG}
			}
			code := h.run(args...)
			if n := sends(api, before); n != 0 || code != exitNeedsNewKey || errCode(h.json()) != "needs_new_key" {
				t.Fatalf("%d sends and exit %d, want 0 and %d\n%s", n, code, exitNeedsNewKey, h.stdout.String())
			}
			if hint := hintOf(h.json()); strings.Contains(hint, "replay") || !strings.Contains(hint, "lps usage") ||
				!strings.Contains(hint, "--new-key") || tc.key != "" != strings.Contains(hint, "--idempotency-key") {
				t.Fatalf("hint = %q", hint)
			}
		})
	}
}

type writerFunc func([]byte) (int, error)

func (w writerFunc) Write(p []byte) (int, error) { return w(p) }

func TestAKeyNeverSeenAdmittedIsNotSentFirstByARunThatSlept(t *testing.T) {
	// An earlier run was refused before admission, so this run takes the key as never sent. The
	// computer sleeps a day between taking it and sending it, and lps says so on the way.
	api := newAPI(t, reply{status: 403, code: "key_expired"}, reply{body: signedJPEG})
	h := newHarness(t, api)
	in := h.file("a.jpg", jpeg)
	h.run("sign", in, "--json")
	var stderr bytes.Buffer
	code := Run(context.Background(), []string{"sign", in}, Env{
		Getenv: func(k string) string { return h.vars[k] },
		Now:    h.clock,
		Stdout: io.Discard,
		Stderr: writerFunc(func(p []byte) (int, error) {
			if strings.Contains(string(p), "Reusing this file's Idempotency-Key") {
				h.pass(25 * time.Hour)
			}
			return stderr.Write(p)
		}),
	})
	if n := sends(api, 1); n != 0 || code != exitTryLater || !strings.Contains(stderr.String(), "did not send") {
		t.Fatalf("%d sends and exit %d, want 0 and %d\n%s", n, code, exitTryLater, stderr.String())
	}
	// The refused run left nothing that may have been billed, so the next one sends the key.
	if code := h.run("sign", in, "--json"); code != exitOK || sends(api, 1) != 1 {
		t.Fatalf("rerun: %d sends, exit %d %s", sends(api, 1), code, h.stdout.String())
	}
}

func TestACopyIsNotRetriedWithAForgottenKey(t *testing.T) {
	lost := reply{hangUp: true}
	answered := copyReply(t, copyTrace(photoKey()), nil, signedJPEG)
	for name, tc := range map[string]struct {
		earlier, inFlight, inWait time.Duration // as for sign
		replies                   []reply
	}{
		"slept during the request":                  {inFlight: 25 * time.Hour, replies: []reply{lost, approvedUsage, answered}},
		"an earlier run's key passed 23h in a wait": {earlier: 23*time.Hour - time.Minute, inWait: 2 * time.Minute, replies: []reply{lost, answered}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newCopyHarness(t)
			args := []string{h.photo, "--for", label}
			if tc.earlier > 0 {
				h.api.replies = lostAnswer()
				h.run(append([]string{"copy"}, args...)...)
				h.pass(tc.earlier)
			}
			before := len(h.api.requests())
			serve(h.harness, h.api, tc.replies, 1, tc.inFlight)
			h.sleep = func(ctx context.Context, d time.Duration) error {
				h.pass(tc.inWait)
				return ctx.Err()
			}
			m := h.expect(exitNeedsNewKey, "network_error", args...)
			if n := sends(h.api, before); n != 1 {
				t.Fatalf("%d sends, want 1", n)
			}
			if hint := hintOf(m); strings.Contains(hint, "replay") || strings.Contains(hint, "Run the same command") ||
				!strings.Contains(hint, "lps usage") || !strings.Contains(hint, "--new-copy") || strings.Contains(hint, "--new-key") {
				t.Fatalf("hint = %q", hint)
			}
			// The hint is true: the journal now refuses the same command.
			sent := len(h.api.requests())
			h.expect(exitNeedsNewKey, "needs_new_key", args...)
			if len(h.api.requests()) != sent {
				t.Fatal("the rerun sent a request")
			}
		})
	}
}
