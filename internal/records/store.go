package records

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

// Store is the folder of records on this computer. Folders are 0700 and files 0600, a file is
// there whole or not at all, nothing is deleted by age, and only Rotate replaces a file.
//
//	<photoId>/photo.json             the sealed fingerprint and picture
//	<photoId>/<copyId>.json          a sealed copy name
//	<photoId>/<copyId>.label         who the copy is for, and the copy's Details, sealed
//	<photoId>/photo.plain.json       the same three, unsealed, for --plain-record
//	<photoId>/<copyId>.plain.json
//	<photoId>/<copyId>.plain.label
//	index/<sha256 of a file>/<photoId>   every id that file's records are kept under
//	locks/<sha256 of a file>
//	locks/store                          the lock on the whole folder
//	replaced/<keyId>                     the id of the key that Rotate moved that key's records to
type Store struct{ Dir string }

// Details is what lps copy keeps of one copy beside who it is for. It stays on this computer.
type Details struct {
	PhotoName string    `json:"photoName"` // the photo's file name, without its folder
	CopyPath  string    `json:"copyPath"`  // where the copy was to be written, absolute
	Made      time.Time `json:"madeAt"`    // UTC
	// ManifestID is the label of the signed copy's active C2PA manifest, when it can be read.
	ManifestID string `json:"manifestId,omitempty"`
}

// Label is who a copy is for, sealed to the records key. It is never part of a Record.
// Details is the copy's Details in an envelope of their own. Version is 2 exactly when they are
// there, so that an lps that does not know them refuses to rotate the label rather than drop them.
type Label struct {
	Version int    `json:"version"`
	PhotoID string `json:"photoId"`
	CopyID  string `json:"copyId"`
	KeyID   string `json:"keyId"`
	Suite   string `json:"suite"`
	Label   string `json:"label"`
	Details string `json:"details,omitempty"`
}

// PlainPhoto and PlainCopy are the two halves of a trace record kept unsealed.
type PlainPhoto struct {
	Version          int             `json:"version"`
	PhotoID          string          `json:"photoId"`
	Key              string          `json:"key"`
	Picture          string          `json:"picture"`
	FingerprintModel string          `json:"fingerprintModel"`
	Fingerprint      json.RawMessage `json:"fingerprint"`
}

type PlainCopy struct {
	Version int    `json:"version"`
	PhotoID string `json:"photoId"`
	CopyID  string `json:"copyId"`
	Name    string `json:"name"`
}

type plainLabel struct {
	Version int      `json:"version"`
	PhotoID string   `json:"photoId"`
	CopyID  string   `json:"copyId"`
	Label   string   `json:"label"`
	Details *Details `json:"details,omitempty"`
}

// Entry is one copy in the store, or a photo with no copy (CopyID is then empty).
type Entry struct {
	PhotoID, CopyID string
	Sealed          bool
	Modified        time.Time
	// Photo and Record are set for a sealed entry: the photo's part and the copy's.
	Photo, Record Record
	Label         *Label
	PlainLabel    string
	PlainDetails  *Details
	// PlainName is a plain copy's name, a secret.
	PlainName string
}

// Export is every sealed record and label, as one file.
type Export struct {
	Version int      `json:"version"`
	Records []Record `json:"records"`
	Labels  []Label  `json:"labels"`
}

const (
	indexDir  = "index"
	photoFile = "photo"
	// maxRecordFile is well above the largest record: a 1,000,000-byte picture in base64.
	maxRecordFile = 4 << 20
)

var (
	idPattern     = regexp.MustCompile(`^[0-9a-f]{32}$`)
	digestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
	keyIDPattern  = regexp.MustCompile(`^[0-9a-f]{16}$`)
)

// IsID says whether s has the form of a photoId or a copyId. Nothing else becomes a path.
func IsID(s string) bool { return idPattern.MatchString(s) }

// ReadFile reads a record file, refusing one too large to be a record, or not a file.
func ReadFile(path string) ([]byte, error) {
	f, err := openRegular(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxRecordFile+1))
	if err == nil && len(data) > maxRecordFile {
		err = fmt.Errorf("%s is too large to be a record", path)
	}
	return data, err
}

// WriteNewFile writes a new file that only its owner can read, whole or not at all. It never
// replaces a file or follows a symlink: the error is then fs.ErrExist.
func WriteNewFile(path string, data []byte) (err error) {
	tmp, err := writeTemp(filepath.Dir(path), data)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	// A hard link refuses to replace. Some file systems have none, so check and rename there.
	if err := os.Link(tmp, path); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return err
		}
		if _, statErr := os.Lstat(path); statErr == nil {
			return &fs.PathError{Op: "create", Path: path, Err: fs.ErrExist}
		}
		if err := os.Rename(tmp, path); err != nil {
			return err
		}
	}
	return syncDir(filepath.Dir(path))
}

