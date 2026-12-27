package records

// Rotation seals every record here to a new key, in place. These files are the only way to
// trace a copy that is not saved with Lens Proof.
//
// Ways it can fail a user:
//   - A file is replaced by one the new key does not open, or that holds something else.
//   - A label loses or changes what it keeps beside who the copy is for.
//   - A file it could not open or understand is changed or removed.
//   - A copy file, an index entry, an id or a plain record changes.
//   - It counts a part as moved while it is not, or trusts the key id a file names.
//   - A failed write or Ctrl-C leaves a file half written, or a later run cannot finish.
//   - A file is replaced by one that is too large to be read back.
//   - A symlink, or a folder others can write, makes it write what is not the store's.
//   - It runs while a copy or a delete is using the records.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// kept is one sealed photo with one labelled copy in a store.
type kept struct {
	trace         Trace
	photo, copied Record
	label         string
}

func keep(t *testing.T, s Store, k *Key, who string) kept {
	t.Helper()
	tr := newTrace(t)
	r := seal(t, k, tr, true)
	l, err := k.SealLabel(r.PhotoID, r.CopyID, who)
	must(t, err)
	must(t, s.Add(r))
	must(t, s.AddLabel(l))
	must(t, s.SetIndex(digestOf(who), r.PhotoID))
	photo, copied := r, r
	photo.CopyID, photo.Copy = "", ""
	copied.KeyID, copied.Suite, copied.Index, copied.Photo = "", "", "", ""
	return kept{tr, photo, copied, who}
}

func (k kept) photoFile(s Store) string { return filepath.Join(s.Dir, k.photo.PhotoID, "photo.json") }
func (k kept) labelFile(s Store) string {
	return filepath.Join(s.Dir, k.photo.PhotoID, k.copied.CopyID+".label")
}

// files is every file of the store by its path, with its bytes.
func files(t *testing.T, s Store) map[string]string {
	t.Helper()
	found := map[string]string{}
	must(t, filepath.WalkDir(s.Dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		found[path] = string(data)
		return err
	}))
	return found
}

func readJSON[T any](t *testing.T, path string) (v T) {
	t.Helper()
	data, err := os.ReadFile(path)
	must(t, err)
	must(t, json.Unmarshal(data, &v))
	return v
}

func writeJSON(t *testing.T, path string, v any) {
	t.Helper()
	data, err := json.Marshal(v)
	must(t, err)
	must(t, os.WriteFile(path, data, 0o600))
}

// opensWith fails unless the photo part and the label of k open with key and hold what they did.
func (k kept) opensWith(t *testing.T, s Store, key *Key) {
	t.Helper()
	photo := readJSON[Record](t, k.photoFile(s))
	if photo.KeyID != key.ID() || photo.OrgID != k.photo.OrgID || photo.PhotoID != k.photo.PhotoID || photo.Version != 1 || photo.Suite != Suite {
		t.Fatalf("photo part %+v", photo)
	}
	entries, err := s.Photo(k.photo.PhotoID)
	must(t, err)
	trace, err := key.OpenTrace(entries[0].Photo, entries[0].Record)
	must(t, err)
	if trace.Key != k.trace.Key || trace.Name != k.trace.Name || trace.Picture != k.trace.Picture ||
		trace.FingerprintModel != k.trace.FingerprintModel || string(trace.Fingerprint) != string(k.trace.Fingerprint) {
		t.Fatalf("another trace record came back: %+v", trace)
	}
	text, err := key.OpenLabel(*entries[0].Label)
	must(t, err)
	if text != k.label {
		t.Fatalf("label %q, want %q", text, k.label)
	}
}

func rotate(t *testing.T, s Store, from, to *Key) Rotation {
	t.Helper()
	done, err := s.Rotate(context.Background(), from, to)
	must(t, err)
	return done
}

