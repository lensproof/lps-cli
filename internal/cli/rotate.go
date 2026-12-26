package cli

// lps records rotate moves the records here from one records key to another. It sends nothing,
// and copy files, ids and plain records stay as they are. What is saved with Lens Proof stays
// on the old key.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"

	"github.com/lensproof/lps-cli/internal/api"
	"github.com/lensproof/lps-cli/internal/records"
)

// rotateSkip is a photo's part, or a label, that rotate left as it was.
type rotateSkip struct {
	PhotoID string `json:"photoId"`
	CopyID  string `json:"copyId,omitempty"`
	KeyID   string `json:"keyId"`
	Code    string `json:"code"`
}

func (c *cmd) recordsRotate(ctx context.Context, rf recordsFlags, store records.Store) (map[string]any, *failure) {
	if rf.toKey == "" {
		return nil, fail(exitUsage, "usage", "lps records rotate needs --to-key <new key file>.").hint("Run lps help records.")
	}
	from, f := c.neededKey(rf)
	if f != nil {
		f.Message = "The old key, from --key-file or " + recordsKeyEnv + ". " + f.Message
		return nil, f
	}
	to, f := loadKey(rf.toKey)
	if f != nil {
		f.Message = "The new key, from --to-key. " + f.Message
		return nil, f
	}
	if from.ID() == to.ID() {
		return nil, fail(exitUsage, "usage", "--to-key holds the same key as the old one, key id "+to.ID()+". Nothing was changed.").
			hint("Pass the old key file with --key-file, and the new one with --to-key.")
	}
	// Looked for before the lock, which would make the folder. A link that leads nowhere, as to a
	// disk that is not mounted, is not a missing folder: the lock fails on it.
	if _, err := os.Lstat(store.Dir); errors.Is(err, fs.ErrNotExist) {
		maps.Copy(c.extra, rotateAnswer(store.Dir, from, to, records.Rotation{}))
		return nil, nothingToRotate(store.Dir)
	}
	unlock, f := c.lockStore(ctx, store.HoldStore, "Waiting for the other lps runs that use these records.", "Another lps is still using these records.", "Nothing was changed.")
	if f != nil {
		return nil, f
	}
	defer unlock()

	done, err := store.Rotate(ctx, from, to)
	result := rotateAnswer(store.Dir, from, to, done)
	sealed := fmt.Sprintf("Sealed again to key %s: %d photo record(s) and %d label(s). %d already were.", to.ID(), done.Photos, done.Labels, done.Already)
	ended := rotateFailure(done, err)
	if ended == nil && done.Photos+done.Labels+done.Already == 0 {
		ended = nothingToRotate(store.Dir)
	}
	if ended != nil {
		if !c.asJSON {
			c.note(sealed)
			for _, s := range done.Skipped {
				what := "photo " + s.PhotoID
				if s.CopyID != "" {
					what = "the label of copy " + s.CopyID + " of " + what
				}
				c.note(fmt.Sprintf("Skipped %s: %s: %v.", what, openFailure(s.Err).Code, s.Err))
			}
		}
		maps.Copy(c.extra, result)
		return nil, ended
	}
	if done.Plain > 0 {
		c.note(fmt.Sprintf("%d plain record(s) are not sealed and were left as they are.", done.Plain))
	}
	result["_stderr"] = fmt.Sprintf("%s\n%s should now name %s.\nKeep %s: records saved with Lens Proof, old exports and old backups still need it.\n",
		sealed, recordsKeyEnv, api.Printable(rf.toKey), api.Printable(c.keyPath(rf)))
	return result, nil
}

// nothingToRotate is a failure, because a wrong folder looks the same, and exit 0 would say that
// its records are on the new key.
func nothingToRotate(dir string) *failure {
	return fail(exitRefused, "record_not_found", "There are no sealed records in "+dir+", so nothing was sealed again.").
		hint("Check " + recordsDirEnv + ", and that the disk with your records is there.")
}

func rotateAnswer(dir string, from, to *records.Key, done records.Rotation) map[string]any {
	skipped := []rotateSkip{}
	for _, s := range done.Skipped {
		skipped = append(skipped, rotateSkip{s.PhotoID, s.CopyID, s.KeyID, openFailure(s.Err).Code})
	}
	return map[string]any{"action": "rotate", "folder": dir, "fromKeyId": from.ID(), "toKeyId": to.ID(),
		"photosSealed": done.Photos, "labelsSealed": done.Labels, "alreadySealed": done.Already,
		"plainLeftOut": done.Plain, "skipped": skipped}
}

// rotateFailure is why a rotation did not do every record, or nil when it did.
func rotateFailure(done records.Rotation, err error) *failure {
	const again = "Run the same command again. It goes on from there."
	switch {
	case errors.Is(err, context.Canceled):
		return fail(exitTryLater, "interrupted", "Stopped before every record was sealed again.").hint(again)
	case errors.Is(err, context.DeadlineExceeded):
		return fail(exitTryLater, "deadline_exceeded", "The --timeout ran out before every record was sealed again.").hint(again)
	case err != nil:
		f := storeFailure(err)
		f.Message += " Every record is still whole, and the same command can be run again."
		return f.hint("Fix the folder or the disk first.")
	case len(done.Skipped) == 0:
		return nil
	}
	first := done.Skipped[0].Err
	f := openFailure(first)
	f.Message = fmt.Sprintf("%s not sealed again: %v.", countWere(len(done.Skipped)), first)
	if f.Code == "record_other_key" {
		return f.hint("Run it again with the key file those are sealed to as --key-file.")
	}
	return f.hint("Those are as they were, so keep the old key file.")
}
