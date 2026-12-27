package records

// The records folder is the only way to trace a copy that is not saved with Lens Proof.
//
// Ways it can fail a user:
//   - A record is written half, or a second write replaces the first, and a copy cannot be traced.
//   - A file is written that is too large to be read back, and then nothing here can be listed.
//   - Another user on the computer can read the records.
//   - Another user plants records in a folder they can write, and a trace believes them.
//   - A photo id from outside, such as "../..", reads or deletes files outside the folder.
//   - A plain record or a plain label is taken for a sealed one and leaves the computer.
//   - A file moved to another photo's folder is taken as that photo's record.
//   - Delete leaves an index entry behind, so the next copy of the photo looks for a record
//     that is gone.
//   - A label sealed to one key opens under another, or says nothing about why it did not.
//   - What a label keeps beside who the copy is for is readable without the key, or opens
//     beside another copy's label.

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

const personLabel = "Ana Reyes, picture desk"

func digestOf(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func copyIDOf(t testing.TB, tr Trace) string {
	return CopyID(unb64(t, tr.Key), unhex(t, tr.Name))
}

// filled is a store with one photo that has two sealed copies and one photo with a plain copy.
func filled(t *testing.T) (s Store, k *Key, sealed Record, plain Trace) {
	t.Helper()
	s, k = Store{Dir: filepath.Join(t.TempDir(), "lps", "records")}, newKey(t)
	tr := newTrace(t)
	sealed = seal(t, k, tr, true)
	later := newTrace(t)
	later.Key = tr.Key
	second := seal(t, k, later, false)
	label, err := k.SealLabel(sealed.PhotoID, sealed.CopyID, personLabel)
	must(t, err)
	must(t, s.Add(sealed))
	must(t, s.Add(second))
	must(t, s.AddLabel(label))
	must(t, s.SetIndex(digestOf("first photo"), sealed.PhotoID))

	plain = newTrace(t)
	plain.PhotoID = strings.Repeat("ab", 16)
	must(t, s.AddPlain(plain))
	must(t, s.AddPlainLabel(plain.PhotoID, copyIDOf(t, plain), "plain "+personLabel, nil))
	must(t, s.SetIndex(digestOf("second photo"), plain.PhotoID))
	return s, k, sealed, plain
}

func TestStoreKeepsWhatWasAddedAndNeverReplacesIt(t *testing.T) {
	dir := t.TempDir()
	// A strict umask, set after TempDir, whose own folders it would break.
	old := syscall.Umask(0o277)
	defer syscall.Umask(old)

	s, k, tr := Store{Dir: filepath.Join(dir, "a", "records")}, newKey(t), newTrace(t)
	r := seal(t, k, tr, true)
	must(t, s.Add(r))
	must(t, s.SetIndex(digestOf("x"), r.PhotoID))
	// The same record again, and a second seal of it, change nothing: the first stays.
	must(t, s.Add(seal(t, k, tr, true)))
	entries, err := s.List()
	must(t, err)
	if len(entries) != 1 || entries[0].Record.Copy != r.Copy || entries[0].Photo.Photo != r.Photo || !entries[0].Sealed {
		t.Fatalf("%+v", entries)
	}
	must(t, filepath.WalkDir(s.Dir, func(path string, d fs.DirEntry, err error) error {
		must(t, err)
		info, err := d.Info()
		must(t, err)
		want := fs.FileMode(0o600)
		if d.IsDir() {
			want = 0o700
		}
		if info.Mode().Perm() != want {
			t.Errorf("%s is %o, want %o", path, info.Mode().Perm(), want)
		}
		if strings.HasPrefix(d.Name(), ".tmp") {
			t.Errorf("a temporary file is left: %s", path)
		}
		return nil
	}))
}

func TestStoreKeepsPlainAndSealedApart(t *testing.T) {
	s, k, sealed, plain := filled(t)
	entries, err := s.List()
	must(t, err)
	if len(entries) != 3 {
		t.Fatalf("%d entries", len(entries))
	}
	var sealedCount, labels, plainLabels int
	for _, e := range entries {
		if e.Sealed {
			sealedCount++
			if e.PlainLabel != "" {
				t.Error("a sealed entry has a plain label")
			}
		}
		if e.Label != nil {
			labels++
		}
		if e.PlainLabel != "" {
			plainLabels++
		}
	}
	if sealedCount != 2 || labels != 1 || plainLabels != 1 {
		t.Fatalf("sealed %d, labels %d, plain labels %d", sealedCount, labels, plainLabels)
	}

	exp, left, err := s.Export()
	must(t, err)
	out, err := json.Marshal(exp)
	must(t, err)
	if len(exp.Records) != 3 || len(exp.Labels) != 1 || left != 1 || exp.Version != 1 {
		t.Fatalf("records %d, labels %d, left out %d", len(exp.Records), len(exp.Labels), left)
	}
	if exp.Records[0].Copy != "" || exp.Records[0].CopyID != "" {
		t.Fatal("the photo's file holds a copy, which is then exported twice")
	}
	if exp.Records[0].Photo == "" || exp.Records[0].PhotoID != sealed.PhotoID {
		t.Fatal("a photo's record must come before its copies, so it can be saved in order")
	}
	for _, unsealed := range []string{personLabel, plain.Key, plain.Name, plain.Picture, plain.PhotoID} {
		if strings.Contains(string(out), unsealed) {
			t.Errorf("the export holds %q", unsealed)
		}
	}
	// No sealed file holds the label in the clear.
	must(t, filepath.WalkDir(s.Dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.Contains(d.Name(), ".plain.") {
			return err
		}
		data, err := os.ReadFile(path)
		if strings.Contains(string(data), personLabel) {
			t.Errorf("%s holds the label", path)
		}
		return err
	}))
	text, err := k.OpenLabel(exp.Labels[0])
	must(t, err)
	if text != personLabel {
		t.Fatalf("label %q", text)
	}
}