func TestRotateMovesEveryPhotoPartAndLabel(t *testing.T) {
	s, from, sealed, _ := filled(t)
	to := newKey(t)
	other := keep(t, s, from, "Ben Cruz")
	before := files(t, s)

	done := rotate(t, s, from, to)
	if done.Photos != 2 || done.Labels != 2 || done.Already != 0 || done.Plain != 1 || len(done.Skipped) != 0 {
		t.Fatalf("%+v", done)
	}
	other.opensWith(t, s, to)
	after := files(t, s)
	// The one new file says which key took the old one's place.
	note := filepath.Join(s.Dir, "replaced", from.ID())
	if after[note] != to.ID() {
		t.Errorf("the note of the replaced key holds %q", after[note])
	}
	delete(after, note)
	if !slices.Equal(slices.Sorted(maps.Keys(before)), slices.Sorted(maps.Keys(after))) {
		t.Fatalf("files came or went:\n%v\n%v", slices.Sorted(maps.Keys(before)), slices.Sorted(maps.Keys(after)))
	}
	for path, data := range after {
		info, err := os.Stat(path)
		must(t, err)
		if info.Mode().Perm() != 0o600 {
			t.Errorf("%s is %o", path, info.Mode().Perm())
		}
		moved := filepath.Base(path) == "photo.json" || strings.HasSuffix(path, ".label") && !strings.HasSuffix(path, ".plain.label")
		if !moved {
			if data != before[path] {
				t.Errorf("%s changed", path)
			}
			continue
		}
		if data == before[path] {
			t.Errorf("%s is as it was", path)
		}
	}
	for _, photoID := range []string{sealed.PhotoID, other.photo.PhotoID} {
		photo := readJSON[Record](t, filepath.Join(s.Dir, photoID, "photo.json"))
		if _, _, err := from.OpenPhoto(photo); !errors.Is(err, ErrOtherKey) {
			t.Errorf("the old key and the photo: %v", err)
		}
		// Forging the old key id back does not make it open: the envelopes are new.
		photo.KeyID = from.ID()
		if _, _, err := from.OpenPhoto(photo); !errors.Is(err, ErrDoesNotOpen) {
			t.Errorf("the old key opens the new photo envelope: %v", err)
		}
		if _, err := from.OpenIndex(photo); !errors.Is(err, ErrDoesNotOpen) {
			t.Errorf("the old key opens the new index envelope: %v", err)
		}
	}
	// The second copy of the first photo, which has no label, still traces with the new key.
	entries, err := s.Photo(sealed.PhotoID)
	must(t, err)
	if len(entries) != 2 {
		t.Fatalf("%d entries", len(entries))
	}
	for _, e := range entries {
		_, err := to.OpenTrace(e.Photo, e.Record)
		must(t, err)
	}
}

func TestRotateAgainChangesNothingAndFinishesAMixedStore(t *testing.T) {
	s, from, to := Store{Dir: filepath.Join(t.TempDir(), "records")}, newKey(t), newKey(t)
	a, b := keep(t, s, from, "Ana"), keep(t, s, from, "Ben")
	old := files(t, s)
	rotate(t, s, from, to)
	once := files(t, s)
	done := rotate(t, s, from, to)
	if done.Photos != 0 || done.Labels != 0 || done.Already != 4 || len(done.Skipped) != 0 {
		t.Fatalf("%+v", done)
	}
	if !maps.Equal(once, files(t, s)) {
		t.Fatal("a second run changed a file")
	}

	// As a kill leaves it: one photo part and one label still on the old key.
	for _, path := range []string{a.photoFile(s), b.labelFile(s)} {
		must(t, os.WriteFile(path, []byte(old[path]), 0o600))
	}
	done = rotate(t, s, from, to)
	if done.Photos != 1 || done.Labels != 1 || done.Already != 2 || len(done.Skipped) != 0 {
		t.Fatalf("%+v", done)
	}
	a.opensWith(t, s, to)
	b.opensWith(t, s, to)
}

// Running the same rotation again also notes the replaced key after an lps that did not. With
// nothing sealed here, as in a wrong folder, no key was replaced.
func TestRotateNotesTheKeyItReplaced(t *testing.T) {
	s, from, to := Store{Dir: filepath.Join(t.TempDir(), "records")}, newKey(t), newKey(t)
	replaced := func(want string) {
		t.Helper()
		if by, err := s.ReplacedBy(from.ID()); err != nil || by != want {
			t.Errorf("replaced by %q %v, want %q", by, err, want)
		}
	}
	must(t, s.Prepare())
	rotate(t, s, from, to)
	replaced("")
	keep(t, s, from, "Ana")
	rotate(t, s, from, to)
	must(t, os.RemoveAll(filepath.Join(s.Dir, "replaced")))
	replaced("")
	rotate(t, s, from, to)
	replaced(to.ID())
	// The key in use now is the one to name, not the one that came next.
	last := newKey(t)
	rotate(t, s, to, last)
	replaced(last.ID())

	// A note that cannot be read or followed is not taken for none, and a circle has an end.
	note := filepath.Join(s.Dir, "replaced", from.ID())
	for what, data := range map[string]string{"empty": "", "damaged": "../" + to.ID(), "a circle": from.ID()} {
		must(t, os.WriteFile(note, []byte(data), 0o600))
		if by, err := s.ReplacedBy(from.ID()); err == nil {
			t.Errorf("%s: replaced by %q and no error", what, by)
		}
	}
	must(t, os.Remove(note))
	must(t, os.Mkdir(note, 0o700))
	if by, err := s.ReplacedBy(from.ID()); err == nil {
		t.Errorf("a folder in place of the note: %q and no error", by)
	}
}

