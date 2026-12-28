package journal

// The journal decides, before any byte is sent, which Idempotency-Key a file gets, or that
// signing it again would be billed and needs --new-key. It mirrors the API's key rules
// (the API's published Idempotency-Key rules, https://sign.lensproof.app/docs/limits):
//   - a key binds at its first admitted request and lives 24 hours from then;
//   - a billed key has one free replay; after that the API answers idempotency_key_used;
//   - a refusal before admission (401, 403, 402, 429, a bad header) never touches the key;
//   - starter workspaces ignore the key, so every admitted request uses a starter signature.
//
// Ways the journal can cost a user money:
//   - It mints a new key for a file that already has one, so a lost download is billed twice.
//   - It reuses a key after the API's 24-hour window, so a "rerun" is silently billed again.
//   - It drops a key after a refusal that never reached admission, losing a paid replay.
//   - Two concurrent runs of one file mint two keys, and the API bills both.
//   - A delivered starter file is signed again without the caller asking.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)

type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

func open(t *testing.T) (*Journal, *clock, string) {
	t.Helper()
	c := &clock{now: t0}
	dir := filepath.Join(t.TempDir(), "state")
	j, err := Open(dir, c.Now)
	if err != nil {
		t.Fatal(err)
	}
	return j, c, dir
}

