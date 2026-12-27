package journal

import (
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
	Bare  string     // Open as it is without a photo key given, when one is given
	Key   RecordsKey // nil without a records key
}

func (c Copy) mark(e *entry) {
	if c.Key == nil {
		e.KeyID, e.Copy = "", c.Open
	} else {
		e.KeyID, e.Copy = c.Key.ID(), c.Key.SealText(c.Open)
	}
}

// is says whether e is c's entry. known is false when e does not open with c's key.
func (c Copy) is(e entry) (yes, known bool) {
	if e.KeyID == "" {
		return e.Copy == c.Open, true
	}
	if c.Key == nil || e.KeyID != c.Key.ID() {
		return false, false
	}
	open, ok := c.Key.OpenText(e.Copy)
	return open == c.Open, ok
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

// lockCopies keeps other runs from finding or making a copy's entry until unlock is called.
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

// FindCopy gives the ID of c's entry, or a new one when it has none. It holds the lock on copies
// until the returned unlock is called, which is after AcquireCopy, so that two runs for one copy
// share a key. unlock is never nil.
//
// An entry that c's key does not open may be c's. Unless newCopy asks for a new copy anyway, it is
// refused with a NeedsNewKeyError when it may be billed, and when it brought a file and recorded
// does not say that a record of that copy is kept, which says who the copy was for. An entry of the
// same copy without a photo key given is refused in the same way, because it is another copy to the
// API and the same one to whoever asks for it.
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
	for _, f := range files {
		name, isEntry := strings.CutSuffix(f.Name(), ".json")
		if !isEntry || name != c.Open && name != c.Bare && !strings.HasPrefix(name, c.Photo+"-") {
			continue
		}
		path := filepath.Join(j.dir, f.Name())
		e, err := read(path)
		if errors.Is(err, fs.ErrNotExist) { // another run has just pruned it
			continue
		}
		yes, known := c.is(e)
		bare := false
		if c.Bare != "" && !yes {
			bare, _ = Copy{Open: c.Bare, Key: c.Key}.is(e)
		}
		switch name { // left by an lps before v0.5.0
		case c.Open:
			yes, known = true, true
		case c.Bare:
			bare = true
		}
		switch {
		case errors.Is(err, errCorrupt) && name == c.Open && newCopy:
			if err := os.Remove(path); err != nil {
				return "", unlock, err
			}
		case errors.Is(err, errCorrupt):
			unclear = &NeedsNewKeyError{Corrupt: true, File: path}
		case err != nil:
			return "", unlock, err
		case yes && (len(mine) == 0 || e.before(best)):
			best, mine = e, slices.Insert(mine, 0, name)
		case yes:
			mine = append(mine, name)
		case bare && e.sent():
			unclear = &NeedsNewKeyError{Key: e.Key, Bare: true, Delivered: !e.DeliveredAt.IsZero(), Output: e.Output, FirstSentAt: e.ExposedAt}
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

// AcquireCopy is Acquire for an ID that FindCopy gave.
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
