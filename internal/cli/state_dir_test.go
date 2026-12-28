package cli

// The entries that keep a lost signature or copy from being billed twice were in the user cache
// folder, and cleaner apps empty that. Ways the folder can fail a user:
//   - It is in a cache folder again.
//   - After an update lps does not find the entry of a send that was lost, and is billed again.
//   - The entries cannot be moved, and lps sends anyway, or says to do what is billed again.
//   - lps waits for another run longer than --timeout.
//   - The --timeout runs out before anything is sent, and the file counts as sent.
//   - LPS_STATE_DIR is set, and lps still touches the default folders.
//   - An earlier lps and this one both lost an answer for a file, and the next run bills it again
//     without asking, or asks and does not say how to get the file for free.

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/lensproof/lps-cli/internal/journal"
)

func TestStateDir(t *testing.T) {
	for _, c := range []struct {
		goos, want, was string
		vars            map[string]string
	}{
		{"darwin", "/h/Library/Application Support/lps/state", "/h/Library/Caches/lens-proof-sign/idempotency", map[string]string{"HOME": "/h", "XDG_STATE_HOME": "/x", "XDG_CACHE_HOME": "/c"}},
		{"linux", "/x/lps", "/c/lens-proof-sign/idempotency", map[string]string{"HOME": "/h", "XDG_STATE_HOME": "/x", "XDG_CACHE_HOME": "/c"}},
		{"linux", "/h/.local/state/lps", "/h/.cache/lens-proof-sign/idempotency", map[string]string{"HOME": "/h", "XDG_STATE_HOME": "relative"}},
		{"linux", "/d", "", map[string]string{"HOME": "/h", "LPS_STATE_DIR": "/d"}},
		{"linux", "", "", map[string]string{"HOME": "/h", "LPS_STATE_DIR": "relative"}},
		{"linux", "", "", map[string]string{}},
	} {
		got, was, err := stateDir(c.goos, func(k string) string { return c.vars[k] })
		if got != c.want || was != c.was || (c.want == "") != (err != nil) {
			t.Errorf("%s %v: %q %q %v", c.goos, c.vars, got, was, err)
		}
	}
}

// updated is a harness with the default folders, where an earlier lps lost the answer for a photo.
func updated(t *testing.T, replies ...reply) (h *harness, a *fakeAPI, photo, was, key string) {
	t.Helper()
	a = newAPI(t, append(lostAnswer(), replies...)...)
	h = newHarness(t, a)
	home := t.TempDir()
	h.vars["HOME"] = home
	was = filepath.Join(home, ".cache", "lens-proof-sign", "idempotency")
	if runtime.GOOS == "darwin" {
		was = filepath.Join(home, "Library", "Caches", "lens-proof-sign", "idempotency")
	}
	h.vars["LPS_STATE_DIR"] = was
	photo = h.file("a.jpg", jpeg)
	if code := h.run("sign", photo, "--json"); code != exitTryLater {
		t.Fatalf("exit %d %s", code, h.stdout.String())
	}
	delete(h.vars, "LPS_STATE_DIR")
	return h, a, photo, was, a.requests()[0].header.Get("Idempotency-Key")
}

func TestAnUpdateKeepsTheKeyOfALostAnswer(t *testing.T) {
	h, a, photo, was, key := updated(t, reply{body: signedJPEG}) // the "approved" answer is remembered too
	if code := h.run("sign", photo, "--json"); code != exitOK {
		t.Fatalf("exit %d %s", code, h.stdout.String())
	}
	sent := a.requests()
	if got := sent[len(sent)-1].header.Get("Idempotency-Key"); got != key {
		t.Errorf("sent key %q, and the lost one was %q", got, key)
	}
	if _, err := os.Stat(was); !os.IsNotExist(err) {
		t.Errorf("the old folder: %v", err)
	}
}