func TestLabelOpensOnlyForItsKeyAndCopy(t *testing.T) {
	k := newKey(t)
	a, b := strings.Repeat("a", 32), strings.Repeat("b", 32)
	l, err := k.SealLabel(a, b, personLabel)
	must(t, err)
	if l.KeyID != k.ID() || l.Suite != Suite {
		t.Fatalf("%+v", l)
	}
	if _, err := newKey(t).OpenLabel(l); !errors.Is(err, ErrOtherKey) {
		t.Errorf("another key: %v", err)
	}
	for name, edit := range map[string]func(*Label){
		"another photo": func(l *Label) { l.PhotoID = b },
		"another copy":  func(l *Label) { l.CopyID = a },
		"no key id":     func(l *Label) { l.KeyID = "" },
		"changed": func(l *Label) {
			raw := unb64(t, l.Label)
			raw[len(raw)-1] ^= 1
			l.Label = base64.StdEncoding.EncodeToString(raw)
		},
	} {
		moved := l
		edit(&moved)
		if _, err := k.OpenLabel(moved); err == nil {
			t.Errorf("%s: opened", name)
		}
	}
	if _, err := k.SealLabel(a, b, ""); err == nil {
		t.Error("sealed an empty label")
	}
}

// details is what lps copy keeps of a copy, beside who it is for.
var details = Details{PhotoName: "harbour.jpg", CopyPath: "/press/harbour-copy.jpg", Made: time.Date(2026, 12, 27, 8, 30, 0, 0, time.UTC)}