// writeTemp writes a synced file in dir that only its owner can read, and gives its name. The
// caller moves it into place or removes it.
func writeTemp(dir string, data []byte) (string, error) {
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return "", err
	}
	// The umask can only have removed bits, and the owner needs to read the file back.
	_, writeErr := tmp.Write(data)
	if err := errors.Join(writeErr, tmp.Chmod(0o600), tmp.Sync(), tmp.Close()); err != nil {
		os.Remove(tmp.Name())
		return "", err
	}
	return tmp.Name(), nil
}

// replaceFile puts data where the file at path is, in one step, and only once what is on disk
// passes check. Until then, and whenever it fails, the file at path is as it was.
func replaceFile(path string, data []byte, check func(written []byte) error) error {
	tmp, err := writeTemp(filepath.Dir(path), data)
	if err != nil {
		return err
	}
	defer os.Remove(tmp) // gone already once it is renamed
	written, err := ReadFile(tmp)
	if err != nil {
		return err
	}
	if err := check(written); err != nil {
		return fmt.Errorf("%s was not replaced, because what was written does not read back: %w", path, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}

func syncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

// mkdirPrivate creates path and its missing parents for this user only.
func mkdirPrivate(path string) error {
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if parent := filepath.Dir(path); parent != path {
		if err := mkdirPrivate(parent); err != nil {
			return err
		}
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return nil
		}
		return err
	}
	if err := os.Chmod(path, 0o700); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}

// private refuses the store folder, or a folder under it on the way to parts, when other users
// can write it or another user owns it: they could plant records there. A folder that is not
// there yet passes. Access control lists are not read.
func (s Store) private(parts ...string) error {
	path := s.Dir
	for i := 0; ; i++ {
		info, err := os.Stat(path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil
		case err != nil:
			return err
		case !info.IsDir():
			return fmt.Errorf("%s is not a folder", path)
		case info.Mode().Perm()&0o022 != 0:
			return fmt.Errorf("%s can be written by other users; use a folder only you can write", path)
		case !ownedByMe(info):
			return fmt.Errorf("%s belongs to another user; use a folder of your own", path)
		case i == len(parts):
			return nil
		}
		path = filepath.Join(path, parts[i])
	}
}

func ownedByMe(info fs.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return !ok || int(stat.Uid) == os.Geteuid()
}

func (s Store) Prepare() error {
	if err := s.private(); err != nil {
		return err
	}
	if err := mkdirPrivate(s.Dir); err != nil {
		return err
	}
	f, err := os.CreateTemp(s.Dir, ".tmp-*")
	if err != nil {
		return err
	}
	f.Close()
	return os.Remove(f.Name())
}

// jsonFile is a file of a photo's folder, with what it is to hold.
type jsonFile struct {
	name string
	v    any
}

// keep writes each file as JSON, in order, unless it is already there, which then stays as it is.
// All are sized first: when ReadFile would refuse one of them, nothing is written and no folder
// is made. A file that cannot be read back stops every command that lists the records.
func (s Store) keep(photoID string, files ...jsonFile) error {
	data := make([][]byte, len(files))
	for i, f := range files {
		var err error
		if data[i], err = json.Marshal(f.v); err != nil {
			return err
		}
		if len(data[i]) > maxRecordFile {
			return fmt.Errorf("%s would be too large to be a record", f.name)
		}
	}
	for i, f := range files {
		if err := s.keepBytes(data[i], photoID, f.name); err != nil {
			return err
		}
	}
	return nil
}

func (s Store) keepBytes(data []byte, parts ...string) error {
	path := filepath.Join(append([]string{s.Dir}, parts...)...)
	if err := s.private(parts[:len(parts)-1]...); err != nil {
		return err
	}
	if err := mkdirPrivate(filepath.Dir(path)); err != nil {
		return err
	}
	if err := WriteNewFile(path, data); !errors.Is(err, fs.ErrExist) {
		return err
	}
	return nil
}

func ids(photoID string, copyIDs ...string) error {
	for _, id := range append(copyIDs, photoID) {
		if !IsID(id) {
			return fmt.Errorf("%q is not a record id", id)
		}
	}
	return nil
}

// Add keeps a sealed record: the photo's part, the copy's, or both.
func (s Store) Add(r Record) error {
	if err := ids(r.PhotoID); err != nil {
		return err
	}
	if r.Photo == "" && r.Copy == "" {
		return errors.New("the record holds nothing sealed")
	}
	if r.Copy != "" || r.CopyID != "" {
		if err := ids(r.PhotoID, r.CopyID); err != nil {
			return err
		}
	}
	var files []jsonFile
	if r.Photo != "" || r.Index != "" {
		if r.Photo == "" || r.Index == "" || r.KeyID == "" || r.Suite == "" {
			return errors.New("a photo's record needs its index, picture, key id and suite")
		}
		photo := r
		photo.CopyID, photo.Copy = "", ""
		files = append(files, jsonFile{photoFile + ".json", photo})
	}
	if r.Copy != "" {
		copied := Record{Version: r.Version, OrgID: r.OrgID, PhotoID: r.PhotoID, CopyID: r.CopyID, Copy: r.Copy}
		files = append(files, jsonFile{r.CopyID + ".json", copied})
	}
	return s.keep(r.PhotoID, files...)
}

// AddLabel keeps a sealed label.
func (s Store) AddLabel(l Label) error {
	if err := ids(l.PhotoID, l.CopyID); err != nil {
		return err
	}
	return s.keep(l.PhotoID, jsonFile{l.CopyID + ".label", l})
}

// AddPlain keeps a trace record unsealed.
func (s Store) AddPlain(t Trace) error {
	p, err := t.parts()
	if err != nil {
		return err
	}
	copyID := CopyID(p.photoKey, p.name)
	if err := ids(t.PhotoID); err != nil {
		return err
	}
	photo := PlainPhoto{Version, t.PhotoID, t.Key, t.Picture, t.FingerprintModel, t.Fingerprint}
	return s.keep(t.PhotoID, jsonFile{photoFile + ".plain.json", photo},
		jsonFile{copyID + ".plain.json", PlainCopy{Version, t.PhotoID, copyID, t.Name}})
}

// AddPlainLabel keeps a label, and the copy's details when there are any, unsealed, next to a
// plain record.
func (s Store) AddPlainLabel(photoID, copyID, label string, details *Details) error {
	if err := ids(photoID, copyID); err != nil {
		return err
	}
	l := plainLabel{Version, photoID, copyID, label, details}
	if details != nil {
		l.Version = detailedVersion
	}
	return s.keep(photoID, jsonFile{copyID + ".plain.label", l})
}

// SetIndex records that the file with this SHA-256 has records under this photoId. One photo key
// has an id for each organization, and a plain record has the server's, so there can be several.
func (s Store) SetIndex(digest, photoID string) error {
	if !digestPattern.MatchString(digest) {
		return fmt.Errorf("%q is not a SHA-256", digest)
	}
	if err := ids(photoID); err != nil {
		return err
	}
	return s.keepBytes(nil, indexDir, digest, photoID)
}

// Lookup is the photoIds of the file with this SHA-256 whose records are still here.
func (s Store) Lookup(digest string) ([]string, error) {
	if !digestPattern.MatchString(digest) {
		return nil, fmt.Errorf("%q is not a SHA-256", digest)
	}
	if err := s.private(indexDir, digest); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(filepath.Join(s.Dir, indexDir, digest))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var found []string
	for _, e := range entries {
		if ok, err := s.Has(e.Name()); IsID(e.Name()) && err != nil {
			return nil, err
		} else if ok {
			found = append(found, e.Name())
		}
	}
	return found, nil
}

// MadeHere is the photoIds that lps copy kept a copy under on this computer. Import adds none.
func (s Store) MadeHere() (map[string]bool, error) {
	if err := s.private(indexDir); err != nil {
		return nil, err
	}
	files, err := os.ReadDir(filepath.Join(s.Dir, indexDir))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	made := map[string]bool{}
	for _, f := range files {
		if !digestPattern.MatchString(f.Name()) {
			continue
		}
		photos, err := s.Lookup(f.Name())
		if err != nil {
			return nil, err
		}
		for _, id := range photos {
			made[id] = true
		}
	}
	return made, nil
}

// Lock waits until no other run holds the file with this SHA-256, and calls waiting once if it
// has to. The system drops the lock when the process ends, so a killed run leaves none behind.
func (s Store) Lock(ctx context.Context, digest string, waiting func()) (unlock func(), err error) {
	if !digestPattern.MatchString(digest) {
		return nil, fmt.Errorf("%q is not a SHA-256", digest)
	}
	return s.flock(ctx, digest, syscall.LOCK_EX, waiting)
}

// storeLock is the lock on the whole store. No file's lock has this name, or that of photosLock: theirs are 64 hex digits.
const storeLock = "store"

// ShareStore waits until nothing holds the store, beside any number of other sharers. A copy
// and an import share it, because Rotate replaces every sealed file under them, and a delete
// takes away a photo's files.
func (s Store) ShareStore(ctx context.Context, waiting func()) (unlock func(), err error) {
	return s.flock(ctx, storeLock, syscall.LOCK_SH, waiting)
}

// HoldStore waits until nothing else holds the store, for Rotate and for a delete.
func (s Store) HoldStore(ctx context.Context, waiting func()) (unlock func(), err error) {
	return s.flock(ctx, storeLock, syscall.LOCK_EX, waiting)
}

// photosLock is held while a run chooses the photo id to keep a photo under.
const photosLock = "photos"

// HoldPhotos waits until no other run chooses where to keep a photo.
func (s Store) HoldPhotos(ctx context.Context) (unlock func(), err error) {
	return s.flock(ctx, photosLock, syscall.LOCK_EX, func() {})
}

func (s Store) flock(ctx context.Context, name string, how int, waiting func()) (unlock func(), err error) {
	path := filepath.Join(s.Dir, "locks", name)
	if err := s.private("locks"); err != nil {
		return nil, err
	}
	if err := mkdirPrivate(filepath.Dir(path)); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for first := true; ; first = false {
		switch err := syscall.Flock(int(f.Fd()), how|syscall.LOCK_NB); {
		case err == nil:
			return func() { f.Close() }, nil
		case !errors.Is(err, syscall.EWOULDBLOCK):
			f.Close()
			return nil, err
		}
		if first {
			waiting()
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (s Store) PlainPhotoOf(photoID string) (p PlainPhoto, err error) {
	if err = ids(photoID); err != nil {
		return p, err
	}
	if err = s.private(photoID); err != nil {
		return p, err
	}
	err = read(filepath.Join(s.Dir, photoID, photoFile+".plain.json"), &p, func() bool { return p.PhotoID == photoID })
	return p, err
}

// SealedOf is the kept sealed record of a copy, or with no copyID the photo's part. There is an
// fs.ErrNotExist when it is not there.
func (s Store) SealedOf(photoID, copyID string) (r Record, err error) {
	copies := []string{}
	if copyID != "" {
		copies = append(copies, copyID)
	}
	if err = ids(photoID, copies...); err != nil {
		return r, err
	}
	if err = s.private(photoID); err != nil {
		return r, err
	}
	err = read(filepath.Join(s.Dir, photoID, cmp.Or(copyID, photoFile)+".json"), &r, func() bool { return r.PhotoID == photoID && r.CopyID == copyID })
	return r, err
}

// LabelOf is the kept sealed label of a copy. There is an fs.ErrNotExist when it has none.
func (s Store) LabelOf(photoID, copyID string) (l Label, err error) {
	if err = ids(photoID, copyID); err != nil {
		return l, err
	}
	if err = s.private(photoID); err != nil {
		return l, err
	}
	err = read(filepath.Join(s.Dir, photoID, copyID+".label"), &l, func() bool { return l.PhotoID == photoID && l.CopyID == copyID })
	return l, err
}

// read decodes a file of the store into v, then checks that it is where it says it belongs.
func read(path string, v any, belongs func() bool) error {
	data, err := ReadFile(path)
	if err != nil {
		return err
	}
	if json.Unmarshal(data, v) != nil || !belongs() {
		return fmt.Errorf("%s is damaged or does not belong there", path)
	}
	return nil
}

// List is every copy in the store, ordered by photoId and copyId. A folder that does not
// exist is empty, and reading never creates it.
func (s Store) List() ([]Entry, error) {
	if err := s.private(); err != nil {
		return nil, err
	}
	photos, err := os.ReadDir(s.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var entries []Entry
	for _, photo := range photos {
		if !photo.IsDir() || !IsID(photo.Name()) {
			continue
		}
		found, err := s.Photo(photo.Name())
		if err != nil {
			return nil, err
		}
		entries = append(entries, found...)
	}
	return entries, nil
}

func (s Store) Photo(photoID string) ([]Entry, error) {
	if err := ids(photoID); err != nil {
		return nil, err
	}
	if err := s.private(photoID); err != nil {
		return nil, err
	}
	dir := filepath.Join(s.Dir, photoID)
	files, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var sealedPhoto Record
	// photoAt is set for each form of the photo's file that is there, sealed or plain.
	photoAt := map[bool]time.Time{}
	copies := map[bool][]Entry{}
	for _, file := range files {
		name, isJSON := strings.CutSuffix(file.Name(), ".json")
		if !isJSON {
			continue
		}
		name, isPlain := strings.CutSuffix(name, ".plain")
		info, err := file.Info()
		if err != nil {
			return nil, err
		}
		path := filepath.Join(dir, file.Name())
		e := Entry{PhotoID: photoID, CopyID: name, Sealed: !isPlain, Modified: info.ModTime()}
		switch {
		case name == photoFile && !isPlain:
			if err := read(path, &sealedPhoto, func() bool { return sealedPhoto.PhotoID == photoID }); err != nil {
				return nil, err
			}
			photoAt[true] = info.ModTime()
			continue
		case name == photoFile:
			var p PlainPhoto
			if err := read(path, &p, func() bool { return p.PhotoID == photoID }); err != nil {
				return nil, err
			}
			photoAt[false] = info.ModTime()
			continue
		case !IsID(name):
			continue
		case isPlain:
			var c PlainCopy
			if err := read(path, &c, func() bool { return c.PhotoID == photoID && c.CopyID == name }); err != nil {
				return nil, err
			}
			var l plainLabel
			err := read(filepath.Join(dir, name+".plain.label"), &l, func() bool { return l.PhotoID == photoID && l.CopyID == name })
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return nil, err
			}
			e.PlainLabel, e.PlainDetails, e.PlainName = l.Label, l.Details, c.Name
		default:
			if err := read(path, &e.Record, func() bool { return e.Record.PhotoID == photoID && e.Record.CopyID == name }); err != nil {
				return nil, err
			}
			var l Label
			err := read(filepath.Join(dir, name+".label"), &l, func() bool { return l.PhotoID == photoID && l.CopyID == name })
			switch {
			case err == nil:
				e.Label = &l
			case !errors.Is(err, fs.ErrNotExist):
				return nil, err
			}
		}
		copies[e.Sealed] = append(copies[e.Sealed], e)
	}
	// A photo with no copy still shows, so that an interrupted write is seen and can be deleted.
	for sealed, at := range photoAt {
		if len(copies[sealed]) == 0 {
			copies[sealed] = []Entry{{PhotoID: photoID, Sealed: sealed, Modified: at}}
		}
	}
	for i := range copies[true] {
		copies[true][i].Photo = sealedPhoto
	}
	all := append(copies[true], copies[false]...)
	slices.SortStableFunc(all, func(a, b Entry) int { return strings.Compare(a.CopyID, b.CopyID) })
	return all, nil
}

// Export is every sealed record, each photo's before its copies so that they can be saved in
// order, and the sealed labels. plain is how many copies were left out for being unsealed.
func (s Store) Export() (out Export, plain int, err error) {
	entries, err := s.List()
	if err != nil {
		return Export{}, 0, err
	}
	out = Export{Version: Version, Records: []Record{}, Labels: []Label{}}
	seen := map[string]bool{}
	for _, e := range entries {
		if !e.Sealed {
			// Counts a photo with no copy too: it is left out all the same.
			plain++
			continue
		}
		if e.Photo.Photo != "" && !seen[e.PhotoID] {
			seen[e.PhotoID] = true
			out.Records = append(out.Records, e.Photo)
		}
		if e.CopyID != "" {
			out.Records = append(out.Records, e.Record)
		}
		if e.Label != nil {
			out.Labels = append(out.Labels, *e.Label)
		}
	}
	return out, plain, nil
}

// Has says whether the store keeps anything for a photo.
func (s Store) Has(photoID string) (bool, error) {
	if err := ids(photoID); err != nil {
		return false, err
	}
	if err := s.private(photoID); err != nil {
		return false, err
	}
	info, err := os.Lstat(filepath.Join(s.Dir, photoID))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil && info.IsDir(), err
}

// Delete removes one photo's records, and every index entry that names it.
func (s Store) Delete(photoID string) (bool, error) {
	found, err := s.Has(photoID)
	if err != nil || !found {
		return false, err
	}
	// The index goes first: an interrupted delete then leaves records, not a dangling entry.
	files, err := os.ReadDir(filepath.Join(s.Dir, indexDir))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	for _, e := range files {
		if !digestPattern.MatchString(e.Name()) {
			continue
		}
		dir := filepath.Join(s.Dir, indexDir, e.Name())
		if err := os.Remove(filepath.Join(dir, photoID)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return false, err
		}
		// Only an empty folder goes: another photo's entry keeps it.
		os.Remove(dir)
	}
	if err := os.RemoveAll(filepath.Join(s.Dir, photoID)); err != nil {
		return false, err
	}
	return true, syncDir(s.Dir)
}
