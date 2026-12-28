package journal

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// RecordsKey seals a text so that only its holder can open it.
type RecordsKey interface {
	ID() string
	SealText(text string) string
	OpenText(sealed string) (text string, ok bool)
}

// Copy says which marked copy an entry is for. Who the copy is for is part of Open, and a guess at
// that can be checked against a hash. So the entry's file has a random name, and the entry holds
// Open sealed to the records key. Without one it holds Open as it is, for whoever can read it.
type Copy struct {
	Photo string     // the ID of the photo, which the file names of its copies start with
	Open  string     // the ID of the copy itself, which was its file name before v0.5.0
	Bare  string     // Open as it is without a photo key given. Empty when none is given
	Key   RecordsKey // nil without a records key
}

// text is what an entry holds: Open, and Bare after a space when a photo key is given.
func (c Copy) text() string {
	if c.Bare == "" {
		return c.Open
	}
	return c.Open + " " + c.Bare
}

func (c Copy) mark(e *entry) {
	if c.Key == nil {
		e.KeyID, e.Copy = "", c.text()
	} else {
		e.KeyID, e.Copy = c.Key.ID(), c.Key.SealText(c.text())
	}
}

// read gives what e holds. known is false when it does not open with c's key.
func (c Copy) read(e entry) (open, bare string, known bool) {
	text := e.Copy
	if e.KeyID != "" {
		if c.Key == nil || e.KeyID != c.Key.ID() {
			return "", "", false
		}
		if text, known = c.Key.OpenText(e.Copy); !known {
			return "", "", false
		}
	}
	open, bare, _ = strings.Cut(text, " ")
	return open, bare, true
}

func (e entry) sent() bool { return e.maybeSent() || !e.DeliveredAt.IsZero() }

// unasked gives a send in other that nobody was asked about, when e may be sent again beside it. When
// the key of one is Beside the other, lps saw both, and asked if it had to. But when other is the same
// copy, and was made after e was given up, it is the one to use. A send that made this same copy comes
// before the others.
func (e entry) unasked(other entry, same bool) (found entry, ask bool) {
	for _, o := range append([]entry{other}, other.Others...) {
		chosen := o.ChosenOver == e.Key || slices.Contains(o.Unanswered, e.Key) // and nobody knows whether the API took it
		if slices.Contains(e.Beside, o.Key) && !chosen {
			continue
		}
		if same && !o.DeliveredAt.IsZero() {
			return o, true
		}
		if !ask && (chosen || !slices.Contains(o.Beside, e.Key)) {
			found, ask = o, true
		}
	}
	return found, ask
}

// all gives every key of e as an entry of its own, the one that counts first. As in Others, none has a Copy.
func (e entry) all() []entry {
	own := e
	own.Others, own.Copy, own.KeyID, own.Gone = nil, "", "", nil
	return append([]entry{own}, e.Others...)
}

// holding is e with the sends of list, the one that counts first.
func (e entry) holding(list []entry) entry {
	top := list[0]
	top.Copy, top.KeyID, top.Gone, top.Others = e.Copy, e.KeyID, e.Gone, list[1:]
	return top
}

// counts is e once the API may have taken the send of a key that the user chose. The key goes before the one that
// it was chosen over. A newer one that has replaced that one since stays first.
func (e entry) counts(key string) entry {
	list := e.all()
	i := slices.IndexFunc(list, func(o entry) bool { return o.Key == key })
	chosen := list[i]
	list = slices.Delete(list, i, i+1)
	over := slices.IndexFunc(list, func(o entry) bool { return o.Key == chosen.ChosenOver })
	chosen.ChosenOver, chosen.Unanswered = "", nil
	if over >= 0 {
		i = min(i, over)
	}
	if i > 0 {
		for _, o := range list[i:] {
			chosen.besides(o.Key)
		}
		return e.holding(slices.Insert(list, i, chosen))
	}
	chosen.Copy, chosen.KeyID, chosen.Gone = e.Copy, e.KeyID, e.Gone
	if len(list) > 0 {
		chosen.takesOver(e.holding(list))
	}
	return chosen
}

