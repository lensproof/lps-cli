package journal

// Two entries can be for one copy and stay two: made with --photo-key-from and without, or with two
// records keys. An lps before v0.7.0 does not see this one's entries, nor this one its entries before
// they are moved, so nobody was asked. The failures this guards:
//   - This lps's send never arrived, and its key is sent again and billed beside the other copy.
//   - The question sends the user round in a circle, from one command to the other.
//   - Someone who was asked, and said --new-copy, is asked again and pays for one copy more, because
//     the free replay of the one that was lost is refused.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

var (
	danaFrom  = Copy{Photo: "photo", Open: "open-dana-from", Bare: "open-dana", Key: testKey("k1")}
	danaFrom2 = Copy{Photo: "photo", Open: "open-dana-from2", Bare: "open-dana", Key: testKey("k1")}
)

// overlapped has an old lps make the copy there while this one makes the copy here, so that neither
// knows of the other. Then a run moves the old entry.
func overlapped(t *testing.T, there, here Copy, end func(old *Journal, id, key string) error) (j *Journal, c *clock, id, oldKey, newKey string) {
	t.Helper()
	j, c, _ = open(t)
	old, was := oldFolder(t, c)
	oldID, first, err := acquireCopy(old, there, false, false)
	if err != nil {
		t.Fatal(err)
	}
	c.now = c.now.Add(time.Second)
	id, second, err := acquireCopy(j, here, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := end(old, oldID, first.Key); err != nil {
		t.Fatal(err)
	}
	takeOver(t, j, was)
	return j, c, id, first.Key, second.Key
}

func crashed(*Journal, string, string) error { return nil }

func refusedSend(j *Journal, id, key string) error { return j.Outcome(id, key, false) }

func delivered(j *Journal, id, key string) error {
	return j.DeliveredCopy(id, key, "c1", "/copy.jpg", false)
}

func TestALostCopyBesideOneThatNobodyWasAskedAboutIsAskedAbout(t *testing.T) {
	for what, c := range map[string]struct{ there, here Copy }{
		"without a photo key, then with one": {dana, danaFrom},
		"with a photo key, then without":     {danaFrom, dana},
		"with two photo keys":                {danaFrom, danaFrom2},
		"with two records keys":              {dana, dana.with(testKey("k2"))},
		"sealed, then unsealed":              {dana, dana.with(nil)},
	} {
		sameKey := c.there.Key == c.here.Key
		for ended, end := range map[string]func(*Journal, string, string) error{"lost": crashed, "delivered": delivered} {
			for _, recorded := range []bool{false, true} {
				t.Run(what+", "+ended, func(t *testing.T) {
					j, _, id, older, newer := overlapped(t, c.there, c.here, end)
					if err := j.Outcome(id, newer, true); err != nil {
						t.Fatal(err)
					}
					var nk *NeedsNewKeyError
					_, l, err := acquireCopy(j, c.here, recorded, false)
					if !errors.As(err, &nk) {
						t.Fatalf("got %+v %v, want a question", l, err)
					}
					if ended == "delivered" && sameKey {
						if !nk.Delivered || nk.Output != "/copy.jpg" || nk.Key != older {
							t.Errorf("%+v, want the copy that is there", nk)
						}
					} else if !nk.TwoKeys || nk.Key != newer || nk.OtherPhotoKey || (nk.OtherKeyID != "") == sameKey {
						t.Errorf("%+v, want a question about two keys", nk)
					}

					// --new-copy is the way on. When that copy is lost, it is free to get, and so is the other one.
					_, again, err := acquireCopy(j, c.here, recorded, true)
					if err != nil {
						t.Fatal(err)
					}
					if _, l, err := acquireCopy(j, c.here, recorded, false); err != nil || l.Key != again.Key {
						t.Errorf("%+v %v, want key %s again", l, err, again.Key)
					}
					if ended == "lost" {
						want := older
						if c.here.Key == nil { // both open with the key of the other one, so the newest counts
							want = again.Key
						}
						for range 2 { // the first of them can merge the entries, and the second must not ask
							if _, l, err := acquireCopy(j, c.there, recorded, false); err != nil || l.Key != want {
								t.Errorf("%+v %v, want key %s again", l, err, want)
							}
						}
					}
				})
			}
		}
	}
}

func TestACopyIsNotHeldUpByOneThatIsNotInTheWay(t *testing.T) {
	sam := Copy{Photo: "photo", Open: "open-sam", Key: testKey("k1")}
	for what, c := range map[string]struct {
		there Copy
		end   func(*Journal, string, string) error
	}{
		"never billed":            {danaFrom, refusedSend},
		"another key, not billed": {dana.with(testKey("k2")), refusedSend},
		"for someone else, lost":  {sam, crashed},
		"for someone else, made":  {sam, delivered},
	} {
		t.Run(what, func(t *testing.T) {
			j, _, _, _, newer := overlapped(t, c.there, dana, c.end)
			if _, l, err := acquireCopy(j, dana, false, false); err != nil || l.Key != newer {
				t.Errorf("%+v %v, want key %s", l, err, newer)
			}
		})
	}
}

// A refusal bills nothing, so the entries that count are those from before the key was sent for real.
func TestAKeyThatWasRefusedKnowsWhatWasThereWhenItIsSent(t *testing.T) {
	bob := Copy{Photo: "photo", Open: "open-bob", Key: testKey("k2")}
	j, c, id, _, newer := overlapped(t, bob, dana, delivered)
	if err := j.Outcome(id, newer, false); err != nil {
		t.Fatal(err)
	}
	for range 2 { // sent, with the record of Bob's copy there, and then lost
		c.now = c.now.Add(time.Second)
		if _, l, err := acquireCopy(j, dana, true, false); err != nil || l.Key != newer {
			t.Fatalf("%+v %v, want key %s", l, err, newer)
		}
	}
}

// The copy is there, so the answer is where its file is, whatever became of the other one.
func TestACopyThatWasMadeIsNamedBesideALostOne(t *testing.T) {
	j, _, id, _, newer := overlapped(t, danaFrom, dana, crashed)
	if err := j.DeliveredCopy(id, newer, "c2", "/mine.jpg", false); err != nil {
		t.Fatal(err)
	}
	var nk *NeedsNewKeyError
	if _, _, err := acquireCopy(j, dana, false, false); !errors.As(err, &nk) || !nk.Delivered || nk.Output != "/mine.jpg" {
		t.Fatalf("%v, %+v", err, nk)
	}
}

// Someone gave up a lost copy, and made it the other way with --new-copy. It is there now, so the first
// command says where, as it does when both were made the same way. Someone else's copy is not in the way.
func TestALostCopyThatWasMadeTheOtherWaySinceIsNotSentAgain(t *testing.T) {
	for what, c := range map[string]struct {
		since Copy
		ask   bool
	}{
		"with a photo key":         {danaFrom, true},
		"with another records key": {dana.with(testKey("k2")), false}, // it may be for someone else
	} {
		t.Run(what, func(t *testing.T) {
			j, _, _ := open(t)
			_, lost, err := acquireCopy(j, dana, false, false)
			if err != nil {
				t.Fatal(err)
			}
			id, made, err := acquireCopy(j, c.since, false, true)
			if err != nil {
				t.Fatal(err)
			}
			if err := delivered(j, id, made.Key); err != nil {
				t.Fatal(err)
			}
			_, l, err := acquireCopy(j, dana, false, false)
			var nk *NeedsNewKeyError
			switch {
			case !c.ask:
				if err != nil || l.Key != lost.Key {
					t.Errorf("%+v %v, want key %s", l, err, lost.Key)
				}
			case !errors.As(err, &nk) || !nk.Delivered || nk.Output != "/copy.jpg":
				t.Errorf("%+v %v, want the copy that is there", l, err)
			}
		})
	}
}

// The run for Sam could tell that Dana's entry is not Sam's, and a run for Dana may not be able to tell
// the same of Sam's. lps saw both, so there is nothing to ask, and Dana's rerun is free.
func TestSomeoneElsesCopyDoesNotHoldUpALostOne(t *testing.T) {
	sam := Copy{Photo: "photo", Open: "open-sam", Key: testKey("k1")}
	for what, c := range map[string]struct {
		dana  Copy
		again Copy
		end   func(*Journal, string, string) error
	}{
		"Dana unsealed, Sam lost":      {dana.with(nil), dana.with(nil), crashed},
		"Dana unsealed, Sam delivered": {dana.with(nil), dana.with(nil), delivered},
		"half of a rotation":           {dana, dana.with(testKey("k2")), crashed},
	} {
		t.Run(what, func(t *testing.T) {
			j, _, dir := open(t)
			_, lost, err := acquireCopy(j, c.dana, false, false)
			if err != nil {
				t.Fatal(err)
			}
			id, l, err := acquireCopy(j, sam, false, false)
			if err != nil {
				t.Fatal(err)
			}
			if err := c.end(j, id, l.Key); err != nil {
				t.Fatal(err)
			}
			if c.again.Key != nil { // the rotation stops before it comes to Sam's entry
				path := filepath.Join(dir, id+".json")
				was, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := j.Reseal(context.Background(), testKey("k1"), testKey("k2")); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, was, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for range 2 {
				if _, l, err := acquireCopy(j, c.again, false, false); err != nil || l.Key != lost.Key {
					t.Errorf("%+v %v, want key %s", l, err, lost.Key)
				}
			}
		})
	}
}

// A rotation can make one entry of a copy that was given up and the one that was made instead. A
// refusal in between makes the first one the newest. Its key may still never have arrived.
func TestTheCopyThatWasMadeInsteadCountsAfterARotation(t *testing.T) {
	j, c, _ := open(t)
	first, lost, err := acquireCopy(j, dana, false, false)
	if err != nil {
		t.Fatal(err)
	}
	c.now = c.now.Add(time.Second)
	id, made, err := acquireCopy(j, dana.with(testKey("k2")), false, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := delivered(j, id, made.Key); err != nil {
		t.Fatal(err)
	}
	c.now = c.now.Add(time.Second)
	if _, l, err := acquireCopy(j, dana, false, false); err != nil || l.Key != lost.Key {
		t.Fatalf("%+v %v", l, err)
	}
	if err := j.Outcome(first, lost.Key, false); err != nil {
		t.Fatal(err)
	}
	if _, err := j.Reseal(context.Background(), testKey("k1"), testKey("k2")); err != nil {
		t.Fatal(err)
	}
	var nk *NeedsNewKeyError
	if _, l, err := acquireCopy(j, dana.with(testKey("k2")), false, false); !errors.As(err, &nk) || !nk.Delivered || nk.Output != "/copy.jpg" {
		t.Fatalf("%+v %v, want the copy that is there", l, err)
	}
}

// The other entry can hold more than one key. --new-copy is about all of them.
func TestANewCopyKnowsEveryKeyOfTheOtherEntry(t *testing.T) {
	j, _, _, _, _ := overlapped(t, danaFrom, danaFrom, crashed)
	if _, _, err := acquireCopy(j, danaFrom, false, false); err == nil {
		t.Fatal("the entry does not have two keys")
	}
	_, mine, err := acquireCopy(j, dana, false, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, l, err := acquireCopy(j, dana, false, false); err != nil || l.Key != mine.Key {
		t.Fatalf("%+v %v, want key %s", l, err, mine.Key)
	}
}

// An entry of this records key that does not open was changed. Its Idempotency-Key may still be billed.
func TestALostCopyBesideASentEntryThatDoesNotOpenIsAskedAbout(t *testing.T) {
	j, _, dir := open(t)
	other, _, err := acquireCopy(j, dana, false, false)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, other+".json")
	e, err := read(path)
	if err != nil {
		t.Fatal(err)
	}
	e.Copy = "changed"
	if err := write(path, e, true); err != nil {
		t.Fatal(err)
	}
	id, mine, err := acquireCopy(j, dana, false, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, l, err := acquireCopy(j, dana, false, false); err != nil || l.Key != mine.Key {
		t.Fatalf("after --new-copy: %+v %v, want key %s", l, err, mine.Key)
	}
	// An lps that does not know the list writes the entry without it.
	path = filepath.Join(dir, id+".json")
	if e, err = read(path); err != nil {
		t.Fatal(err)
	}
	e.Beside = nil
	if err := write(path, e, true); err != nil {
		t.Fatal(err)
	}
	var nk *NeedsNewKeyError
	if _, _, err := acquireCopy(j, dana, false, false); !errors.As(err, &nk) || !nk.TwoKeys || nk.OtherKeyID != "" {
		t.Fatalf("%v, %+v", err, nk)
	}
}

// What an entry knows must outlive the changes that lps makes to it.
func TestAnEntryKeepsWhatItKnows(t *testing.T) {
	j, _, _ := open(t)
	if _, _, err := acquireCopy(j, dana, false, false); err != nil {
		t.Fatal(err)
	}
	id, l, err := acquireCopy(j, danaFrom, false, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := j.Outcome(id, l.Key, true); err != nil {
		t.Fatal(err)
	}
	if n, err := j.Reseal(context.Background(), testKey("k1"), testKey("k2")); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	if _, again, err := acquireCopy(j, danaFrom.with(testKey("k2")), false, false); err != nil || again.Key != l.Key {
		t.Errorf("%+v %v, want key %s", again, err, l.Key)
	}
}

// Of several sends that nobody was asked about, one that made this copy is the answer: its file is there,
// and a question about two keys would have someone pay for it again.
func TestACopyThatIsThereIsNamedBeforeAnyQuestion(t *testing.T) {
	made := entry{Key: "made", ExposedAt: t0, DeliveredAt: t0, Once: true, Output: "/copy.jpg", TouchedAt: t0}
	lost := entry{Key: "lost", ExposedAt: t0, TouchedAt: t0}
	bob := Copy{Photo: "photo", Open: "open-bob", Key: testKey("k2")}
	with := func(e entry, others ...entry) entry { e.Others = others; return e }
	for what, c := range map[string]struct {
		mine   entry
		beside map[*Copy]entry
	}{
		"in its own entry, beside a photo key": {with(entry{Key: "mine"}, made), map[*Copy]entry{&danaFrom: lost}},
		"in its own entry, beside Bob's":       {with(entry{Key: "mine"}, made), map[*Copy]entry{&bob: lost}},
		"second in the other entry":            {entry{Key: "mine"}, map[*Copy]entry{&danaFrom: with(lost, made)}},
		"in one of two other entries":          {entry{Key: "mine"}, map[*Copy]entry{&bob: lost, &danaFrom: made}},
		"in one of three other entries":        {entry{Key: "mine"}, map[*Copy]entry{&bob: lost, &danaFrom2: lost, &danaFrom: made}},
	} {
		t.Run(what, func(t *testing.T) {
			for _, names := range [][3]string{{"photo-a", "photo-b", "photo-c"}, {"photo-c", "photo-b", "photo-a"}} { // read in this order
				j, _, dir := open(t)
				put := func(name string, of Copy, e entry) {
					of.mark(&e)
					if err := write(filepath.Join(dir, name+".json"), e, true); err != nil {
						t.Fatal(err)
					}
				}
				c.mine.ExposedAt, c.mine.TouchedAt = t0, t0
				put("photo-d", dana, c.mine)
				i := 0
				for _, of := range []*Copy{&bob, &danaFrom2, &danaFrom} {
					if e, ok := c.beside[of]; ok {
						put(names[i], *of, e)
						i++
					}
				}
				var nk *NeedsNewKeyError
				if _, l, err := acquireCopy(j, dana, false, false); !errors.As(err, &nk) || !nk.Delivered || nk.Output != "/copy.jpg" {
					t.Errorf("%+v %v, want the copy that is there", l, err)
				}
			}
		})
	}
}

// One of the keys of the other entry can have been asked about, and another one not.
func TestEveryKeyOfTheOtherEntryCounts(t *testing.T) {
	mine := entry{Key: "mine", ExposedAt: t0, Beside: []string{"a"}}
	made := func(e entry) entry { e.DeliveredAt = t0; return e }
	for what, c := range map[string]struct {
		other entry
		same  bool
		want  string // the key to ask about
	}{
		"asked about":                      {entry{Key: "a"}, true, ""},
		"asked about, and made":            {made(entry{Key: "a"}), true, ""},
		"it knew of mine":                  {entry{Key: "b", Beside: []string{"mine"}}, true, ""},
		"it knew of mine, and was made":    {made(entry{Key: "b", Beside: []string{"mine"}}), true, "b"},
		"that, and it may be another copy": {made(entry{Key: "b", Beside: []string{"mine"}}), false, ""},
		"not asked about":                  {entry{Key: "b"}, true, "b"},
		"not asked about, maybe another":   {entry{Key: "b"}, false, "b"},
		"one of its keys was not":          {entry{Key: "a", Others: []entry{{Key: "b"}}}, true, "b"},
		"all of its keys were":             {entry{Key: "a", Others: []entry{{Key: "b", Beside: []string{"mine"}}}}, true, ""},
		"it knew of another one, not mine": {entry{Key: "b", Beside: []string{"a"}}, true, "b"},
	} {
		if o, ask := mine.unasked(c.other, c.same); o.Key != c.want || ask != (c.want != "") {
			t.Errorf("%s: %q %v, want %q", what, o.Key, ask, c.want)
		}
	}
}
