package cli

// A photo's half is its reference picture and fingerprint. Every copy of one photo key has the
// same one, so a record with the right key and a wrong half can stand in for the real one. Ways
// that can hurt a user:
//   - A wrong half with a better fingerprint takes the place of the real one, and lps trace says
//     that no photo looks like the picture.
//   - Wrong halves fill the five places, and lps does not say that the real one was not compared.
//   - lps says that it checked more copies than there are.
//   - The hint names a photo id to delete that is not the one whose picture was sent.

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/lensproof/lps-cli/internal/records"
)

// otherHalf is s under the same photo key, with another picture and a fingerprint that scores
// score.
func otherHalf(s shot, n byte, score float64) shot {
	s.picture, s.print = append(bytes.Clone(smallJPEG), 'q', n), toward(score)
	return s
}

func TestTraceComparesEveryPictureKeptForAPhotoKey(t *testing.T) {
	t.Run("a second picture with a better fingerprint does not hide the first", func(t *testing.T) {
		h := newTraceHarness(t)
		mine := newShot(1, toward(0.95))
		name, record := h.sealed(mine, "local", label)
		h.sealed(otherHalf(mine, 9, 1), "org_01OTHER", "")
		h.tr.shows, h.tr.matched = mine.picture, name
		m := h.expect(exitOK, "", h.suspect)
		if m["copyId"] != record.CopyID || m["label"] != label {
			t.Errorf("%v", m)
		}
	})

	t.Run("each picture that matches is asked about, and each copy is counted once", func(t *testing.T) {
		h := newTraceHarness(t)
		mine := newShot(1, toward(0.95))
		other := otherHalf(mine, 9, 1)
		first, _ := h.sealed(mine, "local", "")
		second, _ := h.sealed(other, "org_01OTHER", "")
		h.tr.shows, h.tr.also = other.picture, [][]byte{mine.picture}
		m := h.expect(exitNoMatch, "", h.suspect)
		asked := h.sentTo("/v1/traces")
		if len(asked) != 2 || m["copiesChecked"] != float64(2) {
			t.Fatalf("%d trace requests, %v", len(asked), m)
		}
		for i, want := range [][]byte{other.picture, mine.picture} {
			names := sorted(copiesOf(t, asked[i]).Names...)
			if !bytes.Equal(formOf(t, asked[i])["reference"][0], want) || !slices.Equal(names, sorted(first, second)) {
				t.Errorf("request %d asked about %d copies with another picture", i, len(names))
			}
		}
	})

	t.Run("pictures left out for want of a place are counted", func(t *testing.T) {
		h := newTraceHarness(t)
		mine := newShot(1, toward(0.6))
		h.sealed(mine, "local", label)
		for n := range byte(maxReferences) {
			h.sealed(otherHalf(mine, n, 0.9), "org_0"+string(rune('1'+n)), "")
		}
		m := h.expect(exitNoMatch, "", h.suspect)
		if m["photosNotCompared"] != float64(1) || m["reason"] != "not_compared" {
			t.Errorf("%v", m)
		}
	})

	t.Run("one picture kept under two ids takes one place", func(t *testing.T) {
		h := newTraceHarness(t)
		mine := newShot(1, toward(0.9))
		h.sealed(mine, "local", "")
		h.sealed(mine, "org_01TEST", "")
		h.expect(exitNoMatch, "", h.suspect)
		h.comparedIn(mine)
	})

	t.Run("the hint names the id of each picture that was sent", func(t *testing.T) {
		h := newTraceHarness(t)
		mine := newShot(1, toward(0.8))
		h.sealed(mine, "local", label)
		h.sealed(otherHalf(mine, 9, 0.9), "org_01OTHER", "")
		h.api.answer = func(r got) reply {
			if r.path == "/v1/matches" {
				return reply{status: 422, code: "unreadable_file"}
			}
			return h.tr.answer(r)
		}
		want := ": " + records.PhotoID(mine.key, "org_01OTHER") + ", " + records.PhotoID(mine.key, "local") + "."
		if _, hint := failureOf(h.expect(exitRefused, "unreadable_file", h.suspect)); !strings.Contains(hint, want) {
			t.Errorf("hint = %q, want %q in it", hint, want)
		}
	})
}
