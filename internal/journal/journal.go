// Package journal decides which Idempotency-Key a file is signed with, before any byte is
// sent, so a rerun after a lost answer, a crash, or a timeout reaches the API with the key it
// already holds instead of a new one that would be billed again.
//
// It follows the API's published key rules (https://sign.lensproof.app/docs/limits):
//   - A key binds at its first admitted request and lives 24 hours from that admission.
//   - A billed key has one free replay; after that the API refuses it.
//   - A refusal before admission (bad key, paused organization, bad header, rate limit)
//     leaves the key as it was.
//   - Starter workspaces ignore the key, so every admitted request is a new signature.
//
// The CLI cannot see when the API admitted a request, so it counts the 24 hours from the
// first send that might have been admitted, less a margin for clock skew and upload time.
// Past that point a rerun could be billed as a fresh request, so the journal refuses it
// (NeedsNewKeyError) and the caller has to ask for a new key on purpose. It refuses too when the
// newest key may never have arrived and an older one may have been billed.
package journal

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

const (
	// TTL is how long the API keeps a key, from the request it admitted.
	TTL = 24 * time.Hour
	// ReuseWindow is how long after the first possibly admitted send the journal reuses a key.
	ReuseWindow = TTL - time.Hour
	// PruneAfter is how long an entry is kept after its last use, so a rerun days later
	// still learns that the file was delivered.
	PruneAfter = 30 * 24 * time.Hour
	// lockWait is how long a write waits for the lock that another run holds.
	lockWait = 10 * time.Second
)

type Journal struct {
	dir  string
	now  func() time.Time
	wait time.Duration // for the lock, in place of lockWait. Tests shorten it.
}

// Lease is the key to send. Reused says it came from an earlier run.
type Lease struct {
	Key    string
	Reused bool
	// Exposed says an earlier send of this key may have been billed.
	Exposed bool
	// ExposedAt is the first of those sends, zero when there is none.
	ExposedAt time.Time
}

// NeedsNewKeyError says that sending this file again could be billed, so the caller has to
// ask for a new key on purpose.
type NeedsNewKeyError struct {
	Key       string
	Delivered bool
	Starter   bool
	Corrupt   bool
	// File is a damaged entry that may be this copy's.
	File string
	// KeyID is the records key that an entry of this photo was made with, when it is not the one
	// in use, so that the entry may be this copy's.
	KeyID string
	// OtherPhotoKey says that the entry is of the same copy, with another photo key given or with
	// none. Given says that it had one, and Reusable that its key can still be sent for free.
	OtherPhotoKey, Given, Reusable bool
	Output                         string
	FirstSentAt                    time.Time
	// TwoKeys says that Key may never have arrived, and that an older key may have been billed. Fresh
	// are those of them, the newest first, that the API still replays for free if they were billed. When
	// one of them was delivered, the error is about that key: Delivered is set, and TwoKeys is not.
	TwoKeys bool
	Fresh   []string
	// Ahead says that FirstSentAt lies ahead, so the clock was set back since.
	Ahead bool
	// AgeUnknown says that the user chose Key, so it can have been sent elsewhere before FirstSentAt.
	AgeUnknown bool
	// OtherKeyID is the records key of the other entry, when that one does not open and so may be for
	// another copy.
	OtherKeyID string
}

func (e *NeedsNewKeyError) Error() string {
	switch {
	case e.OtherKeyID != "":
		return "it was sent before, and so was a copy of this photo made with another records key, key id " + e.OtherKeyID + ". That one may be the same copy, and lps cannot tell which of them was billed"
	case e.File != "":
		return "an entry for a copy of this photo is damaged, so lps cannot tell whether it is this copy: " + e.File
	case e.Corrupt:
		return "the journal entry for this file is unreadable"
	case e.KeyID != "":
		return "an earlier copy of this photo was made with another records key, key id " + e.KeyID + ", so lps cannot tell whether it is this one"
	case e.TwoKeys:
		return "it was sent with more than one Idempotency-Key, and lps cannot tell which of them was billed"
	case e.OtherPhotoKey:
		return "the same copy was asked for before with another photo key, or with none, and may have been billed"
	case e.Starter:
		return "this file was signed by a starter workspace, which bills every request"
	case e.Delivered:
		return "this file's signature was delivered and its key's free replay window has passed"
	case e.AgeUnknown:
		return "it was sent with a key that you gave, and lps cannot tell when that key was first used"
	case e.Ahead:
		return "by this computer's clock, the time when this file's key was sent is still to come, so lps cannot tell how old the key is"
	default:
		return "this file's key was sent more than a day ago and the API may treat it as new"
	}
}

