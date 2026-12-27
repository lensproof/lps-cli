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
		e.Others = nil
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

// FindCopy gives the ID of c's entry, or a new one when it has none. It holds the journal's lock
// until the returned unlock is called, which is after AcquireCopy, so that two runs for one copy
// share a key. unlock is never nil.
//
// An entry that c's key does not open may be c's. Unless newCopy asks for a new copy anyway, it is
// refused with a NeedsNewKeyError when it may be billed, and when it brought a file and recorded
// does not say that a record of that copy is kept, which says who the copy was for. An entry of the
// same copy with another photo key given, or with none, is refused when it was sent: it is another
// copy to the API, and the same one to whoever asks for it.
func (j *Journal) FindCopy(ctx context.Context, c Copy, recorded func(copyID string) bool, newCopy bool) (id string, unlock func(), err error) {
	unlock, err = j.lockCopies(ctx)
	if err != nil {
		return "", func() {}, err
	}
	files, err := os.ReadDir(j.dir)
	if err != nil {
		return "", unlock, err
	}
	var best entry
	var mine []string // the IDs of c's entries, the one that counts first
	var unclear *NeedsNewKeyError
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
		switch {
		case errors.Is(err, errCorrupt) && name == c.Open && newCopy:
			if err := os.Remove(path); err != nil {
				return "", unlock, err
			}
		case errors.Is(err, errCorrupt):
			unclear = &NeedsNewKeyError{Corrupt: true, File: path}
		case err != nil:
			return "", unlock, err
		case yes && len(mine) == 0:
			best, mine = e, []string{name}
		case yes && e.before(best):
			best, mine = merge(e, best), slices.Insert(mine, 0, name)
		case yes:
			best, mine = merge(best, e), append(mine, name)
		case known && cmp.Or(bare, open) == plain && e.sent():
			e.settle()
			unclear = &NeedsNewKeyError{Key: e.Key, OtherPhotoKey: true, Given: bare != "", Reusable: j.now().Sub(e.ExposedAt) < ReuseWindow, Delivered: !e.DeliveredAt.IsZero(), Output: e.Output, FirstSentAt: e.ExposedAt}
		case !known && c.Key != nil && e.KeyID == c.Key.ID():
			unclear = &NeedsNewKeyError{Corrupt: true, File: path}
		case !known && (e.maybeSent() || !e.DeliveredAt.IsZero() && !recorded(e.CopyID)):
			unclear = &NeedsNewKeyError{Key: e.Key, KeyID: e.KeyID, FirstSentAt: e.ExposedAt}
		}
	}
	if unclear != nil && !newCopy && !best.sent() {
		return "", unlock, unclear
	}
	id = c.Photo + "-" + NewKey()
	if len(mine) > 0 && mine[0] != c.Open {
		id, mine = mine[0], mine[1:]
		if len(mine) > 0 {
			c.mark(&best)
			if err := write(filepath.Join(j.dir, id+".json"), best, true); err != nil {
				return "", unlock, err
			}
		}
	} else if len(mine) > 0 {
		c.mark(&best)
		if err := write(filepath.Join(j.dir, id+".json"), best, false); err != nil {
			return "", unlock, err
		}
	}
	for _, name := range mine {
		if err := os.Remove(filepath.Join(j.dir, name+".json")); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", unlock, err
		}
	}
	return id, unlock, nil
}

// AcquireCopy is Acquire for an ID that FindCopy gave. It takes no lock, as its caller still holds
// the one from FindCopy.
func (j *Journal) AcquireCopy(id string, c Copy, newKey bool) (Lease, error) {
	return j.acquire(id, newKey, c.mark)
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