// sealRaw seals one envelope as anyone with the public key can, whatever it holds.
func sealRaw(t *testing.T, k *Key, info, aad, plaintext []byte) string {
	t.Helper()
	envelope, err := k.hpkeSeal(info, aad, plaintext)
	must(t, err)
	return base64.StdEncoding.EncodeToString(envelope)
}

func photoEnvelope(t *testing.T, k *Key, r Record, kind string, plaintext []byte) string {
	t.Helper()
	return sealRaw(t, k, []byte(label), envelopeAAD(r.OrgID, k.ID(), r.PhotoID, kind), plaintext)
}

func editPhoto(t *testing.T, path string, edit func(*Record)) {
	t.Helper()
	r := readJSON[Record](t, path)
	edit(&r)
	writeJSON(t, path, r)
}

func editLabel(t *testing.T, path string, edit func(*Label)) {
	t.Helper()
	l := readJSON[Label](t, path)
	edit(&l)
	writeJSON(t, path, l)
}

var errUnreadable = errors.New("neither of the two named errors")

// withDetails seals details into the label file at path, as lps copy does.
func withDetails(t *testing.T, path string, k *Key) {
	t.Helper()
	editLabel(t, path, func(l *Label) {
		full, err := k.SealDetails(*l, details)
		must(t, err)
		*l = full
	})
}

func TestRotateCarriesWhatALabelKeeps(t *testing.T) {
	s, from, to := Store{Dir: filepath.Join(t.TempDir(), "records")}, newKey(t), newKey(t)
	a, b, c := keep(t, s, from, "Ana"), keep(t, s, from, "Ben"), keep(t, s, from, "Cal")
	withDetails(t, a.labelFile(s), from)
	// A field this lps does not know, and its spacing: all of it stays as it was sealed.
	kept := []byte(`{ "photoName": "harbour.jpg", "extra": true }`)
	editLabel(t, b.labelFile(s), func(l *Label) {
		full, err := from.sealDetails(*l, kept)
		must(t, err)
		*l = full
	})

	if done := rotate(t, s, from, to); done.Labels != 3 || done.Photos != 3 || len(done.Skipped) != 0 {
		t.Fatalf("%+v", done)
	}
	moved := readJSON[Label](t, a.labelFile(s))
	if got, err := to.OpenDetails(moved); moved.Version != 2 || moved.KeyID != to.ID() || err != nil || *got != details {
		t.Fatal(moved.Version, got, err)
	}
	if got, err := to.openDetails(readJSON[Label](t, b.labelFile(s))); err != nil || !bytes.Equal(got, kept) {
		t.Fatalf("%q %v", got, err)
	}
	if bare := readJSON[Label](t, c.labelFile(s)); bare.Version != 1 || bare.Details != "" {
		t.Fatalf("a label without details changed its form: %+v", bare)
	}
	a.opensWith(t, s, to)

	once := files(t, s)
	if done := rotate(t, s, from, to); done.Already != 6 || done.Labels != 0 || !maps.Equal(once, files(t, s)) {
		t.Fatalf("a second run changed something: %+v", done)
	}
}

