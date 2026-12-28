package journal

// Two entries for one file, or for one copy, become one entry: when a run moves the old folder while
// an lps before v0.7.0 is in use, and in FindCopy. The entry that gives way can know something that
// the other one does not. The failures this guards, each of which can bill a file again without asking:
//   - The entry that stays is of a send in flight. That send is refused, and nothing remembers the
//     other key, which was billed.
//   - Both have one key, and only the entry that gives way was billed. A refusal then says that the key
//     never was, and it is sent again when the API has forgotten it.
//   - Both have one key, and the later first send stays, so a key that is too old is sent.
//   - The send of the entry that gave way ends later, and that is not recorded.
//   - The newest send never arrived, and nothing says so. Its key is sent again and billed, also when
//     another key was.
// And two ways a fix can cost the user something: a key with a free replay gives way to one without,
// or a key that was given up with --new-key comes back.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// inBoth has an old lps send file f, and then this one while the old entry is not moved yet, with one
// key or two. Then a run moves the old entry.
func inBoth(t *testing.T, oneKey bool) (j *Journal, c *clock, was, there, here string) {
	t.Helper()
	j, c, dir := open(t)
	old, was := oldFolder(t, c)
	there = acquire(t, old, "f").Key
	c.now = c.now.Add(time.Second)
	if oneKey {
		// This lps had moved the entry before the old one wrote it again.
		e := entry{Key: there, PendingAt: c.now, TouchedAt: c.now}
		if err := write(filepath.Join(dir, "f.json"), e, false); err != nil {
			t.Fatal(err)
		}
		here = there
	} else {
		here = acquire(t, j, "f").Key
	}
	c.now = c.now.Add(time.Second)
	takeOver(t, j, was)
	return j, c, was, there, here
}

func outcome(t *testing.T, j *Journal, key string, maybeAdmitted bool) {
	t.Helper()
	if err := j.Outcome("f", key, maybeAdmitted); err != nil {
		t.Fatal(err)
	}
}

func asks(t *testing.T, j *Journal, id, key string) {
	t.Helper()
	l, err := j.Acquire(context.Background(), id, false)
	var nk *NeedsNewKeyError
	if !errors.As(err, &nk) || nk.Key != key {
		t.Errorf("got %+v %v, want a question about key %s", l, err, key)
	}
}

func TestARefusalAfterTheMoveLeavesTheKeyThatMayBeBilled(t *testing.T) {
	j, c, _, there, here := inBoth(t, false)
	outcome(t, j, here, false)
	if l := acquire(t, j, "f"); l.Key != there || !l.Exposed || !l.ExposedAt.Equal(t0) {
		t.Errorf("%+v, want key %s, first sent at %v", l, there, t0)
	}
	c.now = c.now.Add(TTL)
	asks(t, j, "f", there)
}

func TestARefusalAfterTheMoveDoesNotClearTheSameKey(t *testing.T) {
	j, c, _, key, _ := inBoth(t, true)
	outcome(t, j, key, false)
	if l := acquire(t, j, "f"); l.Key != key || !l.Exposed || !l.ExposedAt.Equal(t0) {
		t.Errorf("%+v, want it first sent at %v", l, t0)
	}
	c.now = c.now.Add(TTL)
	asks(t, j, "f", key)
}

// A power cut can bring back an entry that was moved, and an old lps can then send its key.
func TestTheFirstSendOfAKeyCountsAfterTheMove(t *testing.T) {
	j, c, _ := open(t)
	old, was := oldFolder(t, c)
	key := acquire(t, old, "f").Key
	if err := old.Outcome("f", key, false); err != nil {
		t.Fatal(err)
	}
	back, err := os.ReadFile(filepath.Join(was, "f.json"))
	if err != nil {
		t.Fatal(err)
	}
	takeOver(t, j, was)
	acquire(t, j, "f") // the first send that may be billed
	outcome(t, j, key, true)
	old, err = Open(was, c.Now)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(was, "f.json"), back, 0o600); err != nil {
		t.Fatal(err)
	}
	c.now = c.now.Add(20 * time.Hour)
	acquire(t, old, "f")
	takeOver(t, j, was)
	c.now = c.now.Add(4 * time.Hour)
	asks(t, j, "f", key)
}

func TestTheNewestKeyKeepsItsFreeReplayAfterTheMove(t *testing.T) {
	j, _, was, _, here := inBoth(t, false)
	if err := j.Delivered("f", here, "/out.jpg", false); err != nil {
		t.Fatal(err)
	}
	takeOver(t, j, was)
	if l := acquire(t, j, "f"); l.Key != here || !l.Exposed {
		t.Errorf("%+v, want key %s", l, here)
	}
}