type entry struct {
	Key string `json:"idempotencyKey"`
	// ExposedAt is the first send that may have been admitted. Zero while every send was
	// refused before admission.
	ExposedAt time.Time `json:"exposedAt,omitzero"`
	// PendingAt is a send whose outcome is not recorded yet. A crash leaves it set, and the
	// next run counts it as possibly admitted.
	PendingAt   time.Time `json:"pendingAt,omitzero"`
	DeliveredAt time.Time `json:"deliveredAt,omitzero"`
	Output      string    `json:"output,omitempty"`
	Starter     bool      `json:"starter,omitempty"`
	// Once marks a delivery that no rerun repeats: a replayed copy is a different copy.
	Once bool `json:"once,omitempty"`
	// Copy and KeyID say which marked copy this is for, as Copy.mark writes them.
	Copy      string    `json:"copy,omitempty"`
	KeyID     string    `json:"recordsKeyId,omitempty"`
	CopyID    string    `json:"copyId,omitempty"` // of the copy that was delivered
	TouchedAt time.Time `json:"touchedAt"`
	// Others are sent entries with other keys that gave way to this one, the one that counts first.
	// A key that the user asked for keeps only those that entry.kept names.
	// They have no Copy, which is the same as here.
	Others []entry `json:"others,omitempty"`
	// Beside are the keys of the other sends of the same photo that were there when this key was
	// first sent. lps saw them, and asked about each one that it could not tell from this copy,
	// unless a record is kept of it, which says who it is for.
	Beside []string `json:"beside,omitempty"`
	// ChosenOver is set while a send of a key that the user chose has no outcome yet. It is the key that
	// counted until then, and still does when the API refuses the send. entry.counts takes it away.
	ChosenOver string `json:"chosenOver,omitempty"`
	// Unanswered are the keys that it was chosen over by runs that died in such a send. A refusal of a later
	// send does not settle those.
	Unanswered []string `json:"unanswered,omitempty"`
	// AgeUnknown marks a key that the user chose and lps had not seen. It can have been sent elsewhere before.
	AgeUnknown bool `json:"ageUnknown,omitempty"`
	// Gone are the sent keys that this entry no longer holds. The API still counts their age.
	Gone []goneKey `json:"gone,omitempty"`
}

type goneKey struct {
	Key        string    `json:"idempotencyKey"`
	ExposedAt  time.Time `json:"exposedAt"`
	AgeUnknown bool      `json:"ageUnknown,omitempty"`
}

// settle folds a send with no recorded outcome into ExposedAt.
func (e *entry) settle() {
	if !e.PendingAt.IsZero() && (e.ExposedAt.IsZero() || e.PendingAt.Before(e.ExposedAt)) {
		e.ExposedAt = e.PendingAt
	}
	e.PendingAt = time.Time{}
}

func (e entry) maybeSent() bool {
	return e.DeliveredAt.IsZero() && (!e.ExposedAt.IsZero() || !e.PendingAt.IsZero())
}

// ID names a file's entry: the API origin and the file's bytes.
func ID(origin string, data []byte) string {
	h := sha256.New()
	h.Write([]byte(origin))
	h.Write([]byte{0})
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil))
}

