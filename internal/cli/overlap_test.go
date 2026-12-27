package cli

// Two runs for one file can overlap, and --new-key or --new-copy in the second replaces the
// journal entry under the first. Ways the first run's outcome then hurts the user:
//   - Its refusal erases that the second run's send may have been billed, so a later rerun bills
//     a starter workspace again, or anyone a day later, without asking.
//   - Its delivery marks the second run's key as delivered: that run's hint then says to repeat
//     --new-key, and its lost, billed copy cannot be had again for free.

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// overlap runs second while the request of first is open. Both requests are then open at once,
// and first gets its answer and ends before second gets its own. Each has to send.
func overlap(api *fakeAPI, first, second func()) {
	open, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	api.mu.Lock()
	api.before = func() {
		api.mu.Lock()
		api.before = func() { close(open); <-release }
		api.mu.Unlock()
		go func() { defer close(done); second() }()
		select {
		case <-open:
		case <-done: // it sent nothing, which the caller's checks report
		}
	}
	api.mu.Unlock()
	first()
	close(release)
	<-done
}

// signKeys is the Idempotency-Key of every file sent to be signed.
func signKeys(api *fakeAPI) (keys []string) {
	for _, r := range api.requests() {
		if r.path == "/v1/sign" {
			keys = append(keys, r.header.Get("Idempotency-Key"))
		}
	}
	return keys
}

// signTwice overlaps a sign with a sign --new-key of the same file, on one state folder. The API
// answers the first with first and the second with second, and signs anything sent after them.
func signTwice(t *testing.T, workspace string, first, second reply) (api *fakeAPI, a, b *harness, photo string, aExit, bExit int) {
	api = newAPI(t)
	signs := 0
	api.answer = func(r got) reply {
		if r.path == "/v1/usage" {
			return reply{body: []byte(`{"status":"` + workspace + `"}`)}
		}
		signs++
		switch signs {
		case 1:
			return first
		case 2:
			return second
		}
		return reply{body: signedJPEG}
	}
	a, b = newHarness(t, api), newHarness(t, api)
	b.vars["LPS_STATE_DIR"] = a.state
	photo = a.file("cat.jpg", jpeg)
	overlap(api,
		func() { aExit = a.run("sign", photo, "--json") },
		func() { bExit = b.run("sign", photo, "--new-key", "-o", b.dir+"/new.jpg", "--json") })
	if keys := signKeys(api); len(keys) != 2 || keys[0] == keys[1] {
		t.Fatalf("want one send under each of two keys, sent %v", keys)
	}
	return api, a, b, photo, aExit, bExit
}

func TestSignRefusalOfAReplacedKeyKeepsTheNewKeysLostSend(t *testing.T) {
	refused := reply{status: 429, code: "rate_limited", headers: map[string]string{"Retry-After": "600"}}
	lost := reply{body: []byte("not a picture")}
	for name, c := range map[string]struct {
		later     time.Duration
		workspace string
	}{
		"a day later":                     {25 * time.Hour, "approved"},
		"at once, on a starter workspace": {0, "trial"},
	} {
		t.Run(name, func(t *testing.T) {
			api, a, _, photo, aExit, bExit := signTwice(t, c.workspace, refused, lost)
			if aExit != exitTryLater || bExit != exitTryLater {
				t.Fatalf("exits %d and %d, want both %d", aExit, bExit, exitTryLater)
			}
			a.now = a.now.Add(c.later)
			exit := a.run("sign", photo, "--json")
			if keys := signKeys(api); len(keys) != 2 {
				t.Errorf("the rerun sent the file again, unasked: keys %v", keys)
			}
			if code := errCode(a.json()); exit != exitNeedsNewKey || code != "needs_new_key" {
				t.Fatalf("rerun: exit %d %q, want %d needs_new_key\n%s", exit, code, exitNeedsNewKey, a.stdout.String())
			}
		})
	}
}

func TestSignDeliveryOfAReplacedKeyDoesNotDeliverTheNewOne(t *testing.T) {
	_, _, b, _, aExit, bExit := signTwice(t, "approved", reply{body: signedJPEG}, reply{status: 504, code: "gateway_timeout"})
	if aExit != exitOK || bExit != exitTryLater {
		t.Fatalf("exits %d and %d, want %d and %d", aExit, bExit, exitOK, exitTryLater)
	}
	if _, hint := failureOf(b.json()); !strings.Contains(hint, "without --new-key") {
		t.Errorf("the hint would make another billed signature: %q", hint)
	}
}

func TestCopyDeliveryOfAReplacedKeyKeepsTheNewCopyFreeToGet(t *testing.T) {
	key := photoKey()
	made := func() reply { return copyReply(t, copyTrace(key), nil, signedJPEG) }
	lost := reply{body: signedJPEG}
	a := newCopyHarness(t, made(), made(), lost, reply{body: []byte(`{"status":"approved"}`)}, made())
	// Two runs for a photo with no kept key take turns, so make one copy of it first.
	a.expect(exitOK, "", a.photo, "--for", "Sam")
	b := newHarness(t, a.api)
	b.vars = a.vars
	var aExit, bExit int
	overlap(a.api,
		func() { aExit = a.run("copy", a.photo, "--for", label, "--json") },
		func() { bExit = b.run("copy", a.photo, "--for", label, "--new-copy", "--json") })
	if aExit != exitOK || bExit != exitTryLater {
		t.Fatalf("exits %d and %d, want %d and %d\n%s%s", aExit, bExit, exitOK, exitTryLater, a.stdout.String(), b.stdout.String())
	}
	a.expect(exitOK, "", a.photo, "--for", label)
	if keys := a.photosSent(); len(keys) != 4 || slices.Index(keys, keys[3]) != 2 {
		t.Fatalf("want the key of the lost copy sent again, sent %v", keys)
	}
}