func TestCopyDetailsOpenOnlyBesideTheirOwnLabel(t *testing.T) {
	k, stranger := newKey(t), newKey(t)
	photoID, copyID := strings.Repeat("a", 32), strings.Repeat("b", 32)
	bare, err := k.SealLabel(photoID, copyID, personLabel)
	must(t, err)
	if got, err := k.OpenDetails(bare); bare.Version != 1 || got != nil || err != nil {
		t.Fatal("a label without details is as it was before there were any:", bare.Version, got, err)
	}
	l, err := k.SealDetails(bare, details)
	must(t, err)
	if got, err := k.OpenDetails(l); l.Version != 2 || err != nil || *got != details {
		t.Fatal(l.Version, got, err)
	}
	if got, err := k.OpenLabel(l); err != nil || got != personLabel {
		t.Fatal(got, err)
	}
	data, err := json.Marshal(l)
	must(t, err)
	for _, secret := range []string{"harbour", "Press", "08:30"} {
		if strings.Contains(string(data), secret) {
			t.Errorf("%q is readable without the key", secret)
		}
	}

	otherCopy, otherPhoto, swapped, versionOne, versionTwo := l, l, l, l, bare
	otherCopy.CopyID, otherPhoto.PhotoID = strings.Repeat("9", 32), strings.Repeat("9", 32)
	swapped.Details = l.Label
	versionOne.Version, versionTwo.Version = 1, 2
	for what, bad := range map[string]Label{"another copy": otherCopy, "another photo": otherPhoto, "the label's envelope": swapped,
		"version 1 with details": versionOne, "version 2 without": versionTwo} {
		if got, err := k.OpenDetails(bad); got != nil || err == nil {
			t.Errorf("%s: %v %v", what, got, err)
		}
	}
	swapped.Label = l.Details
	if text, err := k.OpenLabel(swapped); !errors.Is(err, ErrDoesNotOpen) {
		t.Error("the details open as the label:", text, err)
	}
	if _, err := stranger.OpenDetails(l); !errors.Is(err, ErrOtherKey) {
		t.Error("another key:", err)
	}
}

func TestStoreRefusesIdsThatAreNotIds(t *testing.T) {
	s, _, sealed, _ := filled(t)
	outside := filepath.Join(filepath.Dir(s.Dir), "outside")
	must(t, os.MkdirAll(outside, 0o700))
	for _, bad := range []string{"", "..", "../outside", "index", strings.Repeat("A", 32), strings.Repeat("a", 31), sealed.PhotoID + "/.."} {
		if found, err := s.Delete(bad); err == nil || found {
			t.Errorf("delete %q: %v %v", bad, found, err)
		}
		r := sealed
		r.PhotoID = bad
		if s.Add(r) == nil {
			t.Errorf("add photo id %q", bad)
		}
		r = sealed
		r.CopyID = bad
		if bad != "" && s.Add(r) == nil {
			t.Errorf("add copy id %q", bad)
		}
		if s.SetIndex(digestOf("y"), bad) == nil {
			t.Errorf("index to %q", bad)
		}
		if s.SetIndex(bad, sealed.PhotoID) == nil {
			t.Errorf("index named %q", bad)
		}
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatal("something outside the folder is gone")
	}
}

func TestStoreReportsAFileThatIsNotWhereItBelongs(t *testing.T) {
	s, _, sealed, plain := filled(t)
	moved := filepath.Join(s.Dir, plain.PhotoID, sealed.CopyID+".json")
	data, err := os.ReadFile(filepath.Join(s.Dir, sealed.PhotoID, sealed.CopyID+".json"))
	must(t, err)
	must(t, os.WriteFile(moved, data, 0o600))
	if _, err := s.List(); err == nil || !strings.Contains(err.Error(), moved) {
		t.Fatalf("a moved file was taken: %v", err)
	}
}

