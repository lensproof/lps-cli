package journal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// taken is added to the name of an entry that TakeOver has claimed. An earlier lps sign takes no
// lock, so it can write the entry again during the move, and that one must not be removed.
const taken = ".taken"

// MoveError says that entries of an earlier lps may still be in Dir, so nothing must be sent.
type MoveError struct {
	Dir string
	Err error
}

func (e *MoveError) Error() string {
	return fmt.Sprintf("the entries of an earlier lps could not be moved from %s: %v", e.Dir, e.Err)
}

func (e *MoveError) Unwrap() error { return e.Err }

// TakeOver moves the entries and markers of was, the folder of an lps before v0.7.0, to j's, and
// removes was when nothing else is in it. It has nothing to do when there is no such folder. It can
// be run again after it was stopped, and when an earlier lps has used was since. Every error is a
// MoveError.
func (j *Journal) TakeOver(ctx context.Context, was string) error {
	if err := j.takeOver(ctx, was); err != nil {
		return &MoveError{Dir: was, Err: err}
	}
	j.prune()
	return nil
}

func (j *Journal) takeOver(ctx context.Context, was string) error {
	from, err := os.Lstat(was)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	// One folder under two names would lose each entry as its own duplicate.
	if a, err := os.Stat(was); err != nil {
		return err
	} else if b, err := os.Stat(j.dir); err != nil {
		return err
	} else if os.SameFile(a, b) {
		return nil
	}
	if err := usable(was, from); err != nil {
		return err
	}
	// An entry here can be replaced, so nobody else may be writing one.
	unlockHere, err := j.lockCopies(ctx)
	if err != nil {
		return err
	}
	defer unlockHere()
	// The lock of was keeps out an earlier lps copy that is choosing a key.
	unlock, err := (&Journal{dir: was}).lockCopies(ctx)
	if errors.Is(err, fs.ErrNotExist) { // another run has just moved it all
		return nil
	} else if err != nil {
		return err
	}
	defer unlock()
	for more := true; more; {
		if more, err = j.takeAll(was); err != nil {
			return err
		}
	}
	// While anything else is in was, an earlier lps can be waiting for the lock file.
	left, err := os.ReadDir(was)
	if err != nil || len(left) > 1 || len(left) == 1 && left[0].Name() != "copies.lock" {
		return nil
	}
	os.Remove(filepath.Join(was, "copies.lock"))
	parent := filepath.Dir(was)
	if fi, err := os.Lstat(parent); os.Remove(was) == nil && err == nil && fi.IsDir() {
		os.Remove(parent) // which keeps a folder that has anything in it
	}
	return nil
}

// takeAll moves what is in was now. more says that there was something, so there can be more.
func (j *Journal) takeAll(was string) (more bool, err error) {
	files, err := os.ReadDir(was)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	var claimed []string
	for _, f := range files {
		name := strings.TrimSuffix(f.Name(), taken)
		if !strings.HasSuffix(name, ".json") && !strings.HasSuffix(name, ".approved") {
			continue
		}
		if !f.Type().IsRegular() {
			return false, fmt.Errorf("%s is not a regular file", filepath.Join(was, f.Name()))
		}
		more = true
		claim := filepath.Join(was, name+taken)
		if f.Name() == name {
			// One that a stopped run has claimed goes first, and this one the next time.
			if _, err := os.Lstat(claim); err == nil {
				continue
			}
			if err := os.Rename(filepath.Join(was, name), claim); errors.Is(err, fs.ErrNotExist) {
				continue
			} else if err != nil {
				return false, err
			}
		}
		if err := j.take(claim, filepath.Join(j.dir, name)); err != nil {
			return false, err
		}
		claimed = append(claimed, claim)
	}
	// Nothing is removed before it is safe in the new folder, also when the power goes.
	syncDir(j.dir)
	for _, path := range claimed {
		if err := os.Remove(path); err != nil {
			return false, err
		}
	}
	return more, nil
}

// take puts the file at from at to as well. When to exists, the two entries become one there.
func (j *Journal) take(from, to string) error {
	if os.Link(from, to) == nil {
		return nil
	}
	if a, err := os.Lstat(from); err != nil {
		return err
	} else if b, err := os.Lstat(to); err == nil && os.SameFile(a, b) {
		return nil
	}
	raw, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	// The two folders can be on different disks, where a link is not possible.
	if err := writeRaw(to, raw, false); !errors.Is(err, fs.ErrExist) {
		return err
	}
	if strings.HasSuffix(to, ".approved") {
		return nil
	}
	rawHere, err := os.ReadFile(to)
	if err != nil {
		return err
	}
	if bytes.Equal(raw, rawHere) {
		return nil
	}
	there, err := parse(raw)
	if err != nil {
		return damaged(from, to)
	}
	here, err := parse(rawHere)
	if err != nil {
		return damaged(to, from)
	}
	merged, err := json.Marshal(merge(here, there))
	if err != nil || bytes.Equal(merged, rawHere) {
		return err
	}
	return writeRaw(to, merged, true)
}

// damaged keeps both entries: nobody can tell what the damaged one said, and the other one may
// still have a free replay.
func damaged(bad, good string) error {
	return fmt.Errorf("%s is damaged, and %s is an entry for the same file. Remove the damaged one to use the other. If the damaged one was sent, the file can be billed again", bad, good)
}