func TestRotateLeavesWhatItCannotOpen(t *testing.T) {
	third := newKey(t)
	// Each case breaks one file of the second photo. ok says what the report must be.
	type victim struct {
		t         *testing.T
		s         Store
		a, b      kept
		from, to  *Key
		onPhoto   bool
		path      string
		elsewhere string // a file outside the store that must not change
	}
	cases := []struct {
		name  string
		label bool // the label is broken, not the photo part
		want  error
		keyID func(v victim) string // nil when it is not asked
		spoil func(v *victim)
	}{
		{name: "a photo of a third key", want: ErrOtherKey, keyID: func(victim) string { return third.ID() }, spoil: func(v *victim) {
			editPhoto(v.t, v.path, func(r *Record) {
				r.KeyID = third.ID()
				r.Index = photoEnvelope(v.t, third, *r, "index", []byte(`{}`))
				r.Photo = photoEnvelope(v.t, third, *r, "photo", []byte{noKey, 'x'})
			})
		}},
		{name: "a label of a third key", label: true, want: ErrOtherKey, keyID: func(victim) string { return third.ID() }, spoil: func(v *victim) {
			l, err := third.SealLabel(v.b.photo.PhotoID, v.b.copied.CopyID, "someone")
			must(v.t, err)
			writeJSON(v.t, v.path, l)
		}},
		{name: "a photo that is not JSON", want: errUnreadable, spoil: func(v *victim) { must(v.t, os.WriteFile(v.path, []byte(`{"version":1,`), 0o600)) }},
		{name: "a label that is not JSON", label: true, want: errUnreadable, spoil: func(v *victim) { must(v.t, os.WriteFile(v.path, []byte("x"), 0o600)) }},
		{name: "a photo of another suite", want: errUnreadable, spoil: func(v *victim) { editPhoto(v.t, v.path, func(r *Record) { r.Suite = "rot13" }) }},
		{name: "a photo with no suite", want: errUnreadable, spoil: func(v *victim) { editPhoto(v.t, v.path, func(r *Record) { r.Suite = "" }) }},
		{name: "a label of another suite", label: true, want: errUnreadable, spoil: func(v *victim) { editLabel(v.t, v.path, func(l *Label) { l.Suite = "rot13" }) }},
		{name: "a photo of another version", want: errUnreadable, spoil: func(v *victim) { editPhoto(v.t, v.path, func(r *Record) { r.Version = 2 }) }},
		{name: "a label of another version", label: true, want: errUnreadable, spoil: func(v *victim) { editLabel(v.t, v.path, func(l *Label) { l.Version = 2 }) }},
		{name: "a label of a later version", label: true, want: errUnreadable, spoil: func(v *victim) { editLabel(v.t, v.path, func(l *Label) { l.Version = 3 }) }},
		{name: "details in a version 1 label", label: true, want: errUnreadable, spoil: func(v *victim) {
			withDetails(v.t, v.path, v.from)
			editLabel(v.t, v.path, func(l *Label) { l.Version = 1 })
		}},
		{name: "changed details", label: true, want: ErrDoesNotOpen, spoil: func(v *victim) {
			withDetails(v.t, v.path, v.from)
			editLabel(v.t, v.path, func(l *Label) {
				raw := unb64(v.t, l.Details)
				raw[len(raw)-1] ^= 1
				l.Details = base64.StdEncoding.EncodeToString(raw)
			})
		}},
		{name: "details of another copy", label: true, want: ErrDoesNotOpen, spoil: func(v *victim) {
			other, err := v.from.SealLabel(v.b.photo.PhotoID, strings.Repeat("9", 32), "someone")
			must(v.t, err)
			other, err = v.from.SealDetails(other, details)
			must(v.t, err)
			editLabel(v.t, v.path, func(l *Label) { l.Version, l.Details = 2, other.Details })
		}},
		{name: "a photo with no key id", want: errUnreadable, spoil: func(v *victim) { editPhoto(v.t, v.path, func(r *Record) { r.KeyID = "" }) }},
		{name: "a label with no key id", label: true, want: errUnreadable, spoil: func(v *victim) { editLabel(v.t, v.path, func(l *Label) { l.KeyID = "" }) }},
		{name: "a photo that says it is on the new key", want: ErrDoesNotOpen, keyID: func(v victim) string { return v.to.ID() }, spoil: func(v *victim) {
			editPhoto(v.t, v.path, func(r *Record) { r.KeyID = v.to.ID() })
		}},
		{name: "a label that says it is on the new key", label: true, want: ErrDoesNotOpen, keyID: func(v victim) string { return v.to.ID() }, spoil: func(v *victim) {
			editLabel(v.t, v.path, func(l *Label) { l.KeyID = v.to.ID() })
		}},
		{name: "a changed label", label: true, want: ErrDoesNotOpen, spoil: func(v *victim) {
			editLabel(v.t, v.path, func(l *Label) {
				raw := unb64(v.t, l.Label)
				raw[len(raw)-1] ^= 1
				l.Label = base64.StdEncoding.EncodeToString(raw)
			})
		}},
		{name: "another photo's file", want: errUnreadable, spoil: func(v *victim) {
			data, err := os.ReadFile(v.a.photoFile(v.s))
			must(v.t, err)
			must(v.t, os.WriteFile(v.path, data, 0o600))
		}},
		// Sealed to the new key and in the wrong place: it is not counted as moved.
		{name: "another photo's file, on the new key", want: errUnreadable, spoil: func(v *victim) {
			r := readJSON[Record](v.t, v.a.photoFile(v.s))
			r.KeyID = v.to.ID()
			writeJSON(v.t, v.path, r)
		}},
		{name: "another copy's label", label: true, want: errUnreadable, spoil: func(v *victim) {
			l, err := v.from.SealLabel(v.b.photo.PhotoID, strings.Repeat("9", 32), "someone")
			must(v.t, err)
			writeJSON(v.t, v.path, l)
		}},
		{name: "a label of another photo", label: true, want: errUnreadable, spoil: func(v *victim) {
			l, err := v.from.SealLabel(v.a.photo.PhotoID, v.b.copied.CopyID, "someone")
			must(v.t, err)
			writeJSON(v.t, v.path, l)
		}},
		{name: "a photo with no organization", want: errUnreadable, spoil: func(v *victim) {
			editPhoto(v.t, v.path, func(r *Record) {
				r.OrgID = ""
				r.Index = photoEnvelope(v.t, v.from, *r, "index", []byte(`{}`))
				r.Photo = photoEnvelope(v.t, v.from, *r, "photo", []byte{noKey, 'x'})
			})
		}},
		{name: "a photo file that holds a copy", want: errUnreadable, spoil: func(v *victim) {
			editPhoto(v.t, v.path, func(r *Record) { r.CopyID, r.Copy = v.b.copied.CopyID, v.b.copied.Copy })
		}},
		{name: "another photo key under this photo's id", want: ErrDoesNotOpen, spoil: func(v *victim) {
			editPhoto(v.t, v.path, func(r *Record) {
				other := make([]byte, 1+secretBytes+1)
				rand.Read(other)
				other[0] = hasKey
				r.Photo = photoEnvelope(v.t, v.from, *r, "photo", other)
			})
		}},
		{name: "an index that is not JSON", want: errUnreadable, spoil: func(v *victim) {
			editPhoto(v.t, v.path, func(r *Record) { r.Index = photoEnvelope(v.t, v.from, *r, "index", []byte("[1")) })
		}},
		{name: "a photo of no known kind", want: errUnreadable, spoil: func(v *victim) {
			editPhoto(v.t, v.path, func(r *Record) { r.Photo = photoEnvelope(v.t, v.from, *r, "photo", []byte{9, 'x'}) })
		}},
		{name: "an empty label", label: true, want: errUnreadable, spoil: func(v *victim) {
			editLabel(v.t, v.path, func(l *Label) {
				l.Label = sealRaw(v.t, v.from, []byte(labelContext), labelAAD(l.KeyID, l.PhotoID, l.CopyID), nil)
			})
		}},
		{name: "a photo that is a symlink", want: errUnreadable, spoil: func(v *victim) { link(v.t, v.path, v.elsewhere) }},
		{name: "a label that is a symlink", label: true, want: errUnreadable, spoil: func(v *victim) { link(v.t, v.path, v.elsewhere) }},
		{name: "a folder where the photo's file goes", want: errUnreadable, spoil: func(v *victim) {
			must(v.t, os.Remove(v.path))
			must(v.t, os.Mkdir(v.path, 0o700))
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			v := victim{t: t, s: Store{Dir: filepath.Join(dir, "records")}, from: newKey(t), to: newKey(t), onPhoto: !c.label, elsewhere: filepath.Join(dir, "elsewhere")}
			v.a, v.b = keep(t, v.s, v.from, "Ana"), keep(t, v.s, v.from, "Ben")
			v.path = v.b.photoFile(v.s)
			if c.label {
				v.path = v.b.labelFile(v.s)
			}
			c.spoil(&v)
			before, err := os.ReadFile(v.path)
			isDir := err != nil

			done := rotate(t, v.s, v.from, v.to)
			if done.Photos+done.Labels != 3 || done.Already != 0 || len(done.Skipped) != 1 {
				t.Fatalf("%+v", done)
			}
			skip := done.Skipped[0]
			wantCopy := ""
			if c.label {
				wantCopy = v.b.copied.CopyID
			}
			if skip.PhotoID != v.b.photo.PhotoID || skip.CopyID != wantCopy || skip.Err == nil {
				t.Fatalf("%+v", skip)
			}
			named := errors.Is(skip.Err, ErrOtherKey) || errors.Is(skip.Err, ErrDoesNotOpen)
			if c.want == errUnreadable && named || c.want != errUnreadable && !errors.Is(skip.Err, c.want) {
				t.Errorf("reason: %v, want %v", skip.Err, c.want)
			}
			if c.keyID != nil && skip.KeyID != c.keyID(v) {
				t.Errorf("key id %q, want %q", skip.KeyID, c.keyID(v))
			}
			if !isDir {
				after, err := os.ReadFile(v.path)
				must(t, err)
				if !bytes.Equal(before, after) {
					t.Error("the file that could not be opened changed")
				}
			}
			if strings.HasSuffix(c.name, "a symlink") {
				if info, err := os.Lstat(v.path); err != nil || info.Mode()&fs.ModeSymlink == 0 {
					t.Error("the symlink was replaced")
				}
			}
			// The rest moved: the other photo whole, and the other file of this one.
			v.a.opensWith(t, v.s, v.to)
			if c.label {
				if got := readJSON[Record](t, v.b.photoFile(v.s)).KeyID; got != v.to.ID() {
					t.Errorf("the photo of a skipped label is on %s", got)
				}
			} else if got := readJSON[Label](t, v.b.labelFile(v.s)).KeyID; got != v.to.ID() {
				t.Errorf("the label of a skipped photo is on %s", got)
			}
		})
	}
}

