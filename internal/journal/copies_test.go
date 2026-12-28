package journal

// Which entry a marked copy has. The failures this guards, each of which bills a copy twice: two
// runs for one copy mint two keys, an entry that was damaged or made with another records key is
// passed over, or a run that is killed while it renames an old entry loses the key in it.

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// testKey seals a text by putting its own name before it.
type testKey string

func (k testKey) ID() string                  { return string(k) }
func (k testKey) SealText(text string) string { return string(k) + ":" + text }
func (k testKey) OpenText(sealed string) (string, bool) {
	return strings.CutPrefix(sealed, string(k)+":")
}

var dana = Copy{Photo: "photo", Open: "open-dana", Key: testKey("k1")}

func (c Copy) with(key RecordsKey) Copy {
	c.Key = key
	return c
}

// acquireCopy does what lps copy does. recorded is whether the records folder has copy c1, labelled.
func acquireCopy(j *Journal, c Copy, recorded, newCopy bool) (string, Lease, error) {
	found, unlock, err := j.FindCopy(context.Background(), c, func(copyID string) bool { return recorded && copyID == "c1" }, newCopy)
	defer unlock()
	if err != nil {
		return "", Lease{}, err
	}
	lease, err := j.AcquireCopy(found, c, newCopy)
	return found.ID, lease, err
}

func TestConcurrentCopiesShareOneKey(t *testing.T) {
	for trial := range 10 {
		dir := filepath.Join(t.TempDir(), "state")
		var wg sync.WaitGroup
		keys := make([]string, 8)
		for i := range keys {
			wg.Go(func() {
				j, err := Open(dir, func() time.Time { return t0 })
				if err != nil {
					t.Error(err)
					return
				}
				_, lease, err := acquireCopy(j, dana, false, false)
				if err != nil {
					t.Error(err)
				}
				keys[i] = lease.Key
			})
		}
		wg.Wait()
		for _, k := range keys {
			if k != keys[0] {
				t.Fatalf("trial %d: concurrent runs got different keys %v", trial, keys)
			}
		}
	}
}