// Nothing says whether the newest send arrived, so its key can be a new, billed request, and so can
// the other one.
func TestTwoKeysThatMayBeBilledAreAskedAbout(t *testing.T) {
	for what, end := range map[string]func(j *Journal, here string){
		"the run was killed":  func(*Journal, string) {},
		"the answer was lost": func(j *Journal, here string) { outcome(t, j, here, true) },
		"the lock was not free": func(j *Journal, here string) {
			unlock, err := j.lockCopies(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			j.wait = time.Millisecond
			if err := j.Outcome("f", here, false); err == nil {
				t.Fatal("a refusal was recorded without the lock")
			}
		},
	} {
		t.Run(what, func(t *testing.T) {
			j, _, _, there, here := inBoth(t, false)
			end(j, here)
			j.wait = 0
			for range 2 { // asking changes nothing
				l, err := j.Acquire(context.Background(), "f", false)
				var nk *NeedsNewKeyError
				if !errors.As(err, &nk) || nk.Key != here || !nk.TwoKeys || !slices.Equal(nk.Fresh, []string{here, there}) {
					t.Fatalf("got %+v %v, want a question about %s and %s", l, err, here, there)
				}
			}
			// The end of the send can still be recorded, and then one key is left.
			outcome(t, j, there, false)
			if l := acquire(t, j, "f"); l.Key != here {
				t.Errorf("%+v, want key %s", l, here)
			}
		})
	}
}

// A key that the API has forgotten is billed as new, so the question does not offer it.
func TestAKeyThatIsTooOldIsNotOfferedAsFree(t *testing.T) {
	j, c, _, _, here := inBoth(t, false)
	for _, step := range []struct {
		now   time.Time
		fresh []string
	}{{t0.Add(ReuseWindow), []string{here}}, {t0.Add(ReuseWindow + time.Second), nil}, {t0.Add(-72 * time.Hour), nil}} { // the last after the clock was set back
		c.now = step.now
		_, err := j.Acquire(context.Background(), "f", false)
		var nk *NeedsNewKeyError
		if !errors.As(err, &nk) || !nk.TwoKeys || !slices.Equal(nk.Fresh, step.fresh) {
			t.Errorf("%v: %+v, want these as free: %v", step.now, err, step.fresh)
		}
	}
}

// The older key was billed for certain, and its file is there.
func TestALostSendBesideADeliveredOneSaysWhereTheFileIs(t *testing.T) {
	j, _, _, there, _ := inBoth(t, false)
	if err := j.Delivered("f", there, "/out.jpg", false); err != nil {
		t.Fatal(err)
	}
	l, err := j.Acquire(context.Background(), "f", false)
	var nk *NeedsNewKeyError
	if !errors.As(err, &nk) || nk.Key != there || !nk.Delivered || nk.Output != "/out.jpg" || !slices.Equal(nk.Fresh, []string{there}) {
		t.Errorf("got %+v %v, want a question that names /out.jpg, and only %s as free", l, err, there)
	}
}

// Of three keys only the delivered one was billed for certain, so no other is offered as free.
func TestOnlyTheDeliveredKeyIsOfferedAsFree(t *testing.T) {
	j, _, dir := open(t)
	e := entry{Key: "newest", ExposedAt: t0, TouchedAt: t0, Others: []entry{
		{Key: "delivered", ExposedAt: t0.Add(-ReuseWindow), DeliveredAt: t0, Output: "/out.jpg", TouchedAt: t0},
		{Key: "lost", ExposedAt: t0, TouchedAt: t0},
	}}
	if err := write(filepath.Join(dir, "f.json"), e, false); err != nil {
		t.Fatal(err)
	}
	_, err := j.Acquire(context.Background(), "f", false)
	var nk *NeedsNewKeyError
	if !errors.As(err, &nk) || nk.Key != "delivered" || len(nk.Fresh) != 0 {
		t.Errorf("%+v, want a question about the delivered key, which is too old to be free", err)
	}
	// A starter workspace bills every request, so a key it delivered is not free either.
	e.Others[0].ExposedAt, e.Others[0].Starter = t0, true
	if err := write(filepath.Join(dir, "f.json"), e, true); err != nil {
		t.Fatal(err)
	}
	if _, err := j.Acquire(context.Background(), "f", false); !errors.As(err, &nk) || nk.Key != "delivered" || len(nk.Fresh) != 0 {
		t.Errorf("%+v, want no key offered as free", err)
	}
}

// A starter workspace ignores the key, so no key may be offered as free.
func TestAStarterWorkspaceIsNotOfferedAnotherKey(t *testing.T) {
	j, _, _, _, here := inBoth(t, false)
	if err := j.MarkStarter("f", here); err != nil {
		t.Fatal(err)
	}
	_, err := j.Acquire(context.Background(), "f", false)
	var nk *NeedsNewKeyError
	if !errors.As(err, &nk) || !nk.Starter || len(nk.Fresh) != 0 {
		t.Errorf("%+v, want the question for a starter workspace", err)
	}
}

// A new key answers the question about the two others, unless the API refuses it.
func TestANewKeyGivesUpEveryOtherOneOnceItIsSent(t *testing.T) {
	for _, sent := range []bool{true, false} {
		j, _, _, _, _ := inBoth(t, false)
		l, err := j.Acquire(context.Background(), "f", true)
		if err != nil {
			t.Fatal(err)
		}
		outcome(t, j, l.Key, sent)
		again, err := j.Acquire(context.Background(), "f", false)
		var nk *NeedsNewKeyError
		if sent && (err != nil || again.Key != l.Key) || !sent && (!errors.As(err, &nk) || !nk.TwoKeys) {
			t.Errorf("sent %v: %+v %v", sent, again, err)
		}
	}
}

// Both runs are still at work when their entries become one, and the one that gave way ends first.
func TestTheEndOfASendThatGaveWayIsRecorded(t *testing.T) {
	j, _, _, there, here := inBoth(t, false)
	outcome(t, j, there, false) // so neither key was billed
	outcome(t, j, here, false)
	if l := acquire(t, j, "f"); l.Key != here || l.Exposed {
		t.Errorf("refused: %+v, want key %s, never sent", l, here)
	}

	j, _, _, there, here = inBoth(t, false)
	if err := j.DeliveredCopy("f", there, "c1", "/copy.jpg", false); err != nil {
		t.Fatal(err)
	}
	outcome(t, j, here, false)
	asks(t, j, "f", there) // a copy that was delivered is not made again

	// With one key, the send that ended says so on the entry that gives way.
	for what, delivered := range map[string]func(old *Journal, key string) error{
		"a starter workspace pays for each request": func(old *Journal, key string) error { return old.Delivered("f", key, "/out.jpg", true) },
		"a copy that was delivered is not made again": func(old *Journal, key string) error {
			return old.DeliveredCopy("f", key, "c1", "/copy.jpg", false)
		},
	} {
		t.Run(what, func(t *testing.T) {
			j, c, dir := open(t)
			old, was := oldFolder(t, c)
			key := acquire(t, old, "f").Key
			if err := delivered(old, key); err != nil {
				t.Fatal(err)
			}
			c.now = c.now.Add(time.Second)
			if err := write(filepath.Join(dir, "f.json"), entry{Key: key, PendingAt: c.now, TouchedAt: c.now}, false); err != nil {
				t.Fatal(err)
			}
			takeOver(t, j, was)
			outcome(t, j, key, true)
			asks(t, j, "f", key)
		})
	}
}

// A move that was stopped before it removed the old entry reads it again.
func TestAnEntryThatIsMovedTwiceCountsOnce(t *testing.T) {
	j, c, _ := open(t)
	old, was := oldFolder(t, c)
	there := acquire(t, old, "f").Key
	raw, err := os.ReadFile(filepath.Join(was, "f.json"))
	if err != nil {
		t.Fatal(err)
	}
	c.now = c.now.Add(time.Second)
	here := acquire(t, j, "f").Key
	for range 2 {
		if err := errors.Join(os.MkdirAll(was, 0o700), os.WriteFile(filepath.Join(was, "f.json"+taken), raw, 0o600)); err != nil {
			t.Fatal(err)
		}
		takeOver(t, j, was)
	}
	outcome(t, j, here, false)
	if l := acquire(t, j, "f"); l.Key != there {
		t.Fatalf("%+v, want key %s", l, there)
	}
	outcome(t, j, there, false)
	if l := acquire(t, j, "f"); l.Key != there || !l.Exposed {
		t.Errorf("%+v, want key %s, which may be billed", l, there)
	}
}

// An old copy makes an entry with a name of its own, so the two entries meet in FindCopy.
func TestARefusedCopyLeavesTheKeyThatMayBeBilled(t *testing.T) {
	j, c, dir := open(t)
	old, was := oldFolder(t, c)
	_, there, err := acquireCopy(old, dana, false, false)
	if err != nil {
		t.Fatal(err)
	}
	c.now = c.now.Add(time.Second)
	id, here, err := acquireCopy(j, dana, false, false) // in flight
	if err != nil {
		t.Fatal(err)
	}
	takeOver(t, j, was)
	// Another run for this copy stops after it has found the entry.
	_, unlock, err := j.FindCopy(context.Background(), dana, func(string) bool { return false }, false)
	if err != nil {
		t.Fatal(err)
	}
	unlock()
	if names, _ := filepath.Glob(filepath.Join(dir, "*.json")); len(names) != 1 {
		t.Errorf("%d entries for one copy", len(names))
	}
	// Who a copy is for is sealed, also after the records have a new key.
	if _, err := j.Reseal(context.Background(), testKey("k1"), testKey("k2")); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(filepath.Join(dir, id+".json")); err != nil || strings.Contains(string(raw), "k1:") {
		t.Errorf("a name is still sealed to the old key: %s %v", raw, err)
	}
	if err := j.Outcome(id, here.Key, false); err != nil {
		t.Fatal(err)
	}
	if _, l, err := acquireCopy(j, dana.with(testKey("k2")), false, false); err != nil || l.Key != there.Key || !l.Exposed {
		t.Errorf("%+v %v, want key %s", l, err, there.Key)
	}
}

// onlyEntry is the ID of the one entry in dir.
func onlyEntry(t *testing.T, dir string) string {
	t.Helper()
	names, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	if len(names) != 1 {
		t.Fatalf("%d entries, want 1", len(names))
	}
	return strings.TrimSuffix(filepath.Base(names[0]), ".json")
}

func TestAnEntryWithADamagedOtherIsDamaged(t *testing.T) {
	if _, err := parse([]byte(`{"idempotencyKey":"a","others":[{}]}`)); !errors.Is(err, errCorrupt) {
		t.Error(err)
	}
}

// Three keys for one copy. In whichever order the entries are found, a refusal leads to the next one.
func TestEveryKeyThatMayBeBilledIsKept(t *testing.T) {
	for what, names := range map[string][]string{"newest first": {"photo-1", "photo-2", "photo-3"}, "newest last": {"photo-3", "photo-2", "photo-1"}} {
		t.Run(what, func(t *testing.T) {
			j, _, dir := open(t)
			keys := []string{"newest", "middle", "oldest"}
			for i, name := range names {
				at := t0.Add(-time.Duration(i) * time.Minute)
				e := entry{Key: keys[i], PendingAt: at, TouchedAt: at}
				dana.mark(&e)
				if err := write(filepath.Join(dir, name+".json"), e, false); err != nil {
					t.Fatal(err)
				}
			}
			for _, key := range keys {
				id, l, err := acquireCopy(j, dana, false, false)
				if key != "oldest" { // another one may be billed too
					var nk *NeedsNewKeyError
					if !errors.As(err, &nk) || nk.Key != key || !nk.TwoKeys {
						t.Fatalf("%+v %v, want a question about key %s", l, err, key)
					}
				} else if err != nil || l.Key != key || !l.Exposed {
					t.Fatalf("%+v %v, want key %s", l, err, key)
				}
				// As if no send of this key had been admitted, so that the next key shows.
				if id == "" {
					id = onlyEntry(t, dir)
				}
				if err := j.update(id, key, true, func(e *entry) { e.PendingAt, e.ExposedAt = time.Time{}, time.Time{} }); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

// The send that gave way can end last, and its key is then the newest. The next move puts it first,
// and the entry still has to say which copy it is for.
func TestAKeyThatComesBackInAMoveIsStillForItsCopy(t *testing.T) {
	j, c, dir := open(t)
	_, was := oldFolder(t, c)
	put := func(folder, key string) {
		t.Helper()
		e := entry{Key: key, PendingAt: c.now, TouchedAt: c.now}
		dana.mark(&e)
		if err := errors.Join(os.MkdirAll(folder, 0o700), write(filepath.Join(folder, "photo-1.json"), e, false)); err != nil {
			t.Fatal(err)
		}
		c.now = c.now.Add(time.Second)
	}
	put(was, "first")
	put(dir, "second")
	takeOver(t, j, was)
	// The records have a new key by then, and an old lps still seals to the one before.
	if _, err := j.Reseal(context.Background(), testKey("k1"), testKey("k2")); err != nil {
		t.Fatal(err)
	}
	put(was, "third")
	if err := j.Outcome("photo-1", "first", true); err != nil {
		t.Fatal(err)
	}
	takeOver(t, j, was)
	_, l, err := acquireCopy(j, dana.with(testKey("k2")), false, false)
	var nk *NeedsNewKeyError
	if !errors.As(err, &nk) || nk.Key != "first" || !slices.Equal(nk.Fresh, []string{"first", "third", "second"}) {
		t.Errorf("%+v %v, want a question about first, third and second", l, err)
	}
}