// link moves the file at path to elsewhere and leaves a symlink to it.
func link(t *testing.T, path, elsewhere string) {
	t.Helper()
	must(t, os.Rename(path, elsewhere))
	must(t, os.Symlink(elsewhere, path))
}

func TestRotateSkipsAWholeFolderItCannotTrust(t *testing.T) {
	for name, spoil := range map[string]func(t *testing.T, s Store, photoID string){
		"others can write it": func(t *testing.T, s Store, photoID string) {
			must(t, os.Chmod(filepath.Join(s.Dir, photoID), 0o770))
		},
		"a symlink": func(t *testing.T, s Store, photoID string) {
			link(t, filepath.Join(s.Dir, photoID), filepath.Join(filepath.Dir(s.Dir), "elsewhere"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, from, to := Store{Dir: filepath.Join(t.TempDir(), "records")}, newKey(t), newKey(t)
			a, b := keep(t, s, from, "Ana"), keep(t, s, from, "Ben")
			spoil(t, s, b.photo.PhotoID)
			photo, err := os.ReadFile(b.photoFile(s))
			must(t, err)
			done := rotate(t, s, from, to)
			if done.Photos != 1 || done.Labels != 1 || len(done.Skipped) != 1 || done.Skipped[0].PhotoID != b.photo.PhotoID || done.Skipped[0].CopyID != "" {
				t.Fatalf("%+v", done)
			}
			a.opensWith(t, s, to)
			if after, err := os.ReadFile(b.photoFile(s)); err != nil || !bytes.Equal(photo, after) {
				t.Error("a file behind it changed", err)
			}
		})
	}
}

func TestRotateRefusesAStoreOthersCanWrite(t *testing.T) {
	s, from, to := Store{Dir: filepath.Join(t.TempDir(), "records")}, newKey(t), newKey(t)
	keep(t, s, from, "Ana")
	before := files(t, s)
	must(t, os.Chmod(s.Dir, 0o777))
	if done, err := s.Rotate(context.Background(), from, to); err == nil {
		t.Fatalf("%+v", done)
	}
	if !maps.Equal(before, files(t, s)) {
		t.Fatal("a file changed")
	}
}

// A photo of an organization that makes no marked copies has no photo key.
func TestRotateKeepsAPhotoWithNoPhotoKeyByteForByte(t *testing.T) {
	s, from, to := Store{Dir: filepath.Join(t.TempDir(), "records")}, newKey(t), newKey(t)
	// Spacing, order and a field lps does not know: all of it stays as it was sealed.
	index := []byte(`{ "fingerprint": [1.50, 0], "fingerprintModel": "sscd-1", "extra": true }`)
	photo := append([]byte{noKey}, picture...)
	r := keepNoKey(t, s, from, index, photo)

	done := rotate(t, s, from, to)
	if done.Photos != 1 || len(done.Skipped) != 0 {
		t.Fatalf("%+v", done)
	}
	got := readJSON[Record](t, filepath.Join(s.Dir, r.PhotoID, "photo.json"))
	for kind, c := range map[string]struct {
		sealed string
		want   []byte
	}{"index": {got.Index, index}, "photo": {got.Photo, photo}} {
		opened, err := to.open(kind, got.OrgID, got.KeyID, got.PhotoID, c.sealed)
		must(t, err)
		if !bytes.Equal(opened, c.want) {
			t.Errorf("%s: %q, want %q", kind, opened, c.want)
		}
	}
	photoKey, pic, err := to.OpenPhoto(got)
	must(t, err)
	if photoKey != nil || !bytes.Equal(pic, picture) {
		t.Fatal("not the photo")
	}
}

// byName is the two kept photos in the order Rotate takes them.
func byName(a, b kept) (first, second kept) {
	if a.photo.PhotoID < b.photo.PhotoID {
		return a, b
	}
	return b, a
}

func noTemporaries(t *testing.T, s Store) {
	t.Helper()
	for path := range files(t, s) {
		if strings.HasPrefix(filepath.Base(path), ".tmp") {
			t.Errorf("a temporary file is left: %s", path)
		}
	}
}

func TestRotateStopsAtAFileItCannotWrite(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes to a read-only folder")
	}
	s, from, to := Store{Dir: filepath.Join(t.TempDir(), "records")}, newKey(t), newKey(t)
	first, second := byName(keep(t, s, from, "Ana"), keep(t, s, from, "Ben"))
	dir := filepath.Join(s.Dir, second.photo.PhotoID)
	must(t, os.Chmod(dir, 0o500))
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	before := files(t, s)

	done, err := s.Rotate(context.Background(), from, to)
	if !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("%v", err)
	}
	if done.Photos != 1 || done.Labels != 1 || len(done.Skipped) != 0 {
		t.Fatalf("what was done before the error: %+v", done)
	}
	first.opensWith(t, s, to)
	for _, path := range []string{second.photoFile(s), second.labelFile(s)} {
		if files(t, s)[path] != before[path] {
			t.Errorf("%s changed", path)
		}
	}
	noTemporaries(t, s)
}