func TestTransitions(t *testing.T) {
	type step struct {
		after   time.Duration // clock advance before this step
		do      string        // acquire, acquireNew, acquireChosen, chooseLast, chooseOld, delivered, deliveredStarter, deliveredCopy, refusedBeforeAdmission, ambiguous
		want    string        // for acquire: "mint", "reuse", "needsNewKey", and "chosen" for a key that the user gives
		sameKey bool          // for reuse: same key as the previous acquire
		old     bool          // of the key that acquireNew or acquireChosen replaced
	}
	cases := []struct {
		name  string
		steps []step
	}{
		{"first sign mints", []step{{do: "acquire", want: "mint"}}},
		{"lost answer, rerun reuses", []step{{do: "acquire", want: "mint"}, {do: "ambiguous"}, {after: time.Hour, do: "acquire", want: "reuse", sameKey: true}}},
		{"delivered, rerun within the window reuses for the free replay", []step{{do: "acquire", want: "mint"}, {do: "delivered"}, {after: 2 * time.Hour, do: "acquire", want: "reuse", sameKey: true}}},
		{"delivered, rerun past the window needs --new-key", []step{{do: "acquire", want: "mint"}, {do: "delivered"}, {after: 23 * time.Hour, do: "acquire", want: "needsNewKey"}}},
		{"delivered next day needs --new-key", []step{{do: "acquire", want: "mint"}, {do: "delivered"}, {after: 30 * time.Hour, do: "acquire", want: "needsNewKey"}}},
		{"ambiguous attempt past the window needs --new-key", []step{{do: "acquire", want: "mint"}, {do: "ambiguous"}, {after: 23 * time.Hour, do: "acquire", want: "needsNewKey"}}},
		{"the window counts from the first exposed send, not the latest", []step{{do: "acquire", want: "mint"}, {do: "ambiguous"}, {after: 12 * time.Hour, do: "acquire", want: "reuse", sameKey: true}, {do: "ambiguous"}, {after: 11 * time.Hour, do: "acquire", want: "needsNewKey"}}},
		{"a crash mid-send counts as exposed", []step{{do: "acquire", want: "mint"}, {after: 23 * time.Hour, do: "acquire", want: "needsNewKey"}}},
		{"refused before admission keeps the key", []step{{do: "acquire", want: "mint"}, {do: "ambiguous"}, {do: "acquire", want: "reuse", sameKey: true}, {do: "refusedBeforeAdmission"}, {do: "acquire", want: "reuse", sameKey: true}}},
		{"never admitted, past the window, still reuses", []step{{do: "acquire", want: "mint"}, {do: "refusedBeforeAdmission"}, {after: 48 * time.Hour, do: "acquire", want: "reuse", sameKey: true}}},
		{"delivered starter file needs --new-key at once", []step{{do: "acquire", want: "mint"}, {do: "deliveredStarter"}, {after: time.Minute, do: "acquire", want: "needsNewKey"}}},
		{"--new-key replaces a delivered entry", []step{{do: "acquire", want: "mint"}, {do: "delivered"}, {after: 30 * time.Hour, do: "acquireNew", want: "mint"}, {do: "acquire", want: "reuse", sameKey: true}}},
		{"a delivered copy needs --new-copy at once", []step{{do: "acquire", want: "mint"}, {do: "deliveredCopy"}, {after: time.Minute, do: "acquire", want: "needsNewKey"}}},
		{"--new-copy replaces a delivered copy", []step{{do: "acquire", want: "mint"}, {do: "deliveredCopy"}, {do: "acquireNew", want: "mint"}, {do: "acquire", want: "reuse", sameKey: true}}},
		{"a refusal of a replaced key keeps the new key's send", []step{{do: "acquire", want: "mint"}, {do: "acquireNew", want: "mint"}, {do: "refusedBeforeAdmission", old: true}, {do: "ambiguous"}, {after: 23 * time.Hour, do: "acquire", want: "needsNewKey"}}},
		{"a delivery of a replaced key does not deliver the new one", []step{{do: "acquire", want: "mint"}, {do: "acquireNew", want: "mint"}, {do: "deliveredCopy", old: true}, {do: "ambiguous"}, {after: time.Hour, do: "acquire", want: "reuse", sameKey: true}}},
		{"a copy's lost answer reuses its key", []step{{do: "acquire", want: "mint"}, {do: "ambiguous"}, {after: time.Hour, do: "acquire", want: "reuse", sameKey: true}}},
		{"a refused --new-key brings the lost send back", []step{{do: "acquire", want: "mint"}, {do: "ambiguous"}, {do: "acquireNew", want: "mint"}, {do: "refusedBeforeAdmission"}, {do: "acquire", want: "reuse", sameKey: true, old: true}}},
		{"a refused --new-key brings the delivered file back", []step{{do: "acquire", want: "mint"}, {do: "delivered"}, {do: "acquireNew", want: "mint"}, {do: "refusedBeforeAdmission"}, {after: 23 * time.Hour, do: "acquire", want: "needsNewKey"}}},
		{"a delivered chosen key is not sent unasked, as it can be older than lps knows", []step{{do: "acquireChosen", want: "chosen"}, {do: "delivered"}, {after: time.Hour, do: "acquire", want: "needsNewKey"}}},
		{"nor is a lost one", []step{{do: "acquireChosen", want: "chosen"}, {do: "ambiguous"}, {after: time.Hour, do: "acquire", want: "needsNewKey"}}},
		{"a refused chosen key is not this file's key", []step{{do: "acquireChosen", want: "chosen"}, {do: "refusedBeforeAdmission"}, {after: time.Hour, do: "acquire", want: "mint"}}},
		{"a delivered older key counts again", []step{{do: "acquire", want: "mint"}, {do: "ambiguous"}, {do: "acquireNew", want: "mint"}, {do: "delivered"}, {do: "chooseOld", want: "chosen"}, {do: "delivered"}, {do: "acquire", want: "reuse", sameKey: true}}},
		{"a refused older key does not", []step{{do: "acquire", want: "mint"}, {do: "ambiguous"}, {do: "acquireNew", want: "mint"}, {do: "delivered"}, {do: "chooseOld", want: "chosen"}, {do: "refusedBeforeAdmission"}, {do: "acquire", want: "reuse", sameKey: true, old: true}}},
		{"nor one whose run was killed beside a delivered file", []step{{do: "acquire", want: "mint"}, {do: "ambiguous"}, {do: "acquireNew", want: "mint"}, {do: "delivered"}, {do: "chooseOld", want: "chosen"}, {do: "acquire", want: "reuse", sameKey: true, old: true}}},
		{"beside a lost one, that is a question", []step{{do: "acquire", want: "mint"}, {do: "ambiguous"}, {do: "acquireNew", want: "mint"}, {do: "ambiguous"}, {do: "chooseOld", want: "chosen"}, {do: "acquire", want: "needsNewKey"}}},
		{"and it is one after each of the two was chosen", []step{{do: "acquire", want: "mint"}, {do: "ambiguous"}, {do: "acquireNew", want: "mint"}, {do: "ambiguous"}, {do: "chooseOld", want: "chosen"}, {do: "ambiguous"}, {do: "chooseOld", want: "chosen"}, {do: "ambiguous"}, {do: "chooseOld", want: "chosen"}, {do: "acquire", want: "needsNewKey"}}},
		{"a refused one is no question", []step{{do: "acquire", want: "mint"}, {do: "ambiguous"}, {do: "acquireNew", want: "mint"}, {do: "ambiguous"}, {do: "chooseOld", want: "chosen"}, {do: "refusedBeforeAdmission"}, {do: "acquire", want: "reuse", sameKey: true, old: true}}},
		{"a refusal does not undo the killed send before it", []step{{do: "acquire", want: "mint"}, {do: "ambiguous"}, {do: "acquireNew", want: "mint"}, {do: "ambiguous"}, {do: "chooseOld", want: "chosen"}, {do: "chooseLast", want: "chosen"}, {do: "refusedBeforeAdmission"}, {do: "acquire", want: "needsNewKey"}}},
		{"--new-key during the send of a chosen key counts after it", []step{{do: "acquire", want: "mint"}, {do: "ambiguous"}, {do: "acquireNew", want: "mint"}, {do: "ambiguous"}, {do: "chooseOld", want: "chosen"}, {do: "acquireNew", want: "mint"}, {do: "ambiguous"}, {do: "ambiguous", old: true}, {do: "acquire", want: "reuse", sameKey: true}}},
		{"a chosen key keeps the age of a send that was killed", []step{{do: "acquire", want: "mint"}, {after: 20 * time.Hour, do: "chooseLast", want: "chosen"}, {do: "delivered"}, {after: 3 * time.Hour, do: "acquire", want: "needsNewKey"}}},
		{"a chosen key takes the place of one that was never sent", []step{{do: "acquire", want: "mint"}, {do: "refusedBeforeAdmission"}, {do: "acquireChosen", want: "chosen"}, {do: "ambiguous"}, {after: 23 * time.Hour, do: "acquire", want: "needsNewKey"}}},
		{"a refused chosen key brings the lost send back", []step{{do: "acquire", want: "mint"}, {do: "ambiguous"}, {do: "acquireChosen", want: "chosen"}, {do: "refusedBeforeAdmission"}, {do: "acquire", want: "reuse", sameKey: true, old: true}}},
		{"nor does the key before a lost chosen one count", []step{{do: "acquire", want: "mint"}, {do: "ambiguous"}, {do: "acquireChosen", want: "chosen"}, {do: "ambiguous"}, {do: "acquire", want: "needsNewKey"}}},
		{"a clock that was set back does not make a key fresh", []step{{do: "acquire", want: "mint"}, {do: "ambiguous"}, {after: -72 * time.Hour, do: "acquire", want: "needsNewKey"}}},
		{"a clock that is a little behind does", []step{{do: "acquire", want: "mint"}, {do: "ambiguous"}, {after: -time.Minute, do: "acquire", want: "reuse", sameKey: true}}},
		{"entries older than the prune age are gone", []step{{do: "acquire", want: "mint"}, {do: "delivered"}, {after: PruneAfter + time.Hour, do: "reopen"}, {do: "acquire", want: "mint"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			j, c, dir := open(t)
			last, replaced := "", ""
			for i, s := range tc.steps {
				c.now = c.now.Add(s.after)
				key := last
				if s.old {
					key = replaced
				}
				switch s.do {
				case "acquire", "acquireNew", "acquireChosen", "chooseLast", "chooseOld":
					acquire := func() (Lease, error) { return j.Acquire(context.Background(), "file1", s.do == "acquireNew") }
					choose := map[string]string{"acquireChosen": "job-42", "chooseLast": last, "chooseOld": replaced}[s.do]
					if choose != "" {
						acquire = func() (Lease, error) { return Lease{Key: choose}, j.Sending(context.Background(), "file1", choose) }
					}
					lease, err := acquire()
					var nk *NeedsNewKeyError
					got := "mint"
					switch {
					case errors.As(err, &nk):
						got = "needsNewKey"
					case err != nil:
						t.Fatalf("step %d: %v", i, err)
					case lease.Reused:
						got = "reuse"
					case choose != "":
						got = "chosen"
					}
					if got != s.want {
						t.Fatalf("step %d: got %s, want %s", i, got, s.want)
					}
					if got == "reuse" && s.sameKey && lease.Key != key {
						t.Fatalf("step %d: reused key %q, want %q", i, lease.Key, key)
					}
					if got == "mint" && lease.Key == last {
						t.Fatalf("step %d: minted the previous key again", i)
					}
					if got != "needsNewKey" {
						replaced, last = last, lease.Key
					}
				case "delivered", "deliveredStarter":
					if err := j.Delivered("file1", key, "/out.jpg", s.do == "deliveredStarter"); err != nil {
						t.Fatal(err)
					}
				case "deliveredCopy":
					if err := j.DeliveredCopy("file1", key, "c1", "/copy.jpg", false); err != nil {
						t.Fatal(err)
					}
				case "refusedBeforeAdmission", "ambiguous":
					if err := j.Outcome("file1", key, s.do == "ambiguous"); err != nil {
						t.Fatal(err)
					}
				case "reopen":
					var err error
					if j, err = Open(dir, c.Now); err != nil {
						t.Fatal(err)
					}
				}
			}
		})
	}
}

// The API counts the day of a key from its first send, whatever lps has done since. Without that time a key that
// newer ones have pushed out of the entry looks unused, and is billed again.
func TestFirstSentOutlivesTheEntrysKeys(t *testing.T) {
	for name, more := range map[string]func(j *Journal, second string){
		"pushed out":              func(*Journal, string) {},
		"and one more key":        func(j *Journal, _ string) { newKey(t, j, true) },
		"and a refused key":       func(j *Journal, _ string) { newKey(t, j, false) },
		"and another chosen key":  func(j *Journal, _ string) { choose(t, j, "job-42", true) },
		"and the last one chosen": func(j *Journal, second string) { newKey(t, j, false); choose(t, j, second, true) },
		"and itself refused":      func(j *Journal, _ string) { choose(t, j, "first", false) },
	} {
		for _, killed := range []bool{false, true} {
			j, c, dir := open(t)
			raw := `{"idempotencyKey":"first","exposedAt":"2026-12-15T10:00:00Z","touchedAt":"2026-12-15T10:00:00Z"}`
			if killed {
				raw = strings.Replace(raw, "exposedAt", "pendingAt", 1)
			}
			if err := os.WriteFile(filepath.Join(dir, "f.json"), []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
			c.now = c.now.Add(time.Hour)
			newKey(t, j, true)
			second := newKey(t, j, true)
			more(j, second)
			if at := j.FirstSent("f", "first"); !at.Equal(t0) {
				t.Errorf("%s, killed %v: first sent %v, want %v", name, killed, at, t0)
			}
		}
	}
	if m := merge(entry{Key: "a", ExposedAt: t0}, entry{Key: "b", ExposedAt: t0, Gone: []goneKey{{Key: "first", ExposedAt: t0}}}); len(m.Gone) != 1 {
		t.Errorf("the move of the folder lost it: %+v", m)
	}
}

// The API refuses a key from elsewhere, and the plain run after it makes a new one. The older keys keep their age.
func TestFirstSentOutlivesARefusedKeyFromElsewhere(t *testing.T) {
	j, c, dir := open(t)
	raw := `{"idempotencyKey":"job-42","touchedAt":"2026-12-15T10:00:00Z","ageUnknown":true,"gone":[{"idempotencyKey":"first","exposedAt":"2026-12-15T10:00:00Z"}]}`
	if err := os.WriteFile(filepath.Join(dir, "f.json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	c.now = c.now.Add(time.Hour)
	if l, err := j.Acquire(t.Context(), "f", false); err != nil || l.Key == "job-42" {
		t.Fatalf("%+v %v, want a new key", l, err)
	}
	if at := j.FirstSent("f", "first"); !at.Equal(t0) {
		t.Errorf("first sent %v, want %v", at, t0)
	}
}

// A run died while it sent a key that the user chose. What that leaves open is about the key that counted then:
// a later choice of the same key counts as any other, and a refusal of it settles nothing about the first.
func TestAKeyThatIsChosenAgainAfterARunDied(t *testing.T) {
	for _, died := range []bool{false, true} {
		j, _, _ := open(t)
		first := newKey(t, j, true)
		if err := j.Sending(t.Context(), "f", first); err != nil {
			t.Fatal(err)
		}
		if !died {
			ends(t, j, first, true)
		}
		newKey(t, j, true)
		choose(t, j, first, true)
		if l, err := j.Acquire(t.Context(), "f", false); err != nil || l.Key != first {
			t.Errorf("died %v: the next run gets %+v %v, want the key that was chosen last", died, l, err)
		}
	}
	j, _, _ := open(t)
	lost, err := j.Acquire(t.Context(), "f", false)
	if err != nil {
		t.Fatal(err)
	}
	j.Outcome("f", lost.Key, true)
	if err := j.Sending(t.Context(), "f", "job-42"); err != nil { // and the run dies
		t.Fatal(err)
	}
	l, err := j.Acquire(t.Context(), "f", true) // sent while the next one ends
	if err != nil {
		t.Fatal(err)
	}
	choose(t, j, "job-42", false)
	ends(t, j, l.Key, false)
	var nk *NeedsNewKeyError
	if l, err := j.Acquire(t.Context(), "f", false); !errors.As(err, &nk) || !nk.TwoKeys {
		t.Errorf("%+v %v, want the question about the two that may be billed", l, err)
	}
}

// A key is chosen while a run with --new-key is on its way, and the API then refuses the new key. The choice still
// came after every older key: its answer makes it the one that counts, and without an answer it is a question. It
// stays one when the key is chosen again and refused, because the run that died may have been billed.
func TestAChoiceOutlivesTheKeyThatItWasChosenOver(t *testing.T) {
	for _, choice := range []string{"answered", "died", "died, then refused"} {
		j, _, _ := open(t)
		var keys []string
		for _, more := range []bool{false, true, true} {
			l, err := j.Acquire(t.Context(), "f", more)
			if err != nil {
				t.Fatal(err)
			}
			if keys = append(keys, l.Key); len(keys) < 3 {
				j.Outcome("f", l.Key, true)
			}
		}
		send := func() {
			if err := j.Sending(t.Context(), "f", keys[0]); err != nil {
				t.Fatal(err)
			}
		}
		send()
		if choice == "died, then refused" {
			send()
			j.Outcome("f", keys[0], false)
		}
		j.Outcome("f", keys[2], false)
		answered := choice == "answered"
		if answered {
			j.Outcome("f", keys[0], true)
		}
		l, err := j.Acquire(t.Context(), "f", false)
		var nk *NeedsNewKeyError
		if asks := errors.As(err, &nk) && nk.TwoKeys; asks == answered || answered && l.Key != keys[0] {
			t.Errorf("the choice %s: %+v %v, and the keys were %v", choice, l, err, keys)
		}
	}
}

// A choice that got its answer leaves no question behind, also when a run had died in it before. Going back to the
// first key is then a choice as any other.
func TestAnAnsweredChoiceLeavesNoQuestion(t *testing.T) {
	for _, died := range []bool{false, true} {
		j, _, _ := open(t)
		first, err := j.Acquire(t.Context(), "f", false)
		if err != nil {
			t.Fatal(err)
		}
		j.Outcome("f", first.Key, true)
		if died {
			if err := j.Sending(t.Context(), "f", "job-42"); err != nil {
				t.Fatal(err)
			}
		}
		for _, key := range []string{"job-42", first.Key} {
			if err := j.Sending(t.Context(), "f", key); err != nil {
				t.Fatal(err)
			}
			j.Outcome("f", key, true)
		}
		if l, err := j.Acquire(t.Context(), "f", false); err != nil || l.Key != first.Key {
			t.Errorf("died %v: %+v %v, want the key that was chosen last", died, l, err)
		}
	}
}

// The key that it was chosen over is refused while it is sent, so it is alone in the entry when its answer comes.
func TestFirstSentOutlivesAChoiceThatIsAlone(t *testing.T) {
	j, _, dir := open(t)
	raw := `{"idempotencyKey":"job-42","pendingAt":"2026-12-15T10:00:00Z","touchedAt":"2026-12-15T10:00:00Z","chosenOver":"refused","gone":[{"idempotencyKey":"first","exposedAt":"2026-12-15T10:00:00Z"}]}`
	if err := os.WriteFile(filepath.Join(dir, "f.json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	j.Outcome("f", "job-42", true)
	if at := j.FirstSent("f", "first"); !at.Equal(t0) {
		t.Errorf("first sent %v, want %v", at, t0)
	}
}

func newKey(t *testing.T, j *Journal, admitted bool) string {
	t.Helper()
	l, err := j.Acquire(t.Context(), "f", true)
	if err != nil {
		t.Fatal(err)
	}
	ends(t, j, l.Key, admitted)
	return l.Key
}

func choose(t *testing.T, j *Journal, key string, admitted bool) {
	t.Helper()
	if err := j.Sending(t.Context(), "f", key); err != nil {
		t.Fatal(err)
	}
	ends(t, j, key, admitted)
}

func ends(t *testing.T, j *Journal, key string, admitted bool) {
	t.Helper()
	end := func() error { return j.Outcome("f", key, false) }
	if admitted {
		end = func() error { return j.Delivered("f", key, "/out.jpg", false) }
	}
	if err := end(); err != nil {
		t.Fatal(err)
	}
}

// The user answered for the older keys with --new-key. A refused send of one of them asks nothing new.
func TestARefusedDroppedKeyIsNoQuestion(t *testing.T) {
	j, _, _ := open(t)
	first := newKey(t, j, true)
	newKey(t, j, true)
	l, _ := j.Acquire(t.Context(), "f", true)
	j.Outcome("f", l.Key, true)
	choose(t, j, first, false)
	if again, err := j.Acquire(t.Context(), "f", false); err != nil || again.Key != l.Key {
		t.Errorf("%v, %v, want the last key %s", again.Key, err, l.Key)
	}
}

func TestNeedsNewKeySaysWhatHappened(t *testing.T) {
	j, c, _ := open(t)
	lease, _ := j.Acquire(context.Background(), "f", false)
	j.Delivered("f", lease.Key, "/tmp/out.jpg", false)
	c.now = c.now.Add(25 * time.Hour)
	_, err := j.Acquire(context.Background(), "f", false)
	var nk *NeedsNewKeyError
	if !errors.As(err, &nk) || !nk.Delivered || nk.Output != "/tmp/out.jpg" || !nk.FirstSentAt.Equal(t0) {
		t.Fatalf("err = %#v", err)
	}
}

func TestConcurrentAcquireSharesOneKey(t *testing.T) {
	for trial := 0; trial < 20; trial++ {
		dir := filepath.Join(t.TempDir(), "state")
		now := func() time.Time { return t0 }
		var wg sync.WaitGroup
		keys := make([]string, 8)
		for i := range keys {
			wg.Add(1)
			go func() {
				defer wg.Done()
				j, err := Open(dir, now)
				if err != nil {
					t.Error(err)
					return
				}
				lease, err := j.Acquire(context.Background(), "same", false)
				if err != nil {
					t.Error(err)
					return
				}
				keys[i] = lease.Key
			}()
		}
		wg.Wait()
		for _, k := range keys {
			if k != keys[0] {
				t.Fatalf("trial %d: concurrent runs got different keys %v", trial, keys)
			}
		}
	}
}

func TestDoesNotLoosenAnExistingDirectory(t *testing.T) {
	dir := t.TempDir()
	os.Chmod(dir, 0o755)
	if _, err := Open(dir, time.Now); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o755 {
		t.Fatalf("existing dir mode changed to %v", fi.Mode().Perm())
	}
}

func TestNewDirectoryAndEntriesArePrivate(t *testing.T) {
	j, _, dir := open(t)
	j.Acquire(context.Background(), "f", false)
	if di, _ := os.Stat(dir); di.Mode().Perm() != 0o700 {
		t.Errorf("dir mode %v, want 0700", di.Mode().Perm())
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 {
		t.Fatalf("want the entry and the lock, got %v", entries)
	}
	for _, e := range entries {
		if fi, _ := e.Info(); fi.Mode().Perm() != 0o600 {
			t.Errorf("%s mode %v, want 0600", e.Name(), fi.Mode().Perm())
		}
	}
}

func TestCorruptEntryIsTreatedAsMaybeBilled(t *testing.T) {
	// A corrupt entry may hide a key that was billed. Minting silently could bill twice, so
	// the caller must choose --new-key.
	j, _, dir := open(t)
	j.Acquire(context.Background(), "f", false)
	os.WriteFile(filepath.Join(dir, "f.json"), []byte("{not json"), 0o600)
	var nk *NeedsNewKeyError
	if _, err := j.Acquire(context.Background(), "f", false); !errors.As(err, &nk) {
		t.Fatalf("err = %v, want NeedsNewKeyError", err)
	}
	if _, err := j.Acquire(context.Background(), "f", true); err != nil {
		t.Fatalf("--new-key over a corrupt entry: %v", err)
	}
}

func TestRejectsIDThatEscapesDir(t *testing.T) {
	j, _, _ := open(t)
	if _, err := j.Acquire(context.Background(), "../x", false); err == nil {
		t.Fatal("id with a path separator accepted")
	}
}

func TestIDDependsOnOriginAndBytes(t *testing.T) {
	a := ID("https://a", []byte("x"))
	if a == ID("https://b", []byte("x")) || a == ID("https://a", []byte("y")) || a != ID("https://a", []byte("x")) {
		t.Fatal("ID must change with origin and bytes and nothing else")
	}
}

func TestSharedStateFolderIsRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows folders have no group or other write bits")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir, time.Now); err == nil {
		t.Fatal("a world-writable state folder was accepted")
	}
}

func TestStateFolderOwnedByAnotherUserIsRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no POSIX owner uid")
	}
	if os.Geteuid() == 0 {
		t.Skip("root owns the system folders")
	}
	// /usr is root's and only root can write it, so its mode alone would pass.
	if _, err := Open("/usr", time.Now); err == nil || !strings.Contains(err.Error(), "belongs to another user") {
		t.Fatalf("Open(/usr) = %v, want owner error", err)
	}
}

func TestSymlinkStateFolderIsRefused(t *testing.T) {
	real := filepath.Join(t.TempDir(), "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(link, time.Now); err == nil {
		t.Fatal("a symlink state folder was accepted")
	}
}

func TestApprovedMarkerNeverWritesThroughASymlink(t *testing.T) {
	dir := t.TempDir()
	j, err := Open(dir, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(t.TempDir(), "victim")
	os.WriteFile(victim, []byte("keep me"), 0o600)
	id := ID("https://example.test", []byte("workspace:k"))
	if err := os.Symlink(victim, filepath.Join(dir, id+".approved")); err != nil {
		t.Fatal(err)
	}
	if j.Approved(id) {
		t.Fatal("a symlink counted as an approved marker")
	}
	if err := j.MarkApproved(id); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(victim); string(b) != "keep me" {
		t.Fatalf("victim changed: %q", b)
	}
	if !j.Approved(id) {
		t.Fatal("marker not readable after MarkApproved")
	}
}

func TestPruneRemovesOldMarkersAndCorruptEntries(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	j, err := Open(dir, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	id := ID("https://example.test", []byte("workspace:k"))
	if err := j.MarkApproved(id); err != nil {
		t.Fatal(err)
	}
	corrupt := filepath.Join(dir, ID("https://example.test", []byte("x"))+".json")
	os.WriteFile(corrupt, []byte("{not json"), 0o600)
	old := now.Add(-PruneAfter - time.Hour)
	os.Chtimes(corrupt, old, old)
	later := now.Add(PruneAfter + time.Hour)
	if _, err := Open(dir, func() time.Time { return later }); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{corrupt, filepath.Join(dir, id+".approved")} {
		if _, err := os.Lstat(p); err == nil {
			t.Errorf("%s survived the prune", filepath.Base(p))
		}
	}
}
