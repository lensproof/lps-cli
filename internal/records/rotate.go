package records

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Rotation is what one Rotate did, and what it left as it was.
type Rotation struct {
	Photos, Labels int // sealed again, now to the new key
	Already        int // photo parts and labels that were sealed to the new key, and open with it
	Plain          int // plain records, which are not sealed and are not touched
	Skipped        []Skipped
}

// Skipped is a photo's part or a label that is as it was, and why. Err matches ErrOtherKey or
// ErrDoesNotOpen, or else the file could not be read.
type Skipped struct {
	PhotoID, CopyID string // CopyID is empty for a photo's part, or its whole folder
	KeyID           string // the key the file names, when it could be read
	Err             error
}

// Rotate seals again to to every photo's part and label that is sealed to from. Those are all
// the files sealed to the records key: a copy's name is sealed with its photo's key, and no id
// comes from the records key. Each file is replaced whole, and only once the new one on disk
// opens with to and holds the same, so a killed run leaves every file whole under one of the
// two keys, and running it again does the rest.
//
// A file that cannot be read or opened is listed in Skipped and left. A file that cannot be
// written stops the run, as ctx does between files, and what was done comes back with the
// error. When nothing is left that may be sealed to from, ReplacedBy says so of from. The caller
// holds the store with HoldStore.
func (s Store) Rotate(ctx context.Context, from, to *Key) (done Rotation, err error) {
	if err := s.private(replacedDir); err != nil {
		return done, err
	}
	photos, err := os.ReadDir(s.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return done, nil
	}
	if err != nil {
		return done, err
	}
	// Records go to this key from here on, also when an earlier rotation replaced it.
	note := s.replacedNote(to.ID())
	err = os.Remove(note)
	if err == nil {
		err = syncDir(filepath.Dir(note))
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return done, err
	}
	for _, photo := range photos {
		switch id := photo.Name(); {
		case !IsID(id):
		case photo.Type()&fs.ModeSymlink != 0:
			// Other readers pass it by. Saying nothing would claim that all was sealed again.
			err := fmt.Errorf("%s is a symlink, which rotate does not follow", filepath.Join(s.Dir, id))
			done.Skipped = append(done.Skipped, Skipped{PhotoID: id, Err: err})
		case photo.IsDir():
			if err := s.rotatePhoto(ctx, id, from, to, &done); err != nil {
				return done, err
			}
		}
	}
	// A part on a third key is not on from. One that failed for another reason may be. With nothing
	// sealed here, as in a wrong folder, no key was replaced.
	mayBeOnFrom := slices.ContainsFunc(done.Skipped, func(k Skipped) bool { return !errors.Is(k.Err, ErrOtherKey) })
	if mayBeOnFrom || done.Photos+done.Labels+done.Already+len(done.Skipped) == 0 {
		return done, nil
	}
	note = s.replacedNote(from.ID())
	if err := mkdirPrivate(filepath.Dir(note)); err != nil {
		return done, err
	}
	return done, replaceFile(note, []byte(to.ID()), func([]byte) error { return nil })
}

// replacedDir holds a file for each key that a rotation replaced, named by its id, with the id of
// the new key in it.
const replacedDir = "replaced"

func (s Store) replacedNote(keyID string) string { return filepath.Join(s.Dir, replacedDir, keyID) }

// ReplacedBy is the id of the key that the records of keyID are on now, after one rotation or more,
// or "" when keyID was not replaced. A record sealed to a replaced key would be left behind on it.
// The caller holds the store or shares it.
func (s Store) ReplacedBy(keyID string) (string, error) {
	if err := s.private(replacedDir); err != nil {
		return "", err
	}
	by := ""
	for seen := map[string]bool{keyID: true}; ; seen[by] = true {
		note := s.replacedNote(cmp.Or(by, keyID))
		data, err := ReadFile(note)
		if errors.Is(err, fs.ErrNotExist) {
			return by, nil
		} else if err != nil {
			return "", err
		}
		// Rotate leaves no circle, but a damaged folder can have one.
		if by = string(data); !keyIDPattern.MatchString(by) || seen[by] {
			return "", fmt.Errorf("%s is damaged", note)
		}
	}
}