// Open uses dir, creating it readable by this user only when it does not exist, and removes
// entries untouched for PruneAfter.
func Open(dir string, now func() time.Time) (*Journal, error) {
	fi, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			return nil, err
		}
		if fi, err = os.Lstat(dir); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	if err := usable(dir, fi); err != nil {
		return nil, err
	}
	j := &Journal{dir: dir, now: now}
	j.prune()
	return j, nil
}

// usable says why the entries in dir cannot be trusted, if they cannot.
func usable(dir string, fi fs.FileInfo) error {
	switch {
	case !fi.IsDir():
		return fmt.Errorf("%s is not a folder", dir)
	case runtime.GOOS != "windows" && fi.Mode().Perm()&0o022 != 0:
		// Another user could plant entries or symlinks in a shared folder.
		return fmt.Errorf("%s can be written by other users; use a folder only you can write", dir)
	case runtime.GOOS != "windows" && !ownedByMe(fi):
		return fmt.Errorf("%s belongs to another user; use a folder of your own", dir)
	}
	return nil
}

// prune removes entries and approved markers unused for PruneAfter. An unreadable one goes by
// its file time, so a corrupt file does not stay forever. It holds the lock, so that no run writes
// an entry between the look at its age and its removal. When the lock is not free, a later run
// prunes.
func (j *Journal) prune() {
	noWait, cancel := context.WithCancel(context.Background())
	cancel()
	unlock, err := j.lockCopies(noWait)
	if err != nil {
		return
	}
	defer unlock()
	names, _ := filepath.Glob(filepath.Join(j.dir, "*.json"))
	markers, _ := filepath.Glob(filepath.Join(j.dir, "*.approved"))
	for _, p := range append(names, markers...) {
		fi, err := os.Lstat(p)
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		last := fi.ModTime()
		if strings.HasSuffix(p, ".json") {
			if e, err := read(p); err == nil {
				last = e.TouchedAt
			}
		} else if raw, err := os.ReadFile(p); err == nil {
			if at, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(string(raw))); err == nil {
				last = at
			}
		}
		if j.now().Sub(last) > PruneAfter {
			os.Remove(p)
		}
	}
}

// Acquire returns the key to send for id and records the send as pending. newKey replaces any
// entry with a freshly minted key, and keeps the sends that still count: when the API refuses the new
// key, the last of them is what a rerun is about. Without the lock it gives no key, and when ctx has
// ended it records nothing, since the send would not happen.
func (j *Journal) Acquire(ctx context.Context, id string, newKey bool) (lease Lease, err error) {
	err = j.locked(ctx, id, func(path string) error {
		mark := func(*entry) {}
		if old, err := read(path); newKey && err == nil {
			mark = func(e *entry) { e.takesOver(old) }
		}
		lease, err = j.acquire(id, newKey, mark)
		return err
	})
	return lease, err
}

// FirstSent is when key was first sent for id, as far as lps knows, and zero when it does not.
func (j *Journal) FirstSent(id, key string) time.Time {
	if path, err := j.path(id); err == nil {
		e, _ := read(path)
		for _, o := range e.all() {
			if o.settle(); o.Key == key {
				return o.ExposedAt
			}
		}
		for _, o := range e.Gone {
			if o.Key == key {
				return o.ExposedAt
			}
		}
	}
	return time.Time{}
}