// lasting is a context that ends after it was asked a number of times.
type lasting struct {
	context.Context
	left *int
}

func (l lasting) Err() error {
	if *l.left == 0 {
		return context.Canceled
	}
	*l.left--
	return nil
}

func TestRotateStopsBetweenFilesWhenTheContextEnds(t *testing.T) {
	for left, want := range []int{0, 1, 2, 3} {
		s, from, to := Store{Dir: filepath.Join(t.TempDir(), "records")}, newKey(t), newKey(t)
		keep(t, s, from, "Ana")
		keep(t, s, from, "Ben")
		n := left
		done, err := s.Rotate(lasting{context.Background(), &n}, from, to)
		if !errors.Is(err, context.Canceled) || done.Photos+done.Labels != want {
			t.Fatalf("after %d files: %+v, %v", left, done, err)
		}
		noTemporaries(t, s)
		// Running it again finishes it.
		done = rotate(t, s, from, to)
		if done.Photos+done.Labels != 4-want || done.Already != want {
			t.Fatalf("after %d files, the next run: %+v", left, done)
		}
	}
}

// keepNoKey keeps the photo of an organization that makes no marked copies.
func keepNoKey(t *testing.T, s Store, k *Key, index, photo []byte) Record {
	t.Helper()
	r := Record{Version: Version, OrgID: org, PhotoID: strings.Repeat("7", 32), KeyID: k.ID(), Suite: Suite}
	r.Index, r.Photo = photoEnvelope(t, k, r, "index", index), photoEnvelope(t, k, r, "photo", photo)
	must(t, s.Add(r))
	return r
}

