package journal

// Before v0.7.0 the entries were in the user cache folder, which cleaner apps empty. TakeOver moves
// them to the folder in use now, before anything is sent.
//
// Ways the move can cost a user money:
//   - An entry is lost or missed on the way, so its file is sent with a new key and billed again.
//   - It is stopped halfway, and the next run does not finish it.
//   - An earlier lps runs afterwards, and the entry that says a send was billed gives way.
//   - Entries that cannot be moved are passed over in silence.
//   - The two folders are the same one, and an entry is removed as its own duplicate.
//   - An earlier lps writes an entry during the move, and it is removed as the one that was moved.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func oldFolder(t *testing.T, c *clock) (*Journal, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "lens-proof-sign", "idempotency")
	old, err := Open(dir, c.Now)
	if err != nil {
		t.Fatal(err)
	}
	return old, dir
}

func acquire(t *testing.T, j *Journal, id string) Lease {
	t.Helper()
	l, err := j.Acquire(context.Background(), id, false)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func takeOver(t *testing.T, j *Journal, dir string) {
	t.Helper()
	if err := j.TakeOver(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
}

func TestTakeOverKeepsEveryKey(t *testing.T) {
	j, c, dir := open(t)
	old, was := oldFolder(t, c)
	lost, done := acquire(t, old, "lost"), acquire(t, old, "done")
	if err := old.DeliveredCopy("done", done.Key, "copy", "/out.jpg", false); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(old.MarkApproved("workspace"), os.WriteFile(filepath.Join(was, "bad.json"), []byte("{"), 0o600)); err != nil {
		t.Fatal(err)
	}
	takeOver(t, j, was)
	if l := acquire(t, j, "lost"); l.Key != lost.Key || !l.Reused || !l.Exposed {
		t.Errorf("a lost answer: %+v, want key %s", l, lost.Key)
	}
	var nk *NeedsNewKeyError
	if _, err := j.Acquire(context.Background(), "done", false); !errors.As(err, &nk) || nk.Key != done.Key || nk.Output != "/out.jpg" {
		t.Errorf("a delivered copy: %v", err)
	}
	if _, err := j.Acquire(context.Background(), "bad", false); !errors.As(err, &nk) || !nk.Corrupt {
		t.Errorf("a damaged entry: %v", err)
	}
	if !j.Approved("workspace") {
		t.Error("the approved marker is gone")
	}
	if fi, err := os.Stat(filepath.Join(dir, "lost.json")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("%v %v", fi, err)
	}
	if _, err := os.Stat(filepath.Dir(was)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the old folder is still there: %v", err)
	}
	takeOver(t, j, was) // with nothing to move
}

func TestTakeOverFinishesOneThatWasStopped(t *testing.T) {
	j, c, dir := open(t)
	old, was := oldFolder(t, c)
	a, b := acquire(t, old, "a"), acquire(t, old, "b")
	// Stopped after a was put in the new folder and before it was removed from the old one.
	from := filepath.Join(was, "a.json"+taken)
	if err := errors.Join(os.Rename(filepath.Join(was, "a.json"), from), os.Link(from, filepath.Join(dir, "a.json"))); err != nil {
		t.Fatal(err)
	}
	// And b before it was put there, and then an earlier lps sent a again.
	if err := os.Rename(filepath.Join(was, "b.json"), filepath.Join(was, "b.json"+taken)); err != nil {
		t.Fatal(err)
	}
	c.now = c.now.Add(time.Minute)
	again := acquire(t, old, "a")
	takeOver(t, j, was)
	// Both sends of a may be billed, and the newer key goes first.
	_, err := j.Acquire(context.Background(), "a", false)
	var nk *NeedsNewKeyError
	if !errors.As(err, &nk) || !slices.Equal(nk.Fresh, []string{again.Key, a.Key}) {
		t.Errorf("%+v, want a question about %s and %s", err, again.Key, a.Key)
	}
	if got := acquire(t, j, "b"); got.Key != b.Key {
		t.Error("b has another key")
	}
}

// An earlier lps that runs after the move starts the old folder again.
func TestTakeOverKeepsTheEntryThatMayBeBilled(t *testing.T) {
	refused := func(j *Journal, key string) error { return j.Outcome("f", key, false) }
	lost := func(j *Journal, key string) error { return j.Outcome("f", key, true) }
	delivered := func(j *Journal, key string) error { return j.Delivered("f", key, "/out.jpg", true) }
	for _, tc := range []struct {
		name         string
		here, there  func(j *Journal, key string) error
		thereIsLater bool
		wantThere    bool
	}{
		{"sent here, refused there later", lost, refused, true, false},
		{"refused here, sent there earlier", refused, lost, false, true},
		{"both sent, there later", lost, delivered, true, true},
		{"both sent, here later", delivered, lost, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j, c, _ := open(t)
			old, was := oldFolder(t, c)
			fill := func(j *Journal, end func(*Journal, string) error) string {
				key := acquire(t, j, "f").Key
				if err := end(j, key); err != nil {
					t.Fatal(err)
				}
				c.now = c.now.Add(time.Minute)
				return key
			}
			var here, there string
			if tc.thereIsLater {
				here, there = fill(j, tc.here), fill(old, tc.there)
			} else {
				there, here = fill(old, tc.there), fill(j, tc.here)
			}
			takeOver(t, j, was)
			l, err := j.Acquire(context.Background(), "f", false)
			var nk *NeedsNewKeyError
			if errors.As(err, &nk) {
				l.Key = nk.Key
			} else if err != nil {
				t.Fatal(err)
			}
			if want := map[bool]string{true: there, false: here}[tc.wantThere]; l.Key != want {
				t.Errorf("key %s, want %s (here %s, there %s)", l.Key, want, here, there)
			}
		})
	}
}

// Nobody can tell what a damaged entry said, and the other one can still have a free replay.
func TestTakeOverKeepsBothWhenOneIsDamaged(t *testing.T) {
	for _, damaged := range []string{"here", "there"} {
		j, c, dir := open(t)
		old, was := oldFolder(t, c)
		key := map[string]string{"here": acquire(t, j, "f").Key, "there": acquire(t, old, "f").Key}
		bad := map[string]string{"here": filepath.Join(dir, "f.json"), "there": filepath.Join(was, "f.json")}[damaged]
		if err := os.WriteFile(bad, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := j.TakeOver(context.Background(), was); err == nil || !strings.Contains(err.Error(), bad) {
				t.Fatalf("damaged %s: %v", damaged, err)
			}
		}
		// The message names the file to remove.
		if os.Remove(bad) != nil && os.Remove(bad+taken) != nil {
			t.Fatal("no damaged file")
		}
		takeOver(t, j, was)
		if want := key[map[string]string{"here": "there", "there": "here"}[damaged]]; acquire(t, j, "f").Key != want {
			t.Errorf("damaged %s: the good key is gone", damaged)
		}
	}
}

// An earlier lps sign takes no lock.
func TestAnEntryWrittenDuringTheMoveIsKept(t *testing.T) {
	for range 25 {
		j, c, dir := open(t)
		old, was := oldFolder(t, c)
		for _, id := range strings.Split("abcdefgh", "") {
			acquire(t, old, id)
		}
		tick := t0
		old.now = func() time.Time { tick = tick.Add(time.Second); return tick }
		var last string
		var wg sync.WaitGroup
		wg.Go(func() {
			for range 6 {
				if l, err := old.Acquire(context.Background(), "d", true); err == nil {
					last = l.Key
				}
			}
		})
		takeOver(t, j, was)
		wg.Wait()
		takeOver(t, j, was)
		if e, err := read(filepath.Join(dir, "d.json")); err != nil || last != "" && e.Key != last {
			t.Fatalf("%s %v, and the last one sent was %s", e.Key, err, last)
		}
	}
}

func TestTakeOverLeavesWhatItDoesNotKnow(t *testing.T) {
	j, c, _ := open(t)
	old, was := oldFolder(t, c)
	l := acquire(t, old, "f")
	other := filepath.Join(was, ".DS_Store")
	if err := errors.Join(os.WriteFile(other, nil, 0o600), os.WriteFile(filepath.Join(was, "copies.lock"), nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	takeOver(t, j, was)
	if got := acquire(t, j, "f"); got.Key != l.Key {
		t.Error("another key")
	}
	for _, name := range []string{".DS_Store", "copies.lock"} { // an earlier lps may be waiting for the lock
		if _, err := os.Stat(filepath.Join(was, name)); err != nil {
			t.Error(err)
		}
	}
	// An entry behind a link was read by an earlier lps, so it is not passed over.
	if err := os.Symlink(other, filepath.Join(was, "g.json")); err != nil {
		t.Fatal(err)
	}
	if err := j.TakeOver(context.Background(), was); err == nil || !strings.Contains(err.Error(), "g.json") {
		t.Errorf("a linked entry: %v", err)
	}
}

func TestTakeOverKeepsALinkedParent(t *testing.T) {
	j, c, _ := open(t)
	old, was := oldFolder(t, c)
	acquire(t, old, "f")
	link := filepath.Join(t.TempDir(), "lens-proof-sign")
	if err := os.Symlink(filepath.Dir(was), link); err != nil {
		t.Fatal(err)
	}
	takeOver(t, j, filepath.Join(link, filepath.Base(was)))
	if _, err := os.Lstat(link); err != nil {
		t.Error(err)
	}
}

func TestTakeOverOfTheSameFolderLosesNothing(t *testing.T) {
	j, _, dir := open(t)
	l := acquire(t, j, "f")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(filepath.Dir(dir), link); err != nil {
		t.Fatal(err)
	}
	for _, same := range []string{dir, filepath.Join(link, filepath.Base(dir))} {
		takeOver(t, j, same)
		if got := acquire(t, j, "f"); got.Key != l.Key {
			t.Errorf("%s: another key", same)
		}
	}
}

func TestTakeOverSaysWhenItCannotMove(t *testing.T) {
	j, c, _ := open(t)
	old, was := oldFolder(t, c)
	acquire(t, old, "f")
	if err := os.Chmod(was, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := j.TakeOver(context.Background(), was); err == nil || !strings.Contains(err.Error(), was) {
		t.Errorf("a folder that others can write: %v", err)
	}
	if os.Geteuid() != 0 {
		os.Chmod(was, 0o500)
		defer os.Chmod(was, 0o700)
		if err := j.TakeOver(context.Background(), was); err == nil {
			t.Error("a folder that cannot be changed: no error")
		}
	}
	os.Chmod(was, 0o700)
	// An earlier lps that chooses a key has the lock of the old folder, and this one of the new.
	for name, busy := range map[string]*Journal{"old": old, "new": j} {
		unlock, err := busy.lockCopies(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		if err := j.TakeOver(ctx, was); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("while a run uses the %s folder: %v", name, err)
		}
		cancel()
		unlock()
	}
}

func TestTakeOverRemovesNothingWhenTheNewFolderIsGone(t *testing.T) {
	_, c, dir := open(t)
	old, was := oldFolder(t, c)
	l := acquire(t, old, "f")
	if err := (&Journal{dir: filepath.Join(dir, "gone"), now: c.Now}).take(filepath.Join(was, "f.json"), filepath.Join(dir, "gone", "f.json")); err == nil {
		t.Error("no error")
	}
	if got := acquire(t, old, "f"); got.Key != l.Key {
		t.Error("another key")
	}
}

func TestTakeOverDoesNotKeepWhatIsTooOld(t *testing.T) {
	j, c, _ := open(t)
	old, was := oldFolder(t, c)
	first := acquire(t, old, "f")
	c.now = c.now.Add(PruneAfter + time.Hour)
	takeOver(t, j, was)
	if l := acquire(t, j, "f"); l.Reused || l.Key == first.Key {
		t.Errorf("%+v", l)
	}
}

// Every run has to find each key, also when another run is moving it at the same time.
func TestTwoRunsTakeOverAtOnce(t *testing.T) {
	_, c, dir := open(t)
	old, was := oldFolder(t, c)
	want := map[string]string{}
	for _, id := range strings.Split("abcdefghijklmnopqrstuvwxyz", "") {
		want[id] = acquire(t, old, id).Key
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			j, err := Open(dir, c.Now)
			if err == nil {
				err = j.TakeOver(context.Background(), was)
			}
			if err != nil {
				t.Error(err)
				return
			}
			for id, key := range want {
				if e, err := read(filepath.Join(dir, id+".json")); err != nil || e.Key != key {
					t.Errorf("%s: %v %v", id, e.Key, err)
				}
			}
		})
	}
	wg.Wait()
}