// takesOver makes e, whose key the user chose or asked for, the one that counts instead of old.
func (e *entry) takesOver(old entry) {
	kept := old.kept(nil)
	e.replaces(kept)
	e.Gone = old.Gone
	for _, o := range old.all() {
		if o.settle(); o.sent() && !slices.ContainsFunc(kept, func(k entry) bool { return k.Key == o.Key }) {
			e.Gone = append(e.Gone, goneKey{o.Key, o.ExposedAt, o.AgeUnknown})
		}
	}
	for _, o := range e.Gone {
		e.besides(o.Key)
	}
}

func (e *entry) besides(key string) {
	if !slices.Contains(e.Beside, key) {
		e.Beside = append(e.Beside, key)
	}
}

// kept are the sends of e that count after a new key is asked for: the last one, the ones before it while
// each later one waits for its answer, the newest that was delivered, and each one that nobody was asked about
// beside another send. near are the sends of other entries that may be of the same copy.
func (e entry) kept(near []entry) (kept []entry) {
	own := e.all()
	newest := slices.IndexFunc(own, func(o entry) bool { return !o.DeliveredAt.IsZero() })
	waiting := true // for the answer of every newer one: they can all be refused yet
	for i, o := range own {
		unasked := slices.ContainsFunc(slices.Concat(own, near), func(k entry) bool {
			_, ask := k.unasked(o, false)
			return ask && k.Key != o.Key
		})
		if o.sent() && (waiting || i == newest || unasked) {
			kept = append(kept, o)
		}
		waiting = waiting && o.ExposedAt.IsZero() && o.DeliveredAt.IsZero()
	}
	return kept
}

// replaces puts the sends that e takes the place of in its Others. The user chose e's key, so no question
// about them is left.
func (e *entry) replaces(kept []entry) {
	e.Others = kept
	for _, o := range kept {
		e.besides(o.Key)
	}
}

// before says which of two entries for one copy counts. One that was never billed gives way to one
// that was sent. Of two that were sent the newer one is what was asked for last, with --new-copy.
func (e entry) before(other entry) bool {
	if e.sent() != other.sent() {
		return e.sent()
	}
	if !e.TouchedAt.Equal(other.TouchedAt) {
		return e.TouchedAt.After(other.TouchedAt)
	}
	return !e.DeliveredAt.IsZero() // of the same moment, the one that sends nothing
}

// merge makes one entry of two for the same file or copy, where a is the one in the state folder when
// b comes from the old one. The one that counts stays, and nothing
// that a send left in the other one is lost: a later refusal of the first must not make a file that
// was billed look like one that never was.
func merge(a, b entry) entry {
	var all []entry
	for _, e := range slices.Concat([]entry{a, b}, a.Others, b.Others) {
		e.Others, e.Gone = nil, nil
		if i := slices.IndexFunc(all, func(o entry) bool { return o.Key == e.Key }); i < 0 {
			all = append(all, e)
		} else if e.before(all[i]) {
			all[i] = e.with(all[i])
		} else {
			all[i] = all[i].with(e)
		}
	}
	slices.SortStableFunc(all, func(x, y entry) int {
		switch first, second := x.before(y), y.before(x); {
		case first && !second:
			return -1
		case second && !first:
			return 1
		}
		return 0
	})
	top := all[0]
	if top.Copy == "" { // it was one of the Others
		top.Copy, top.KeyID = a.Copy, a.KeyID
	}
	for _, e := range all[1:] {
		if e.sent() {
			e.Copy, e.KeyID = "", ""
			top.Others = append(top.Others, e)
		}
	}
	for _, g := range slices.Concat(a.Gone, b.Gone) {
		if !slices.ContainsFunc(all, func(o entry) bool { return o.Key == g.Key }) && !slices.Contains(top.Gone, g) {
			top.Gone = append(top.Gone, g)
		}
	}
	return top
}