// Sending records a send of a key that the user chose. Until its outcome is known, the entry's key still counts,
// and what is known of the chosen key's sends stays.
func (j *Journal) Sending(ctx context.Context, id, key string) error {
	return j.locked(ctx, id, func(path string) error {
		old, err := read(path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		now := j.now().UTC()
		list := old.all()
		i := slices.IndexFunc(list, func(o entry) bool { return o.Key == key })
		if i < 0 {
			e := entry{Key: key, AgeUnknown: true}
			if g := slices.IndexFunc(old.Gone, func(o goneKey) bool { return o.Key == key }); g >= 0 {
				e = entry{Key: key, ExposedAt: old.Gone[g].ExposedAt, AgeUnknown: old.Gone[g].AgeUnknown}
				old.Gone = slices.Delete(old.Gone, g, g+1)
			}
			if i = len(list); !old.sent() {
				list, i = nil, 0
			}
			list = append(list, e)
		}
		list[i].settle()
		list[i].PendingAt, list[i].TouchedAt, list[0].TouchedAt = now, now, now
		if over := list[i].ChosenOver; over != "" && !slices.Contains(list[i].Unanswered, over) {
			list[i].Unanswered = append(list[i].Unanswered, over)
		}
		if list[i].ChosenOver = ""; i > 0 {
			list[i].ChosenOver = list[0].Key
		}
		return write(path, old.holding(list), true)
	})
}

// locked runs do on id's entry under the lock, unless ctx has ended by then.
func (j *Journal) locked(ctx context.Context, id string, do func(path string) error) error {
	unlock, err := j.lockSoon(ctx)
	if err != nil {
		return fmt.Errorf("could not lock the journal: %w", err)
	}
	defer unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	path, err := j.path(id)
	if err != nil {
		return err
	}
	return do(path)
}

// Reusable says whether a key that was first sent at is still sent again at now. A send that lies ahead means
// that the clock was set back since, so nobody knows how old it is.
func Reusable(at, now time.Time) bool {
	age := now.Sub(at)
	return age < ReuseWindow && age > ReuseWindow-TTL
}

func (j *Journal) acquire(id string, newKey bool, mark func(*entry)) (Lease, error) {
	path, err := j.path(id)
	if err != nil {
		return Lease{}, err
	}
	now := j.now().UTC()
	if newKey {
		return j.mint(id, path, now, true, mark)
	}
	e, err := read(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return j.mint(id, path, now, false, mark)
	case errors.Is(err, errCorrupt):
		return Lease{}, &NeedsNewKeyError{Corrupt: true}
	case err != nil:
		return Lease{}, err
	}
	e.settle()
	if e.Once && !e.DeliveredAt.IsZero() {
		return Lease{}, &NeedsNewKeyError{Key: e.Key, Delivered: true, Output: e.Output, FirstSentAt: e.ExposedAt}
	}
	if e.Starter && !e.ExposedAt.IsZero() {
		return Lease{}, &NeedsNewKeyError{Key: e.Key, Delivered: !e.DeliveredAt.IsZero(), Starter: true, Output: e.Output, FirstSentAt: e.ExposedAt}
	}
	if e.maybeSent() && slices.ContainsFunc(e.Others, func(o entry) bool { _, ask := e.unasked(o, true); return ask }) {
		return Lease{}, j.twoKeys(e)
	}
	if e.AgeUnknown && !e.sent() { // the API refused it, so it is not this file's key
		return j.mint(id, path, now, true, func(n *entry) { mark(n); n.Gone = e.Gone })
	}
	if !e.ExposedAt.IsZero() && (e.AgeUnknown || !Reusable(e.ExposedAt, now)) {
		nk := j.twoKeys(e)
		if nk.Delivered || slices.ContainsFunc(nk.Fresh, func(key string) bool { return key != e.Key }) {
			return Lease{}, nk // there is a file, or another key that can still be free
		}
		return Lease{}, &NeedsNewKeyError{Key: e.Key, FirstSentAt: e.ExposedAt, Ahead: e.ExposedAt.After(now), AgeUnknown: e.AgeUnknown}
	}
	e.PendingAt, e.TouchedAt = now, now
	mark(&e)
	if err := write(path, e, true); err != nil {
		return Lease{}, err
	}
	return Lease{Key: e.Key, Reused: true, Exposed: !e.ExposedAt.IsZero(), ExposedAt: e.ExposedAt}, nil
}

// twoKeys is the question about e, which was maybe sent, as its Others were. If e's key never
// arrived, sending it is a new, billed request, and one of the others can have been billed already.
func (j *Journal) twoKeys(e entry) *NeedsNewKeyError {
	nk := &NeedsNewKeyError{Key: e.Key, TwoKeys: true, FirstSentAt: e.ExposedAt}
	for _, o := range append([]entry{e}, e.Others...) {
		if !o.DeliveredAt.IsZero() {
			nk = &NeedsNewKeyError{Key: o.Key, Delivered: true, Output: o.Output, FirstSentAt: o.ExposedAt}
		}
		if o.settle(); !o.Starter && Reusable(o.ExposedAt, j.now()) {
			nk.Fresh = append(nk.Fresh, o.Key)
		}
		if nk.Delivered {
			break
		}
	}
	return nk
}

// mint writes a new entry. Without replace it creates the entry only if none exists, so two
// runs that start together share the first one's key.
func (j *Journal) mint(id, path string, now time.Time, replace bool, mark func(*entry)) (Lease, error) {
	e := entry{Key: NewKey(), PendingAt: now, TouchedAt: now}
	mark(&e)
	err := write(path, e, replace)
	if !replace && errors.Is(err, fs.ErrExist) {
		return j.acquire(id, false, mark)
	}
	if err != nil {
		return Lease{}, err
	}
	return Lease{Key: e.Key}, nil
}

// MaybeSent says that an earlier run's send may have been admitted and no file came of it. A send
// the API refused before admission made nothing, so it does not count.
func (j *Journal) MaybeSent(id string) bool {
	path, err := j.path(id)
	if err != nil {
		return false
	}
	e, err := read(path)
	return err == nil && e.maybeSent()
}

// Outcome records how the pending send of key ended. maybeAdmitted is false only when the API
// answered with a refusal that comes before admission. Such a refusal is not recorded without the
// lock: the entry then stays "maybe sent", which bills nothing.
func (j *Journal) Outcome(id, key string, maybeAdmitted bool) error {
	return j.update(id, key, maybeAdmitted, func(e *entry) {
		if maybeAdmitted {
			e.settle()
		}
		e.PendingAt = time.Time{}
	})
}

// Delivered records that the signed file was written to output. starter says the API
// answered for a starter workspace, which bills every request.
func (j *Journal) Delivered(id, key, output string, starter bool) error {
	return j.update(id, key, true, func(e *entry) {
		e.settle()
		e.DeliveredAt, e.Output, e.Starter = j.now().UTC(), output, starter
	})
}

// MarkStarter records that id's key belongs to a starter workspace, which bills every
// admitted request, after a send that may have been admitted.
// ApprovedFor is how long a remembered "approved" answer counts. An approved organization never
// returns to the starter tier, so this only bounds how long a stale file is trusted.
const ApprovedFor = 24 * time.Hour

// Approved says usage answered "approved" for this id (origin and key ID) within ApprovedFor.
// "trial" is never remembered, so an organization approved since then works at once.
func (j *Journal) Approved(id string) bool {
	path, err := j.path(id)
	if err != nil {
		return false
	}
	path = strings.TrimSuffix(path, ".json") + ".approved"
	if fi, err := os.Lstat(path); err != nil || !fi.Mode().IsRegular() {
		return false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	at, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(string(raw)))
	if err != nil {
		return false
	}
	age := j.now().Sub(at)
	return age >= 0 && age < ApprovedFor
}

// MarkApproved remembers an "approved" usage answer for this id.
func (j *Journal) MarkApproved(id string) error {
	path, err := j.path(id)
	if err != nil {
		return err
	}
	// The time is the content, written to a new temporary file and renamed into place, so
	// nothing is ever written through a path that could be a planted symlink.
	path = strings.TrimSuffix(path, ".json") + ".approved"
	tmp, err := os.CreateTemp(j.dir, ".approved-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.WriteString(j.now().UTC().Format(time.RFC3339Nano))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// DeliveredCopy records that the marked copy copyID was written to output.
func (j *Journal) DeliveredCopy(id, key, copyID, output string, starter bool) error {
	return j.update(id, key, true, func(e *entry) {
		e.settle()
		e.CopyID = copyID
		e.DeliveredAt, e.Output, e.Starter, e.Once = j.now().UTC(), output, starter, true
	})
}

func (j *Journal) MarkStarter(id, key string) error {
	return j.update(id, key, true, func(e *entry) {
		e.settle()
		e.Starter = true
	})
}

// lockSoon is lockCopies, given up after lockWait.
func (j *Journal) lockSoon(ctx context.Context) (unlock func(), err error) {
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(j.wait, lockWait))
	defer cancel()
	return j.lockCopies(ctx)
}

// update applies change to id's entry under the lock, while the entry or one of its Others still
// holds key. A key that the user chose takes its place in the entry here. When a refusal leaves the
// entry with no send, the first of the Others takes its place.
// --new-key and --new-copy in another run replace the entry, and what happened to the old key says
// nothing about the new one. When the lock is not free in time, keep says to write the change all
// the same, so that the end of a send is not lost. That is for a change that says the key may have
// been billed: written over another run's change, the entry still says so.
func (j *Journal) update(id, key string, keep bool, change func(*entry)) error {
	path, err := j.path(id)
	if err != nil {
		return err
	}
	unlock, err := j.lockSoon(context.Background())
	if err == nil {
		defer unlock()
	} else if !keep {
		return err
	}
	e, err := read(path)
	if err != nil {
		return err
	}
	at := &e
	if i := slices.IndexFunc(e.Others, func(o entry) bool { return o.Key == key }); i >= 0 {
		at = &e.Others[i]
	} else if e.Key != key {
		return nil
	}
	chosen := at.ChosenOver != ""
	change(at)
	at.TouchedAt = j.now().UTC()
	switch {
	case chosen && keep:
		e = e.counts(key)
	case chosen:
		e.TouchedAt, at.ChosenOver = at.TouchedAt, "" // a refused send makes no key the newer one
	}
	e.Others = slices.DeleteFunc(e.Others, func(o entry) bool { return !o.sent() })
	if !e.sent() && len(e.Others) > 0 {
		next, refused := e.Others[0], e.Key
		next.Copy, next.KeyID, next.Others, next.Gone = e.Copy, e.KeyID, e.Others[1:], e.Gone
		e = next
		for i := range e.Others { // what was chosen over the refused key was chosen over this older one too
			o := &e.Others[i]
			if o.ChosenOver == refused {
				o.ChosenOver = e.Key
			}
			if n := slices.Index(o.Unanswered, refused); n >= 0 {
				o.Unanswered[n] = e.Key
			}
		}
	}
	return write(path, e, true)
}

func (j *Journal) path(id string) (string, error) {
	if id == "" || strings.ContainsFunc(id, func(r rune) bool {
		return !(r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '-' || r == '_')
	}) {
		return "", fmt.Errorf("journal: invalid id %q", id)
	}
	return filepath.Join(j.dir, id+".json"), nil
}

var errCorrupt = errors.New("journal: unreadable entry")

func read(path string) (entry, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return entry{}, err
	}
	return parse(raw)
}

func parse(raw []byte) (entry, error) {
	var e entry
	if err := json.Unmarshal(raw, &e); err != nil || e.Key == "" || slices.ContainsFunc(e.Others, func(o entry) bool { return o.Key == "" }) {
		return entry{}, errCorrupt
	}
	return e, nil
}

func write(path string, e entry, replace bool) error {
	raw, _ := json.Marshal(e)
	return writeRaw(path, raw, replace)
}

// writeRaw puts raw at path through a synced temporary file. With replace it renames over any
// entry; without, it links and fails with fs.ErrExist when an entry is already there.
func writeRaw(path string, raw []byte, replace bool) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".entry-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if replace {
		err = os.Rename(tmp.Name(), path)
	} else {
		err = os.Link(tmp.Name(), path)
	}
	if err != nil {
		return err
	}
	syncDir(dir)
	return nil
}

func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		d.Sync()
		d.Close()
	}
}

// NewKey returns a random UUID v4, which the API accepts as an Idempotency-Key.
func NewKey() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