func TestWhichEntryACopyHas(t *testing.T) {
	sam := Copy{Photo: "photo", Open: "open-sam", Key: testKey("k1")}
	otherKey := dana.with(testKey("k2"))
	otherPhoto := Copy{Photo: "photo2", Open: "open-dana2", Key: testKey("k2")}
	danaFrom := Copy{Photo: "photo", Open: "open-dana-from", Bare: "open-dana", Key: testKey("k1")}
	danaFrom2 := Copy{Photo: "photo", Open: "open-dana-from2", Bare: "open-dana", Key: testKey("k1")}
	samFrom := Copy{Photo: "photo", Open: "open-sam-from", Bare: "open-sam", Key: testKey("k1")}
	for what, c := range map[string]struct {
		first    Copy
		ended    string // how the first run ended: "" for a crash, or refused, delivered or corrupt
		second   Copy
		recorded bool
		want     string // reuse, mint or ask
	}{
		"the same copy":                                 {first: dana, second: dana, want: "reuse"},
		"refused before it could be billed":             {first: dana, ended: "refused", second: dana, want: "reuse"},
		"someone else's copy":                           {first: dana, second: sam, want: "mint"},
		"unsealed, then sealed":                         {first: dana.with(nil), second: dana, want: "reuse"},
		"unsealed for someone else, then sealed":        {first: sam.with(nil), second: dana, want: "mint"},
		"sealed, then unsealed":                         {first: dana, second: dana.with(nil), want: "ask"},
		"another records key":                           {first: dana, second: otherKey, want: "ask"},
		"another records key, never billed":             {first: dana, ended: "refused", second: otherKey, want: "mint"},
		"another records key, made and recorded":        {first: dana, ended: "delivered", second: otherKey, recorded: true, want: "mint"},
		"another records key, made and not recorded":    {first: dana, ended: "delivered", second: otherKey, want: "ask"},
		"another records key, maybe billed, others are": {first: dana, second: otherKey, recorded: true, want: "ask"},
		"another photo":                                 {first: dana, second: otherPhoto, want: "mint"},
		"a damaged entry":                               {first: dana, ended: "corrupt", second: dana, want: "ask"},
		"made, then with a photo key given":             {first: dana, ended: "delivered", second: danaFrom, want: "ask"},
		"made and recorded, then with a key given":      {first: dana, ended: "delivered", second: danaFrom, recorded: true, want: "ask"},
		"made unsealed, then with a photo key given":    {first: dana.with(nil), ended: "delivered", second: danaFrom, want: "ask"},
		"maybe billed, then with a photo key given":     {first: dana, second: danaFrom, want: "ask"},
		"never billed, then with a photo key given":     {first: dana, ended: "refused", second: danaFrom, want: "mint"},
		"someone else's, then with a photo key given":   {first: sam, ended: "delivered", second: danaFrom, want: "mint"},
		"a photo key given both times":                  {first: danaFrom, second: danaFrom, want: "reuse"},
		"made with a photo key given, then without":     {first: danaFrom, ended: "delivered", second: dana, want: "ask"},
		"made unsealed with a key, then without":        {first: danaFrom.with(nil), ended: "delivered", second: dana, want: "ask"},
		"maybe billed with a key given, then without":   {first: danaFrom, second: dana, want: "ask"},
		"never billed with a key given, then without":   {first: danaFrom, ended: "refused", second: dana, want: "mint"},
		"someone else's with a key given, then without": {first: samFrom, ended: "delivered", second: dana, want: "mint"},
		"made with one photo key, then another":         {first: danaFrom, ended: "delivered", second: danaFrom2, want: "ask"},
		"unsealed with a key given, both times":         {first: danaFrom.with(nil), second: danaFrom, want: "reuse"},
	} {
		t.Run(what, func(t *testing.T) {
			j, _, dir := open(t)
			id, first, err := acquireCopy(j, c.first, false, false)
			if err != nil {
				t.Fatal(err)
			}
			switch c.ended {
			case "refused":
				err = j.Outcome(id, first.Key, false)
			case "delivered":
				err = j.DeliveredCopy(id, first.Key, "c1", "/copy.jpg", false)
			case "corrupt":
				err = os.WriteFile(filepath.Join(dir, id+".json"), []byte("{"), 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
			_, second, err := acquireCopy(j, c.second, c.recorded, false)
			got := "mint"
			var nk *NeedsNewKeyError
			switch {
			case errors.As(err, &nk):
				got = "ask"
			case err != nil:
				t.Fatal(err)
			case second.Key == first.Key:
				got = "reuse"
			}
			if got != c.want {
				t.Fatalf("got %s, want %s", got, c.want)
			}
			// Asking for a new copy is always a way on, and is a new key.
			if _, again, err := acquireCopy(j, c.second, c.recorded, true); err != nil || again.Key == first.Key {
				t.Fatalf("a new copy: %v, a new key: %v", err, again.Key != first.Key)
			}
		})
	}
}

// A run that cannot get the lock ends when it is told to, and has not taken a key.
// Someone said with --new-copy that they want another copy. When that one is lost, it is not asked
// about again, and it keeps its key.
func TestANewCopyThatIsLostIsNotHeldUpByTheOneWithoutAPhotoKey(t *testing.T) {
	danaFrom := dana
	danaFrom.Open, danaFrom.Bare = "open-dana-from", dana.Open
	j, _, _ := open(t)
	id, made, err := acquireCopy(j, dana, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := j.DeliveredCopy(id, made.Key, "c1", "/copy.jpg", false); err != nil {
		t.Fatal(err)
	}
	var nk *NeedsNewKeyError
	if _, _, err := acquireCopy(j, danaFrom, false, false); !errors.As(err, &nk) || !nk.Delivered || nk.Output != "/copy.jpg" {
		t.Fatalf("%v, %+v", err, nk)
	}
	_, first, err := acquireCopy(j, danaFrom, false, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, again, err := acquireCopy(j, danaFrom, false, false); err != nil || again.Key != first.Key {
		t.Fatalf("%v, the same key: %v", err, again.Key == first.Key)
	}
}

// Before v0.5.0 the file of an entry was named by the copy, and held nothing about it.
func TestAPhotoKeyGivenFindsAnEntryOfAnEarlierVersion(t *testing.T) {
	danaFrom := dana
	danaFrom.Open, danaFrom.Bare = "open-dana-from", dana.Open
	j, _, _ := open(t)
	if _, err := j.Acquire(context.Background(), dana.Open, false); err != nil {
		t.Fatal(err)
	}
	var nk *NeedsNewKeyError
	if _, _, err := acquireCopy(j, danaFrom, false, false); !errors.As(err, &nk) {
		t.Fatal(err)
	}
}

func TestFindCopyGivesUpWhenItIsStopped(t *testing.T) {
	j, _, dir := open(t)
	release, err := j.lockCopies(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, unlock, err := j.FindCopy(ctx, dana, nil, false)
	unlock()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*.json")); len(left) != 0 {
		t.Fatalf("entries %v", left)
	}
}

// Two entries for one copy come from --new-copy, or from another lps. Whatever their names are, one
// that was sent counts before one that was never billed, and of two that were sent the newer one,
// which is the one that was asked for last. The other goes, so that it cannot count later.
func TestWhichOfTwoEntriesCounts(t *testing.T) {
	lost := func(j *Journal, id, key string) error { return j.Outcome(id, key, true) }
	refused := func(j *Journal, id, key string) error { return j.Outcome(id, key, false) }
	made := func(j *Journal, id, key string) error { return j.DeliveredCopy(id, key, "c1", "/copy.jpg", false) }
	for what, c := range map[string]struct {
		first, second func(j *Journal, id, key string) error
		want          string
	}{
		"lost, then refused": {lost, refused, "first"},
		"refused, then lost": {refused, lost, "second"},
		"made, then refused": {made, refused, "first"},
		"lost, then made":    {lost, made, "second"},
		"made, then lost":    {made, lost, "second"},
		"lost twice":         {lost, lost, "second"},
	} {
		for _, names := range [][2]string{{"photo-aaa", "photo-zzz"}, {"photo-zzz", "photo-aaa"}} {
			j, clock, dir := open(t)
			for i, end := range []func(j *Journal, id, key string) error{c.first, c.second} {
				lease, err := j.AcquireCopy(Found{ID: names[i]}, dana, false)
				if err != nil {
					t.Fatal(err)
				}
				if err := end(j, names[i], lease.Key); err != nil {
					t.Fatal(err)
				}
				clock.now = clock.now.Add(time.Minute)
			}
			want := names[0]
			if c.want == "second" {
				want = names[1]
			}
			found, unlock, err := j.FindCopy(context.Background(), dana, nil, false)
			unlock()
			if err != nil || found.ID != want {
				t.Errorf("%s, %v: took %q, %v", what, names, found.ID, err)
			}
			if left, _ := filepath.Glob(filepath.Join(dir, "*.json")); len(left) != 1 {
				t.Errorf("%s, %v: entries %v", what, names, left)
			}
		}
	}
}

// A copy that may be billed goes on with its own key, also beside an entry nobody can tell apart.
func TestAnUnclearEntryDoesNotHoldUpACopyThatWasSent(t *testing.T) {
	j, _, _ := open(t)
	_, mine, err := acquireCopy(j, dana, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := acquireCopy(j, dana.with(testKey("k2")), false, true); err != nil {
		t.Fatal(err)
	}
	if _, again, err := acquireCopy(j, dana, false, false); err != nil || again.Key != mine.Key {
		t.Fatalf("%+v %v, want key %s", again, err, mine.Key)
	}
}

// A copy that ends while its entry is sealed again must not lose either change.
func TestResealBesideACopyThatEnds(t *testing.T) {
	for range 60 {
		j, _, dir := open(t)
		id, lease, err := acquireCopy(j, dana, false, false)
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		wg.Go(func() {
			if err := j.DeliveredCopy(id, lease.Key, "c1", "/copy.jpg", false); err != nil {
				t.Error(err)
			}
		})
		wg.Go(func() {
			if _, err := j.Reseal(context.Background(), testKey("k1"), testKey("k2")); err != nil {
				t.Error(err)
			}
		})
		wg.Wait()
		e, err := read(filepath.Join(dir, id+".json"))
		if err != nil || e.DeliveredAt.IsZero() || e.KeyID != "k2" {
			t.Fatalf("made %v, key %s, %v", !e.DeliveredAt.IsZero(), e.KeyID, err)
		}
	}
}

// An entry that names the key in use and does not open is damaged, not another key's.
func TestAnEntryThatDoesNotOpenIsDamaged(t *testing.T) {
	j, _, _ := open(t)
	other := dana.with(brokenKey{"k1"})
	if _, _, err := acquireCopy(j, other, false, false); err != nil {
		t.Fatal(err)
	}
	var nk *NeedsNewKeyError
	if _, _, err := acquireCopy(j, dana, false, false); !errors.As(err, &nk) || nk.File == "" || nk.KeyID != "" {
		t.Fatalf("err = %+v", err)
	}
}

// brokenKey seals what no key opens.
type brokenKey struct{ testKey }

func (k brokenKey) SealText(string) string { return "broken" }

func TestResealMovesOnlyTheEntriesOfTheOldKey(t *testing.T) {
	j, _, _ := open(t)
	stranger := Copy{Photo: "photo3", Open: "open-kim", Key: testKey("k3")}
	keys := map[string]string{}
	for _, c := range []Copy{dana, stranger} {
		_, lease, err := acquireCopy(j, c, false, false)
		if err != nil {
			t.Fatal(err)
		}
		keys[c.Open] = lease.Key
	}
	signed, err := j.Acquire(context.Background(), "a-signed-file", false)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 { // a rotation can be run again
		if _, err := j.Reseal(context.Background(), testKey("k1"), testKey("k2")); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []Copy{dana.with(testKey("k2")), stranger} {
		if _, lease, err := acquireCopy(j, c, false, false); err != nil || lease.Key != keys[c.Open] {
			t.Errorf("%s: %+v %v, want key %s", c.Open, lease, err, keys[c.Open])
		}
	}
	if again, err := j.Acquire(context.Background(), "a-signed-file", false); err != nil || again.Key != signed.Key {
		t.Errorf("a signed file's entry changed: %v", err)
	}
}

func TestACopyWithAPhotoKeyGivenIsStillFoundAfterReseal(t *testing.T) {
	danaFrom := dana
	danaFrom.Open, danaFrom.Bare = "open-dana-from", dana.Open
	j, _, _ := open(t)
	_, first, err := acquireCopy(j, danaFrom, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if moved, err := j.Reseal(context.Background(), testKey("k1"), testKey("k2")); err != nil || moved != 1 {
		t.Fatal(moved, err)
	}
	var nk *NeedsNewKeyError
	if _, _, err := acquireCopy(j, dana.with(testKey("k2")), false, false); !errors.As(err, &nk) || nk.KeyID != "" || nk.Corrupt {
		t.Fatalf("%v, %+v", err, nk)
	}
	if _, again, err := acquireCopy(j, danaFrom.with(testKey("k2")), false, false); err != nil || again.Key != first.Key {
		t.Fatal(again, err)
	}
}

func TestAnEntryOfAnEarlierVersionKeepsItsKey(t *testing.T) {
	names := func(dir string) (found []string) {
		all, _ := filepath.Glob(filepath.Join(dir, "*.json"))
		for _, p := range all {
			found = append(found, filepath.Base(p))
		}
		return found
	}
	t.Run("and gets a name that says nothing", func(t *testing.T) {
		j, _, dir := open(t)
		old, err := j.Acquire(context.Background(), dana.Open, false)
		if err != nil {
			t.Fatal(err)
		}
		if _, lease, err := acquireCopy(j, dana, false, false); err != nil || lease.Key != old.Key || !lease.Exposed {
			t.Fatalf("%+v %v, want the exposed key %s", lease, err, old.Key)
		}
		if got := names(dir); len(got) != 1 || !strings.HasPrefix(got[0], "photo-") {
			t.Fatalf("entries %v", got)
		}
	})
	t.Run("and is still known after it was refused", func(t *testing.T) {
		j, _, _ := open(t)
		old, err := j.Acquire(context.Background(), dana.Open, false)
		if err != nil {
			t.Fatal(err)
		}
		if err := j.DeliveredCopy(dana.Open, old.Key, "c1", "/copy.jpg", false); err != nil {
			t.Fatal(err)
		}
		for run := range 2 {
			var nk *NeedsNewKeyError
			if _, _, err := acquireCopy(j, dana, false, false); !errors.As(err, &nk) || !nk.Delivered {
				t.Fatalf("run %d: err = %v, want that the copy was made", run+1, err)
			}
		}
	})
	t.Run("when a run was killed between the two names", func(t *testing.T) {
		j, _, dir := open(t)
		old, err := j.Acquire(context.Background(), dana.Open, false)
		if err != nil {
			t.Fatal(err)
		}
		before, err := os.ReadFile(filepath.Join(dir, dana.Open+".json"))
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := acquireCopy(j, dana, false, false); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, dana.Open+".json"), before, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, lease, err := acquireCopy(j, dana, false, false); err != nil || lease.Key != old.Key {
			t.Fatalf("%+v %v, want key %s", lease, err, old.Key)
		}
		if got := names(dir); len(got) != 1 {
			t.Fatalf("entries %v", got)
		}
	})
	t.Run("a damaged one is asked about", func(t *testing.T) {
		j, _, dir := open(t)
		if err := os.WriteFile(filepath.Join(dir, dana.Open+".json"), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		var nk *NeedsNewKeyError
		if _, _, err := acquireCopy(j, dana, false, false); !errors.As(err, &nk) || nk.File == "" {
			t.Fatalf("err = %v", err)
		}
		if _, _, err := acquireCopy(j, dana, false, true); err != nil {
			t.Fatal("a new copy is the way on:", err)
		}
		if _, err := os.Stat(filepath.Join(dir, dana.Open+".json")); !errors.Is(err, fs.ErrNotExist) {
			t.Fatal("the old name is still there:", err)
		}
		if _, _, err := acquireCopy(j, dana, false, false); err != nil {
			t.Fatal("the new copy's own rerun is refused:", err)
		}
	})
}