// A crash between the photo's file and the copy's must not hide the photo.
func TestStoreShowsAPlainPhotoWithNoCopyAndReportsADamagedOne(t *testing.T) {
	s, _, _, plain := filled(t)
	must(t, os.Remove(filepath.Join(s.Dir, plain.PhotoID, copyIDOf(t, plain)+".plain.json")))
	entries, err := s.List()
	must(t, err)
	var found bool
	for _, e := range entries {
		found = found || e.PhotoID == plain.PhotoID && e.CopyID == "" && !e.Sealed
	}
	if !found {
		t.Fatalf("a plain photo with no copy is invisible: %+v", entries)
	}
	if _, left, err := s.Export(); err != nil || left != 1 {
		t.Fatal(left, err)
	}
	damaged := filepath.Join(s.Dir, plain.PhotoID, "photo.plain.json")
	must(t, os.WriteFile(damaged, []byte("{"), 0o600))
	if _, err := s.List(); err == nil || !strings.Contains(err.Error(), damaged) {
		t.Fatalf("a damaged plain photo was skipped: %v", err)
	}
}

func TestStoreNeverWritesHalfAPhotoRecord(t *testing.T) {
	k := newKey(t)
	r := seal(t, k, newTrace(t), true)
	for name, edit := range map[string]func(*Record){
		"no index": func(r *Record) { r.Index = "" }, "no picture": func(r *Record) { r.Photo = "" },
		"no key id": func(r *Record) { r.KeyID = "" }, "no suite": func(r *Record) { r.Suite = "" },
	} {
		s := Store{Dir: filepath.Join(t.TempDir(), "records")}
		half := r
		edit(&half)
		if s.Add(half) == nil {
			t.Errorf("%s: kept", name)
		}
		if entries, err := s.List(); err != nil || len(entries) != 0 {
			t.Errorf("%s: something was written: %v %v", name, entries, err)
		}
	}
}

func TestStoreWritesNothingItCouldNotReadBack(t *testing.T) {
	k, tr := newKey(t), newTrace(t)
	r := seal(t, k, tr, true)
	huge := strings.Repeat("A", maxRecordFile)
	wide := tr
	wide.PhotoID, wide.FingerprintModel = strings.Repeat("ab", 16), huge
	for name, add := range map[string]func(Store) error{
		"a photo's part": func(s Store) error { bad := r; bad.Index = huge; return s.Add(bad) },
		"a copy's part beside a photo's part that fits": func(s Store) error { bad := r; bad.Copy = huge; return s.Add(bad) },
		"a label": func(s Store) error {
			return s.AddLabel(Label{Version: Version, PhotoID: r.PhotoID, CopyID: r.CopyID, Label: huge})
		},
		"a plain record": func(s Store) error { return s.AddPlain(wide) },
		"a plain label":  func(s Store) error { return s.AddPlainLabel(r.PhotoID, r.CopyID, huge, nil) },
	} {
		s := Store{Dir: filepath.Join(t.TempDir(), "records")}
		if add(s) == nil {
			t.Errorf("%s: kept", name)
		}
		if _, err := os.Stat(s.Dir); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: something was made: %v", name, err)
		}
	}
}

func TestDeleteTakesThePhotoAndItsIndexOnly(t *testing.T) {
	s, _, sealed, plain := filled(t)
	found, err := s.Delete(sealed.PhotoID)
	must(t, err)
	if !found {
		t.Fatal("not found")
	}
	if left, _ := filepath.Glob(filepath.Join(s.Dir, "index", digestOf("first photo"), "*")); len(left) != 0 {
		t.Fatal("the deleted photo's index entry is on disk", left)
	}
	if got, err := s.Lookup(digestOf("first photo")); len(got) != 0 || err != nil {
		t.Fatal("the index entry is left", err)
	}
	if got, err := s.Lookup(digestOf("second photo")); err != nil || len(got) != 1 || got[0] != plain.PhotoID {
		t.Fatal("another photo's index entry is gone", err)
	}
	entries, err := s.List()
	must(t, err)
	if len(entries) != 1 || entries[0].PhotoID != plain.PhotoID {
		t.Fatalf("%+v", entries)
	}
	if found, err := s.Delete(sealed.PhotoID); found || err != nil {
		t.Fatal("a second delete found something", err)
	}
}