func TestAFileSentByTwoVersionsIsAskedAbout(t *testing.T) {
	h, a, photo, _, older := updated(t, append(lostAnswer()[2:], reply{body: signedJPEG})...)
	// This lps had begun before the entry of the earlier one was there to be moved.
	home := h.vars["HOME"]
	h.vars["LPS_STATE_DIR"] = filepath.Join(home, ".local", "state", "lps")
	if runtime.GOOS == "darwin" {
		h.vars["LPS_STATE_DIR"] = filepath.Join(home, "Library", "Application Support", "lps", "state")
	}
	h.now = h.now.Add(time.Second)
	if code := h.run("sign", photo, "--json"); code != exitTryLater {
		t.Fatalf("exit %d %s", code, h.stdout.String())
	}
	delete(h.vars, "LPS_STATE_DIR")
	keys := signKeys(a)
	newer := keys[len(keys)-1]
	if newer == older {
		t.Fatal("want two keys")
	}
	code := h.run("sign", photo, "--json")
	if got := signKeys(a); code != exitNeedsNewKey || errCode(h.json()) != "needs_new_key" || len(got) != len(keys) {
		t.Fatalf("exit %d, %d sends %s", code, len(got)-len(keys), h.stdout.String())
	}
	message, hint := failureOf(h.json())
	if !strings.Contains(message, "more than one Idempotency-Key") || !strings.Contains(message, "Nothing was sent") {
		t.Errorf("message = %q", message)
	}
	for _, want := range []string{newer + ", " + older, "--idempotency-key", "--new-key", "lps usage"} {
		if !strings.Contains(hint, want) {
			t.Errorf("the hint does not have %q: %q", want, hint)
		}
	}
	if code := h.run("sign", photo, "--json", "--idempotency-key", older); code != exitOK {
		t.Fatalf("exit %d %s", code, h.stdout.String())
	}
	if got := signKeys(a); got[len(got)-1] != older {
		t.Errorf("sent key %q, want %q", got[len(got)-1], older)
	}
	// A day later no key is free any more.
	h.now = h.now.Add(24 * time.Hour)
	if code := h.run("sign", photo, "--json"); code != exitNeedsNewKey {
		t.Fatalf("exit %d %s", code, h.stdout.String())
	}
	if _, hint := failureOf(h.json()); strings.Contains(hint, "--idempotency-key") || !strings.Contains(hint, "--new-key") {
		t.Errorf("hint = %q", hint)
	}
}

// The older key was delivered, and its file can be gone by now.
func TestALostSendBesideASignedFileOffersItsFreeReplay(t *testing.T) {
	a := newAPI(t)
	h := newHarness(t, a)
	photo := h.file("a.jpg", jpeg)
	at := h.now.UTC().Format("2006-01-02T15:04:05Z")
	sent := func(key, more string) string {
		return `"idempotencyKey":"` + key + `","exposedAt":"` + at + `","touchedAt":"` + at + `"` + more
	}
	entry := `{` + sent("newer", `,"others":[{`+sent("older", `,"deliveredAt":"`+at+`","output":"/gone.jpg"`)+`}]`) + `}`
	if err := os.MkdirAll(h.state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.state, journal.ID(a.srv.URL, jpeg)+".json"), []byte(entry), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := h.run("sign", photo, "--json"); code != exitNeedsNewKey || len(signKeys(a)) != 0 {
		t.Fatalf("exit %d, %d sends %s", code, len(signKeys(a)), h.stdout.String())
	}
	message, hint := failureOf(h.json())
	if !strings.Contains(message, "/gone.jpg") || !strings.Contains(hint, "--idempotency-key older is a free replay") {
		t.Errorf("%q %q", message, hint)
	}
}

