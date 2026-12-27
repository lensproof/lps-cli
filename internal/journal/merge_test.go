package journal

// Two entries for one file, or for one copy, become one entry: when a run moves the old folder while
// an lps before v0.7.0 is in use, and in FindCopy. The entry that gives way can know something that
// the other one does not. The failures this guards, each of which can bill a file again without asking:
//   - The entry that stays is of a send in flight. That send is refused, and nothing remembers the
//     other key, which was billed.
//   - Both have one key, and only the entry that gives way was billed. A refusal then says that the key
//     never was, and it is sent again when the API has forgotten it.
//   - Both have one key, and the later first send stays, so a key that is too old is sent.
// And two ways a fix can cost the user something: a key with a free replay gives way to one without,
// or a key that was given up with --new-key comes back.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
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
	outcome(t, j, here, true)
	takeOver(t, j, was)
	if l := acquire(t, j, "f"); l.Key != here || !l.Exposed {
		t.Errorf("%+v, want key %s", l, here)
	}
}

func TestANewKeyGivesUpEveryOtherOne(t *testing.T) {
	j, _, _, _, _ := inBoth(t, false)
	l, err := j.Acquire(context.Background(), "f", true)
	if err != nil {
		t.Fatal(err)
	}
	outcome(t, j, l.Key, false)
	if again := acquire(t, j, "f"); again.Key != l.Key || again.Exposed {
		t.Errorf("%+v, want key %s, never sent", again, l.Key)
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
	if err := j.Outcome(id, here.Key, false); err != nil {
		t.Fatal(err)
	}
	if names, _ := filepath.Glob(filepath.Join(dir, "*.json")); len(names) != 1 {
		t.Errorf("%d entries for one copy", len(names))
	}
	// Who a copy is for is sealed, also after the records have a new key.
	if _, err := j.Reseal(context.Background(), testKey("k1"), testKey("k2")); err != nil {
		t.Fatal(err)
	}
	if _, l, err := acquireCopy(j, dana.with(testKey("k2")), false, false); err != nil || l.Key != there.Key || !l.Exposed {
		t.Errorf("%+v %v, want key %s", l, err, there.Key)
	}
}