func TestEmptyStoreIsEmptyAndIsNotCreated(t *testing.T) {
	s := Store{Dir: filepath.Join(t.TempDir(), "none")}
	entries, err := s.List()
	must(t, err)
	if len(entries) != 0 {
		t.Fatal("entries from nowhere")
	}
	if _, err := os.Stat(s.Dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("reading created the folder")
	}
}

func TestOpenTraceGivesBackTheTraceRecord(t *testing.T) {
	k, tr := newKey(t), newTrace(t)
	first := seal(t, k, tr, true)
	later := newTrace(t)
	later.Key, later.Picture, later.Fingerprint = tr.Key, tr.Picture, tr.Fingerprint
	for _, c := range []struct {
		want   Trace
		copied Record
	}{{tr, first}, {later, seal(t, k, later, false)}} {
		got, err := k.OpenTrace(first, c.copied)
		must(t, err)
		c.want.PhotoID = first.PhotoID
		a, _ := json.Marshal(got)
		b, _ := json.Marshal(c.want)
		if string(a) != string(b) {
			t.Fatalf("got %s\nwant %s", a, b)
		}
	}
	other := seal(t, k, newTrace(t), true)
	if _, err := k.OpenTrace(first, other); err == nil {
		t.Error("joined a copy to another photo")
	}
	// The same photo sealed for another organization: each part opens alone, not together.
	elsewhere, err := k.Seal("org_02OTHER", tr, true)
	must(t, err)
	if _, err := k.OpenTrace(first, elsewhere); err == nil {
		t.Error("joined parts sealed for two organizations")
	}
	noCopy := first
	noCopy.Copy, noCopy.CopyID = "", ""
	if _, err := k.OpenTrace(first, noCopy); err == nil {
		t.Error("made a trace record without a copy")
	}
}

func TestAFolderOthersCanWriteIsRefused(t *testing.T) {
	id, digest := strings.Repeat("a", 32), strings.Repeat("b", 64)
	record := Record{Version: Version, OrgID: "org_01TEST", PhotoID: id, CopyID: id, Copy: "c2VhbGVk"}
	uses := map[string]func(Store) error{
		"prepare": func(s Store) error { return s.Prepare() },
		"list":    func(s Store) error { _, err := s.List(); return err },
		"photo":   func(s Store) error { _, err := s.Photo(id); return err },
		"plain":   func(s Store) error { _, err := s.PlainPhotoOf(id); return err },
		"has":     func(s Store) error { _, err := s.Has(id); return err },
		"lookup":  func(s Store) error { _, err := s.Lookup(digest); return err },
		"lock": func(s Store) error {
			unlock, err := s.Lock(t.Context(), digest, func() {})
			if err == nil {
				unlock()
			}
			return err
		},
		"add":   func(s Store) error { return s.Add(record) },
		"index": func(s Store) error { return s.SetIndex(digest, id) },
	}
	// Each shared folder, and what reads or writes through it.
	for shared, names := range map[string][]string{
		".":               {"prepare", "list", "photo", "plain", "has", "lookup", "lock", "add", "index"},
		id:                {"list", "photo", "plain", "has", "add"},
		"index":           {"lookup", "index"},
		"index/" + digest: {"lookup", "index"},
		"locks":           {"lock"},
	} {
		for _, name := range names {
			s := Store{Dir: filepath.Join(t.TempDir(), "records")}
			path := filepath.Join(s.Dir, shared)
			if err := errors.Join(os.MkdirAll(path, 0o700), os.Chmod(path, 0o770)); err != nil {
				t.Fatal(err)
			}
			if err := uses[name](s); err == nil || !strings.Contains(err.Error(), "written by other users") {
				t.Errorf("%s with %s shared: %v", name, shared, err)
			}
		}
	}
}

func TestAFolderAnotherUserOwnsIsRefused(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root owns the system folders")
	}
	// /usr is root's and only root can write it, so its mode alone would pass.
	if _, err := (Store{Dir: "/usr"}).List(); err == nil || !strings.Contains(err.Error(), "belongs to another user") {
		t.Fatalf("list: %v", err)
	}
}