// The id of such a photo does not come from its organization, so only the comparison sees one
// that was bound to another.
func TestRotateNeverMovesAPhotoToAnotherOrganization(t *testing.T) {
	s, from, to := Store{Dir: filepath.Join(t.TempDir(), "records")}, newKey(t), newKey(t)
	index, photo := []byte(`{"fingerprint":[1]}`), append([]byte{noKey}, picture...)
	r := keepNoKey(t, s, from, index, photo)
	path := filepath.Join(s.Dir, r.PhotoID, "photo.json")
	f, content, err := openSealed(path, photoPart(r.PhotoID), from, to)
	must(t, err)
	f.seal = func(k *Key, _ [][]byte) ([]byte, error) {
		moved := r
		moved.OrgID, moved.KeyID = "org_other", k.ID()
		moved.Index, moved.Photo = photoEnvelope(t, k, moved, "index", index), photoEnvelope(t, k, moved, "photo", photo)
		return json.Marshal(moved)
	}
	before := files(t, s)
	if err := reseal(path, photoPart(r.PhotoID), f, content, to); err == nil {
		t.Error("replaced")
	}
	if !maps.Equal(before, files(t, s)) {
		t.Fatal("the store changed")
	}
}

// Nothing takes a file's place unless what is on disk opens with the new key and holds the same.
func TestRotateNeverReplacesAFileThatDoesNotReadBack(t *testing.T) {
	s, from, to := Store{Dir: filepath.Join(t.TempDir(), "records")}, newKey(t), newKey(t)
	a := keep(t, s, from, "Ana")
	for name, file := range map[string]struct {
		path  string
		parse parser
	}{
		"photo": {a.photoFile(s), photoPart(a.photo.PhotoID)},
		"label": {a.labelFile(s), labelFile(a.photo.PhotoID, a.copied.CopyID)},
	} {
		f, content, err := openSealed(file.path, file.parse, from, to)
		must(t, err)
		good := f.seal
		other := slices.Clone(content)
		last := len(other) - 1
		other[last] = append(bytes.Clone(other[last]), 'x')
		otherOrg := slices.Clone(content)
		otherOrg[0] = []byte("org_other")
		bad := map[string]func(*Key, [][]byte) ([]byte, error){
			"other content":      func(k *Key, _ [][]byte) ([]byte, error) { return good(k, other) },
			"the old key":        func(_ *Key, c [][]byte) ([]byte, error) { return good(from, c) },
			"not a record":       func(*Key, [][]byte) ([]byte, error) { return []byte("{}"), nil },
			"nothing was sealed": func(*Key, [][]byte) ([]byte, error) { return nil, errors.New("no") },
		}
		before := files(t, s)
		for why, seal := range bad {
			f.seal = seal
			if err := reseal(file.path, file.parse, f, content, to); err == nil {
				t.Errorf("%s, %s: replaced", name, why)
			}
			if !maps.Equal(before, files(t, s)) {
				t.Fatalf("%s, %s: the store changed", name, why)
			}
		}
	}
}