// rotatePhoto does one photo's folder, and counts into done.
func (s Store) rotatePhoto(ctx context.Context, photoID string, from, to *Key, done *Rotation) error {
	dir := filepath.Join(s.Dir, photoID)
	var files []fs.DirEntry
	err := s.private(photoID)
	if err == nil {
		files, err = os.ReadDir(dir)
	}
	if err != nil {
		done.Skipped = append(done.Skipped, Skipped{PhotoID: photoID, Err: err})
		return nil
	}
	plain, plainPhoto := 0, false
	for _, file := range files {
		var copyID string
		var parse parser
		switch name := file.Name(); {
		case name == photoFile+".json":
			parse = photoPart(photoID)
		case name == photoFile+".plain.json":
			plainPhoto = true
		case isNamed(name, ".plain.json"):
			plain++
		case isNamed(name, ".label"):
			copyID = strings.TrimSuffix(name, ".label")
			parse = labelFile(photoID, copyID)
		}
		if parse == nil {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		path := filepath.Join(dir, file.Name())
		f, content, err := openSealed(path, parse, from, to)
		switch {
		case err != nil:
			done.Skipped = append(done.Skipped, Skipped{photoID, copyID, f.keyID, err})
		case f.keyID == to.ID():
			done.Already++
		default:
			if err := reseal(path, parse, f, content, to); err != nil {
				return err
			}
			if copyID == "" {
				done.Photos++
			} else {
				done.Labels++
			}
		}
	}
	// As Export counts them: each plain copy, or a plain photo that has none.
	if plain == 0 && plainPhoto {
		plain = 1
	}
	done.Plain += plain
	return nil
}

// isNamed says whether a file's name is an id followed by suffix.
func isNamed(name, suffix string) bool {
	id, ok := strings.CutSuffix(name, suffix)
	return ok && IsID(id)
}

// sealedFile is a file of the store that is sealed to the records key, as it was read.
type sealedFile struct {
	keyID string // the key it names
	// open checks the file and gives what a rotation has to keep: the sealed bytes, and any id
	// they are bound to that the file's place does not fix.
	open func(k *Key) (content [][]byte, err error)
	// seal is the file that holds content, sealed to k.
	seal func(k *Key, content [][]byte) ([]byte, error)
}

// parser reads bytes as the kind of file, in the place, that it was made for.
type parser func(data []byte) (sealedFile, error)

// ErrDamaged is a file in the store that cannot be read as what its name and place say it is.
var ErrDamaged = errors.New("the file is damaged, or it does not belong there")

func unknownForm(version int, suite string) error {
	return fmt.Errorf("the file is sealed in a form this lps does not know: version %d, suite %.64q", version, suite)
}

// photoPart reads the photo.json of one photo's folder.
func photoPart(photoID string) parser {
	return func(data []byte) (sealedFile, error) {
		var r Record
		if json.Unmarshal(data, &r) != nil {
			return sealedFile{}, ErrDamaged
		}
		f := sealedFile{keyID: r.KeyID}
		switch {
		case r.Version != Version || r.Suite != Suite:
			return f, unknownForm(r.Version, r.Suite)
		case r.PhotoID != photoID || r.KeyID == "" || r.OrgID == "" || strings.Contains(r.OrgID, "|") || r.CopyID != "" || r.Copy != "":
			return f, ErrDamaged
		}
		f.open = func(k *Key) ([][]byte, error) {
			index, _, err := k.openIndex(r)
			if err != nil {
				return nil, err
			}
			photo, _, _, err := k.openPhoto(r)
			return [][]byte{[]byte(r.OrgID), index, photo}, err
		}
		f.seal = func(k *Key, content [][]byte) ([]byte, error) {
			sealed := r
			if err := k.sealPhoto(&sealed, content[1], content[2]); err != nil {
				return nil, err
			}
			return json.Marshal(sealed)
		}
		return f, nil
	}
}

// labelFile reads the label of one copy in one photo's folder, with its details when it has them.
func labelFile(photoID, copyID string) parser {
	return func(data []byte) (sealedFile, error) {
		var l Label
		if json.Unmarshal(data, &l) != nil {
			return sealedFile{}, ErrDamaged
		}
		f := sealedFile{keyID: l.KeyID}
		switch {
		case l.Version != Version && l.Version != detailedVersion || l.Suite != Suite:
			return f, unknownForm(l.Version, l.Suite)
		case l.PhotoID != photoID || l.CopyID != copyID || l.KeyID == "" || (l.Version == detailedVersion) != (l.Details != ""):
			return f, ErrDamaged
		}
		f.open = func(k *Key) ([][]byte, error) {
			text, err := k.OpenLabel(l)
			if err == nil && text == "" {
				err = errors.New("the opened label is empty")
			}
			if err != nil || l.Details == "" {
				return [][]byte{[]byte(text)}, err
			}
			details, err := k.openDetails(l)
			return [][]byte{[]byte(text), details}, err
		}
		f.seal = func(k *Key, content [][]byte) ([]byte, error) {
			sealed, err := k.SealLabel(photoID, copyID, string(content[0]))
			if err == nil && len(content) > 1 {
				sealed, err = k.sealDetails(sealed, content[1])
			}
			if err != nil {
				return nil, err
			}
			return json.Marshal(sealed)
		}
		return f, nil
	}
}

// CheckPhoto says why r is not a photo's part that lps keeps and k opens, or gives nil.
func (k *Key) CheckPhoto(r Record) error { return k.checkFile(photoPart(r.PhotoID), r) }

// CheckLabel says the same of a label, with its details.
func (k *Key) CheckLabel(l Label) error { return k.checkFile(labelFile(l.PhotoID, l.CopyID), l) }

func (k *Key) checkFile(parse parser, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := parse(data)
	if err == nil {
		_, err = f.open(k)
	}
	return err
}

// openSealed reads one sealed file and opens it with whichever of the two keys it names. The
// key id is set as soon as the file could be read, also when it then does not open.
func openSealed(path string, parse parser, from, to *Key) (f sealedFile, content [][]byte, err error) {
	// Lstat, because a read follows a symlink, and the rename would replace the link itself.
	info, err := os.Lstat(path)
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("%s is not a regular file", path)
	}
	if err != nil {
		return f, nil, err
	}
	data, err := ReadFile(path)
	if err != nil {
		return f, nil, err
	}
	if f, err = parse(data); err != nil {
		return f, nil, fmt.Errorf("%s: %w", path, err)
	}
	key := from
	switch f.keyID {
	case from.ID():
	case to.ID():
		key = to
	default:
		return f, nil, fmt.Errorf("%w: %q, and the two key files are %s and %s", ErrOtherKey, f.keyID, from.ID(), to.ID())
	}
	content, err = f.open(key)
	return f, content, err
}

// reseal replaces the file at path with content sealed to to. What is on disk has to open with to
// and hold the same before it takes the old file's place.
func reseal(path string, parse parser, f sealedFile, content [][]byte, to *Key) error {
	data, err := f.seal(to, content)
	if err != nil {
		return fmt.Errorf("%s was not replaced: %w", path, err)
	}
	return replaceFile(path, data, func(written []byte) error {
		back, err := parse(written)
		if err != nil {
			return err
		}
		got, err := back.open(to)
		if err == nil && !slices.EqualFunc(got, content, bytes.Equal) {
			err = errors.New("it holds something else")
		}
		return err
	})
}