// with adds what other, an entry with the same key that gives way to e, knows of its sends.
func (e entry) with(other entry) entry {
	if !other.sent() {
		return e
	}
	for _, at := range []time.Time{e.PendingAt, other.PendingAt, other.ExposedAt} {
		if !at.IsZero() && (e.ExposedAt.IsZero() || at.Before(e.ExposedAt)) {
			e.ExposedAt = at
		}
	}
	if e.DeliveredAt.IsZero() {
		e.DeliveredAt, e.Output, e.Once, e.CopyID = other.DeliveredAt, other.Output, other.Once, other.CopyID
	}
	e.Starter = e.Starter || other.Starter
	e.AgeUnknown = e.AgeUnknown && other.AgeUnknown
	return e
}

// lockCopies keeps other runs from writing an entry until unlock is called. It is the lock for
// every entry, not only for the copies it is named for. An older lps takes the same file, for
// copies only.
func (j *Journal) lockCopies(ctx context.Context) (unlock func(), err error) {
	f, err := os.OpenFile(filepath.Join(j.dir, "copies.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { f.Close() }, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			f.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// Found is where the entry of a copy is, or will be, and the keys of the other sent entries of its
// photo. kept are the sends of the entry itself that count after a new copy is asked for.
type Found struct {
	ID     string
	beside []string
	kept   []entry
}

// FindCopy finds c's entry, or gives a new ID when it has none. It holds the journal's lock
// until the returned unlock is called, which is after AcquireCopy, so that two runs for one copy
// share a key. unlock is never nil.
//
// An entry that c's key does not open may be c's. Unless newCopy asks for a new copy anyway, it is
// refused with a NeedsNewKeyError when it may be billed, and when it brought a file and recorded
// does not say that a record of that copy is kept, which says who the copy was for. An entry of the
// same copy with another photo key given, or with none, is refused when it was sent: it is another
// copy to the API, and the same one to whoever asks for it.
//
// When c's own entry may be billed, or may never have arrived, it is refused beside such an entry that
// nobody was asked about.
func (j *Journal) FindCopy(ctx context.Context, c Copy, recorded func(copyID string) bool, newCopy bool) (found Found, unlock func(), err error) {
	unlock, err = j.lockCopies(ctx)
	if err != nil {
		return found, func() {}, err
	}
	files, err := os.ReadDir(j.dir)
	if err != nil {
		return found, unlock, err
	}
	var best entry
	var mine []string // the IDs of c's entries, the one that counts first
	var unclear *NeedsNewKeyError
	type neighbor struct {
		entry
		same bool // the same copy for sure, and not only maybe
	}
	var beside []neighbor // the sent entries that may be for c
	plain := cmp.Or(c.Bare, c.Open)
	for _, f := range files {
		name, isEntry := strings.CutSuffix(f.Name(), ".json")
		if !isEntry || name != c.Open && name != plain && !strings.HasPrefix(name, c.Photo+"-") {
			continue
		}
		path := filepath.Join(j.dir, f.Name())
		e, err := read(path)
		if errors.Is(err, fs.ErrNotExist) { // another run has just pruned it
			continue
		}
		open, bare, known := c.read(e)
		if name == c.Open || name == plain { // left by an lps before v0.5.0
			open, bare, known = name, "", true
		}
		yes := known && open == c.Open
		same := known && !yes && cmp.Or(bare, open) == plain
		if err == nil && e.sent() && !yes {
			for _, o := range e.all() {
				found.beside = append(found.beside, o.Key)
			}
			if same || !known {
				beside = append(beside, neighbor{e, same})
			}
		}
		switch {
		case errors.Is(err, errCorrupt) && name == c.Open && newCopy:
			if err := os.Remove(path); err != nil {
				return found, unlock, err
			}
		case errors.Is(err, errCorrupt):
			unclear = &NeedsNewKeyError{Corrupt: true, File: path}
		case err != nil:
			return found, unlock, err
		case yes && len(mine) == 0:
			best, mine = e, []string{name}
		case yes && e.before(best):
			best, mine = merge(e, best), slices.Insert(mine, 0, name)
		case yes:
			best, mine = merge(best, e), append(mine, name)
		case same && e.sent():
			e.settle()
			unclear = &NeedsNewKeyError{Key: e.Key, OtherPhotoKey: true, Given: bare != "", Reusable: Reusable(e.ExposedAt, j.now()), Delivered: !e.DeliveredAt.IsZero(), Output: e.Output, FirstSentAt: e.ExposedAt}
		case !known && c.Key != nil && e.KeyID == c.Key.ID():
			unclear = &NeedsNewKeyError{Corrupt: true, File: path}
		case !known && (e.maybeSent() || !e.DeliveredAt.IsZero() && !recorded(e.CopyID)):
			unclear = &NeedsNewKeyError{Key: e.Key, KeyID: e.KeyID, FirstSentAt: e.ExposedAt}
		}
	}
	if unclear != nil && !newCopy && !best.sent() {
		return found, unlock, unclear
	}
	made := slices.ContainsFunc(best.Others, func(o entry) bool {
		o, ask := best.unasked(o, true)
		return ask && !o.DeliveredAt.IsZero()
	})
	if best.maybeSent() && !newCopy && !made { // acquire says where a copy in Others is
		var question *NeedsNewKeyError
		for _, n := range beside {
			o, ask := best.unasked(n.entry, n.same)
			if !ask {
				continue
			}
			found.ID = mine[0]
			if n.same && !o.DeliveredAt.IsZero() {
				return found, unlock, &NeedsNewKeyError{Key: o.Key, Delivered: true, Output: o.Output, FirstSentAt: o.ExposedAt}
			}
			if question != nil {
				continue
			}
			best.settle()
			question = &NeedsNewKeyError{Key: best.Key, TwoKeys: true, FirstSentAt: best.ExposedAt}
			if !n.same && (c.Key == nil || n.KeyID != c.Key.ID()) {
				question.OtherKeyID = n.KeyID
			}
		}
		if question != nil {
			return found, unlock, question
		}
	}
	var near []entry
	for _, n := range beside {
		near = append(near, n.all()...)
	}
	found.kept = best.kept(near)
	id := c.Photo + "-" + NewKey()
	if len(mine) > 0 && mine[0] != c.Open {
		id, mine = mine[0], mine[1:]
		if len(mine) > 0 {
			c.mark(&best)
			if err := write(filepath.Join(j.dir, id+".json"), best, true); err != nil {
				return found, unlock, err
			}
		}
	} else if len(mine) > 0 {
		c.mark(&best)
		if err := write(filepath.Join(j.dir, id+".json"), best, false); err != nil {
			return found, unlock, err
		}
	}
	for _, name := range mine {
		if err := os.Remove(filepath.Join(j.dir, name+".json")); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return found, unlock, err
		}
	}
	found.ID = id
	return found, unlock, nil
}

// AcquireCopy is Acquire for what FindCopy found. It takes no lock, as its caller still holds the one
// from FindCopy. With newKey the new entry keeps the sends that still count. When the API refuses the new
// copy, the last of them is what a rerun is about, and a rerun of a copy beside this one still knows of them all.
func (j *Journal) AcquireCopy(found Found, c Copy, newKey bool) (Lease, error) {
	return j.acquire(found.ID, newKey, func(e *entry) {
		c.mark(e)
		if !e.ExposedAt.IsZero() {
			return // an entry that was beside this one can be one of its Others by now
		}
		e.Beside = found.beside // no send of this key counts yet, so FindCopy has asked about these
		if newKey {
			e.replaces(found.kept)
		}
	})
}

// Reseal seals the entries of copies that were sealed to from to another key, and says how many.
// It can be run again after it was stopped. An entry that does not open stays as it is.
func (j *Journal) Reseal(ctx context.Context, from, to RecordsKey) (moved int, err error) {
	unlock, err := j.lockCopies(ctx)
	if err != nil {
		return 0, err
	}
	defer unlock()
	files, err := os.ReadDir(j.dir)
	if err != nil {
		return 0, err
	}
	for _, f := range files {
		if !strings.HasSuffix(f.Name(), ".json") {
			continue
		}
		path := filepath.Join(j.dir, f.Name())
		e, err := read(path)
		if err != nil || e.KeyID != from.ID() {
			continue
		}
		if open, ok := from.OpenText(e.Copy); ok {
			e.KeyID, e.Copy = to.ID(), to.SealText(open)
			if err := write(path, e, true); err != nil {
				return moved, err
			}
			moved++
		}
	}
	return moved, nil
}