func TestRotateOfNoRecordsCreatesNothing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "lps", "records")
	done := rotate(t, Store{Dir: dir}, newKey(t), newKey(t))
	if done.Photos+done.Labels+done.Already+done.Plain+len(done.Skipped) != 0 {
		t.Fatalf("%+v", done)
	}
	if _, err := os.Stat(filepath.Dir(dir)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("a folder was made")
	}
}

// Ways the two locks on the whole store can fail a user: a rotation runs beside a copy or a
// delete, copies hold each other up, or a run that waits says nothing.
func TestStoreLockIsSharedByManyOrHeldByOne(t *testing.T) {
	s := Store{Dir: filepath.Join(t.TempDir(), "records")}
	must(t, s.Prepare())
	now := context.Background()
	soon := func() context.Context {
		ctx, cancel := context.WithTimeout(now, 250*time.Millisecond)
		t.Cleanup(cancel)
		return ctx
	}
	waited := 0
	waiting := func() { waited++ }

	one, err := s.ShareStore(soon(), waiting)
	must(t, err)
	two, err := s.ShareStore(soon(), waiting)
	must(t, err)
	if waited != 0 {
		t.Fatal("sharers waited for each other")
	}
	if _, err := s.HoldStore(soon(), waiting); !errors.Is(err, context.DeadlineExceeded) || waited != 1 {
		t.Fatalf("held beside sharers: %v, waited %d", err, waited)
	}
	one()
	if _, err := s.HoldStore(soon(), waiting); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("held beside the second sharer: %v", err)
	}
	two()
	alone, err := s.HoldStore(soon(), waiting)
	must(t, err)
	waited = 0
	for name, take := range map[string]func(context.Context, func()) (func(), error){"share": s.ShareStore, "hold": s.HoldStore} {
		if _, err := take(soon(), waiting); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s beside a holder: %v", name, err)
		}
	}
	if waited != 2 {
		t.Errorf("said it waits %d times, want once for each", waited)
	}
	// The lock of one file is another lock.
	file, err := s.Lock(soon(), digestOf("x"), waiting)
	must(t, err)
	file()

	cancelled, cancel := context.WithCancel(now)
	cancel()
	if _, err := s.ShareStore(cancelled, waiting); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
	// Once released, a waiter gets it.
	go func() {
		time.Sleep(150 * time.Millisecond)
		alone()
	}()
	ctx, stop := context.WithTimeout(now, 10*time.Second)
	defer stop()
	got, err := s.ShareStore(ctx, waiting)
	must(t, err)
	got()
}

func TestRotateNeverLeavesAFileThatCannotBeRead(t *testing.T) {
	s, from, to := Store{Dir: filepath.Join(t.TempDir(), "records")}, newKey(t), newKey(t)
	// Another tool can write "<" as one byte where lps writes six, so this file grows when it is
	// written again.
	r, err := from.Seal(strings.Repeat("<", maxRecordFile/5), newTrace(t), true)
	must(t, err)
	r.CopyID, r.Copy = "", ""
	var data bytes.Buffer
	enc := json.NewEncoder(&data)
	enc.SetEscapeHTML(false)
	must(t, enc.Encode(r))
	must(t, os.MkdirAll(filepath.Join(s.Dir, r.PhotoID), 0o700))
	must(t, os.WriteFile(filepath.Join(s.Dir, r.PhotoID, "photo.json"), data.Bytes(), 0o600))
	before := files(t, s)

	if _, err := s.Rotate(context.Background(), from, to); err == nil {
		t.Error("rotate says that it moved a record that it could not write")
	}
	if !maps.Equal(files(t, s), before) {
		t.Error("the file changed")
	}
	if _, err := s.Photo(r.PhotoID); err != nil {
		t.Error("the photo cannot be read:", err)
	}
}