func TestAnUpdateThatCannotMoveTheKeysSendsNothing(t *testing.T) {
	h, a, photo, was, _ := updated(t)
	if err := os.Chmod(was, 0o777); err != nil {
		t.Fatal(err)
	}
	before := len(a.requests())
	if code := h.run("sign", photo, "--json"); code != exitUsage || errCode(h.json()) != "journal_unavailable" || len(a.requests()) != before {
		t.Fatalf("exit %d %v, %d requests", code, h.json(), len(a.requests())-before)
	}
	e := h.json()["error"].(map[string]any)
	if msg, _ := e["message"].(string); !strings.Contains(msg, was) {
		t.Errorf("message = %q", msg)
	}
	// Another state folder or key would get past this, and be billed.
	hint, _ := e["hint"].(string)
	if !strings.HasPrefix(hint, "Fix that folder") || strings.Contains(hint, "Set LPS_STATE_DIR") || strings.Contains(hint, "UUID") {
		t.Errorf("hint = %q", hint)
	}
}

// The move can take longer than --timeout. Nothing is sent then, so nothing may count as sent.
func TestATimeoutDuringTheMoveIsNotASend(t *testing.T) {
	h, a, _, was, _ := updated(t, reply{body: signedJPEG})
	photo, before := h.file("b.jpg", append(append([]byte(nil), jpeg...), 'b')), len(a.requests())
	if code := h.run("sign", photo, "--json", "--timeout", "1ns"); code != exitTryLater || errCode(h.json()) != "photo_busy" || len(a.requests()) != before {
		t.Fatalf("exit %d %v, %d requests", code, h.json(), len(a.requests())-before)
	}
	if _, err := os.Stat(was); !os.IsNotExist(err) {
		t.Fatalf("nothing was moved: %v", err)
	}
	if code := h.run("sign", photo, "--json"); code != exitOK || strings.Contains(notices(h.json()), "Reusing") {
		t.Errorf("exit %d %v", code, h.json())
	}
}

func TestSignDoesNotWaitLongerThanTheTimeoutForAnotherRun(t *testing.T) {
	h, a, photo, was, _ := updated(t)
	lock, err := os.OpenFile(filepath.Join(was, "copies.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	before, start := len(a.requests()), time.Now()
	time.AfterFunc(5*time.Second, func() { lock.Close() })
	if code := h.run("sign", photo, "--json", "--timeout", "200ms"); code != exitTryLater || errCode(h.json()) != "photo_busy" || len(a.requests()) != before || time.Since(start) > 4*time.Second {
		t.Fatalf("exit %d after %v %v, %d requests", code, time.Since(start), h.json(), len(a.requests())-before)
	}
}

// Nothing is sent once the --timeout has run out, so nothing may count as sent. A starter workspace
// would be asked for --new-key without need.
func TestATimeoutBeforeTheKeyIsTakenIsNotASend(t *testing.T) {
	for name, tc := range map[string]struct {
		timeout string
		held    bool
	}{
		"while another run holds the lock": {"200ms", true},
		"with the lock free":               {"1ns", false},
	} {
		t.Run(name, func(t *testing.T) {
			a := newAPI(t, reply{body: signedJPEG})
			h := newHarness(t, a)
			dir := t.TempDir()
			h.vars["LPS_STATE_DIR"] = dir
			photo := h.file("a.jpg", jpeg)
			if tc.held {
				lock, err := os.OpenFile(filepath.Join(dir, "copies.lock"), os.O_CREATE|os.O_RDWR, 0o600)
				if err != nil {
					t.Fatal(err)
				}
				defer lock.Close()
				if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
					t.Fatal(err)
				}
				time.AfterFunc(3*time.Second, func() { lock.Close() })
			}
			start := time.Now()
			if code := h.run("sign", photo, "--json", "--timeout", tc.timeout); code != exitTryLater || errCode(h.json()) != "photo_busy" || len(a.requests()) != 0 || time.Since(start) > 2*time.Second {
				t.Errorf("exit %d after %v %v, %d requests", code, time.Since(start), h.json(), len(a.requests()))
			}
			if made, _ := filepath.Glob(filepath.Join(dir, "*.json")); len(made) != 0 {
				t.Errorf("counts as sent: %v", made)
			}
		})
	}
}
