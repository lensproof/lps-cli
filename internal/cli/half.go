package cli

// A photo's half is its reference picture and fingerprint. Every copy of one photo key has the
// same one, so a copy joins a kept half only when it is that half: a record with the right key
// and a wrong half would otherwise stand in for the real one. Where two differ, both are kept,
// under two photo ids, and lps trace compares both.

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	hexenc "encoding/hex"
	"encoding/json"
	"errors"
	"image"
	"image/draw"
	"io/fs"
	"iter"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/lensproof/lps-cli/internal/records"
)

const (
	// samePrint is the least cosine of two fingerprints of one picture.
	samePrint = 0.98
	// samePixelDiff is the most that the color channels of one picture differ on average, of 255,
	// when the API writes it again with other bytes.
	samePixelDiff = 4
	// maxCompared is the most halves that one copy's picture is compared with pixel by pixel. More
	// than one is rare, and someone else's file can hold thousands.
	maxCompared = 4
)

// isLocal says whether org is not an organization's id: "local", or the text that a half is kept
// under beside another one of the same photo key.
func isLocal(org string) bool { return org == localOrg || strings.HasPrefix(org, localOrg+"-") }

// orgTexts is the organization texts to keep a half under, in the order they are tried: org when
// one is known, then "local", and then texts named for the picture.
func orgTexts(org string, picture []byte) iter.Seq[string] {
	sum := sha256.Sum256(picture)
	aside := localOrg + "-" + hexenc.EncodeToString(sum[:8])
	return func(yield func(string) bool) {
		if org != "" && org != localOrg && !yield(org) {
			return
		}
		if !yield(localOrg) || !yield(aside) {
			return
		}
		for n := 2; yield(aside + "-" + strconv.Itoa(n)); n++ {
		}
	}
}

// keptApart is the photo ids of the records of this photo key that are under no organization's
// id. A second half of a key is kept under such an id, and who its copies are for counts as much.
// A folder that cannot be read is passed over, so that a damaged record of another photo stops
// no copy. checkKept still reads the ids that the new copy could join.
//
// all also has the ids under an organization's id. Who their copies are for counts too, and a new
// copy does not join them, because the organization can be a sender's.
func keptApart(store records.Store, photoKey []byte, encoded string) (ids, all []string, err error) {
	folders, err := os.ReadDir(store.Dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, nil, err
	}
	damaged, orgs := map[string]error{}, []string(nil)
	for _, folder := range folders {
		entries, err := store.Photo(folder.Name())
		if err != nil {
			damaged[folder.Name()] = err
			orgs = append(orgs, organizationsIn(filepath.Join(store.Dir, folder.Name()))...)
			continue
		}
		for _, e := range entries {
			if e.Sealed {
				org := cmp.Or(e.Record.OrgID, e.Photo.OrgID)
				orgs = append(orgs, org)
				if records.PhotoID(photoKey, org) == e.PhotoID {
					all = append(all, e.PhotoID)
					if isLocal(org) {
						ids = append(ids, e.PhotoID)
					}
				}
			} else if p, err := store.PlainPhotoOf(e.PhotoID); err == nil && p.Key == encoded {
				ids, all = append(ids, e.PhotoID), append(all, e.PhotoID)
			}
		}
	}
	// A damaged record of another photo is not in this copy's way. Its id says which photo it is of, with an
	// organization that any record here names.
	for _, org := range orgs {
		if err := damaged[records.PhotoID(photoKey, org)]; err != nil {
			return nil, nil, err
		}
	}
	return ids, all, nil
}

// organizationsIn are the organizations that the sealed records in a photo folder name, as far as they can be read.
func organizationsIn(folder string) (orgs []string) {
	files, _ := os.ReadDir(folder)
	for _, file := range files {
		var r records.Record
		if data, err := os.ReadFile(filepath.Join(folder, file.Name())); err == nil && json.Unmarshal(data, &r) == nil && r.OrgID != "" {
			orgs = append(orgs, r.OrgID)
		}
	}
	return orgs
}

var photosWait = 10 * time.Second

// photosHeld says that this run has waited for the lock in vain.
var photosHeld atomic.Bool

// holdPhotos keeps two runs from choosing one photo id for two halves. It goes on after 10
// seconds, and does not wait again in this run, because a run that was suspended may hold the lock and this copy can be billed already.
func holdPhotos(ctx context.Context, store records.Store) (unlock func()) {
	if photosHeld.Load() {
		return func() {}
	}
	waiting, cancel := context.WithTimeout(ctx, photosWait)
	defer cancel()
	unlock, err := store.HoldPhotos(waiting)
	if err != nil {
		photosHeld.Store(true)
		return func() {}
	}
	return unlock
}

// traceHalf is the half that a trace record holds.
func traceHalf(t records.Trace) photoPrint {
	// What does not decode is left empty, and is no kept half's equal.
	half := photoPrint{model: t.FingerprintModel}
	half.picture, _ = base64.StdEncoding.DecodeString(t.Picture)
	_ = json.Unmarshal(t.Fingerprint, &half.numbers)
	return half
}

// joiner looks for the kept half that a copy goes with.
type joiner struct {
	store    records.Store
	key      *records.Key
	own      photoPrint // of the copy
	compared int        // how many kept pictures were compared with own pixel by pixel
}

// joins says whether the copy goes with the half kept at e. It does when the two are one. It also
// does when the kept one is damaged, so that reading the copy back refuses it instead of
// putting the copy elsewhere. With one of another records key it does not: the copy is billed by
// now, and could not be read back there. After maxCompared pictures only one with the same bytes joins, and
// the copy is kept apart otherwise.
func (j *joiner) joins(ctx context.Context, e records.Entry) (bool, error) {
	if j.key != nil && e.Sealed && e.Photo.KeyID != "" && e.Photo.KeyID != j.key.ID() {
		return false, nil
	}
	_, kept, err := openPrint(j.store, j.key, e)
	if err != nil {
		return true, nil
	}
	if alike(kept, j.own) && !bytes.Equal(kept.picture, j.own.picture) {
		if j.compared++; j.compared > maxCompared {
			return false, nil
		}
	}
	return sameHalf(ctx, kept, j.own)
}

// alike says whether a and b have the fingerprint of one picture.
func alike(a, b photoPrint) bool {
	if a.model != b.model || len(a.numbers) != len(b.numbers) {
		return false
	}
	c, ok := cosine(a.numbers, b.numbers)
	return ok && c >= samePrint
}

// sameHalf says whether a and b are one half. Its error is that ctx ended.
func sameHalf(ctx context.Context, a, b photoPrint) (bool, error) {
	if !alike(a, b) {
		return false, nil
	}
	if bytes.Equal(a.picture, b.picture) {
		return true, nil
	}
	var pixels [2]*image.RGBA
	for i, data := range [][]byte{a.picture, b.picture} {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		m, ok := usablePicture(data)
		if !ok {
			return false, nil
		}
		pixels[i] = image.NewRGBA(image.Rect(0, 0, m.Bounds().Dx(), m.Bounds().Dy()))
		draw.Draw(pixels[i], pixels[i].Rect, m, m.Bounds().Min, draw.Src)
	}
	if pixels[0].Rect != pixels[1].Rect {
		return false, nil
	}
	sum := 0
	for i, v := range pixels[0].Pix {
		d := int(v) - int(pixels[1].Pix[i])
		sum += max(d, -d)
	}
	// Alpha is 255 in both, so the sum is that of the three color channels.
	return sum <= samePixelDiff*3*pixels[0].Rect.Dx()*pixels[0].Rect.Dy(), nil
}
