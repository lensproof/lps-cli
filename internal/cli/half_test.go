package cli

// A photo's half is its reference picture and fingerprint. Every copy of one photo key has the
// same one, so a record with the right key and a wrong half can stand in for the real one. Ways
// that can hurt a user:
//   - A wrong half with a better fingerprint takes the place of the real one, and lps trace says
//     that no photo looks like the picture.
//   - Wrong halves fill the five places, and lps does not say that the real one was not compared.
//   - lps says that it checked more copies than there are.
//   - The hint names a photo id to delete that is not the one whose picture was sent.
//   - lps copy or import joins a copy to a wrong half that came first, so the copy's own is never
//     kept and lps trace cannot find it.
//   - An export of one's own is taken although another half is under its id, and lps says that it
//     imported copies that cannot be found.
//   - A half that the API wrote again with other bytes is kept twice.
//   - A half kept apart is saved with Lens Proof under an id that is no organization.
//   - A half kept apart is lost or joined by a rotation, or by an export and an import.
//   - lps records save puts the copies of two halves under one photo, so that a crafted record
//     becomes the picture that the organization traces with, and nobody is told.
//   - lps records save refuses one picture that was written twice, or calls a run that timed out
//     a damaged record.
//   - lps copy does not see who a copy kept apart is for, and bills that label again.
//   - A damaged record of another photo stops lps copy while it looks for the copies kept apart.
//   - A photo of an export is kept with no copy, where it can stand in for one that comes later,
//     and nothing says so.
//   - lps says to delete a photo and import its records again, and the person then pays for a
//     copy that they have, because lps no longer knows which file the photo was.

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	stdjpeg "image/jpeg"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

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

	t.Run("a photo with pictures left out for want of a place is counted once", func(t *testing.T) {
		h := newTraceHarness(t)
		mine := newShot(1, toward(0.6))
		h.sealed(mine, "local", label)
		for n := range byte(maxReferences + 1) {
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

// sceneOf is a color reference picture whose pixels depend on n, as a JPEG of that quality.
func sceneOf(n byte, width, height, quality int) []byte {
	m := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			block := byte((x/32 + y/32*8 + 1) * int(2*n+1) * 37)
			m.Set(x, y, color.RGBA{block, byte(x), byte(y * 4), 255})
		}
	}
	var b bytes.Buffer
	if err := stdjpeg.Encode(&b, m, &stdjpeg.Options{Quality: quality}); err != nil {
		panic(err)
	}
	return b.Bytes()
}

func scene(n byte) []byte { return sceneOf(n, 256, 64, 90) }

// ownShot is a photo of one's own, with a picture that has pixels to compare.
func ownShot() shot {
	return shot{key: photoKey(), picture: scene(1), print: toward(0.95), model: "sscd-1"}
}

// copies runs lps copy of a new photo file with the photo key of the record in from, and the API
// answers with answer, and with record when it is not nil.
func (h *traceHarness) copies(photo, from string, answer records.Trace, record *records.Record, flags ...string) map[string]any {
	h.t.Helper()
	h.tr.copied = copyReply(h.t, answer, record, signedJPEG)
	args := []string{"copy", h.file(photo, append(bytes.Clone(jpeg), photo...)), "--for", "Dana", "--photo-key-from", from, "--json"}
	if code := h.run(append(args, flags...)...); code != exitOK {
		h.t.Fatalf("copy: exit %d\n%s", code, h.stdout.String())
	}
	return h.json()
}

// finds fails unless lps trace of a picture that shows s finds the copy.
func (h *traceHarness) finds(s shot, copied records.Trace) map[string]any {
	h.t.Helper()
	h.tr.shows, h.tr.matched = s.picture, copied.Name
	m := h.expect(exitOK, "", h.suspect)
	if m["copyId"] != copyIDOf(copied) {
		h.t.Errorf("trace = %v", m)
	}
	return m
}

func TestACopyIsKeptWithItsOwnHalfBesideAnother(t *testing.T) {
	mine := ownShot()
	for what, c := range map[string]struct {
		change func(s *shot)
		flags  []string
	}{
		"another picture":           {change: func(s *shot) { s.picture = scene(7) }},
		"another fingerprint":       {change: func(s *shot) { s.print = toward(0.5) }},
		"another model":             {change: func(s *shot) { s.model = "sscd-2" }},
		"another picture, unsealed": {change: func(s *shot) { s.picture, s.print = scene(7), toward(0) }, flags: []string{"--plain-record"}},
	} {
		t.Run("lps copy, after a record with "+what, func(t *testing.T) {
			h := newTraceHarness(t)
			wrong := mine
			c.change(&wrong)
			// It claims the organization that the API answers for.
			file := h.recordFile("sender.json", h.trace(wrong, "org_01TEST"))
			h.imports(exitOK, "", append(c.flags, file)...)
			answer := h.trace(mine, "org_01TEST")
			copied := h.copies("photo.jpg", file, answer, nil, c.flags...)
			if m := h.finds(mine, answer); m["label"] != "Dana" || m["photoId"] != copied["photoId"] {
				t.Errorf("trace = %v, copied to %v", m, copied["photoId"])
			}
		})
	}

	t.Run("the API's record is not joined to another picture under its id", func(t *testing.T) {
		h := newTraceHarness(t)
		wrong := mine
		wrong.picture = scene(7)
		alone, err := h.key.Seal("org_01TEST", h.trace(wrong, "org_01TEST"), true)
		if err != nil {
			t.Fatal(err)
		}
		alone.Copy, alone.CopyID = "", ""
		h.imports(exitOK, "", h.recordFile("sender.json", records.Export{Version: 1, Records: []records.Record{alone}, Labels: []records.Label{}}))
		answer := h.trace(mine, "org_01TEST")
		record, err := h.key.Seal("org_01TEST", answer, true)
		if err != nil {
			t.Fatal(err)
		}
		copied := h.copies("photo.jpg", h.recordFile("from.json", h.trace(mine, "org_SENDER")), answer, &record)
		if copied["photoId"] != records.PhotoID(mine.key, "local") {
			t.Errorf("copied to %v", copied["photoId"])
		}
		h.finds(mine, answer)
	})

	t.Run("a photo whose file was changed", func(t *testing.T) {
		h := newTraceHarness(t)
		first := h.trace(mine, "org_01TEST")
		from := h.recordFile("first.json", first)
		h.copies("photo.jpg", from, first, nil)
		changed := mine
		changed.picture = scene(3)
		second := h.trace(changed, "org_01TEST")
		h.copies("changed.jpg", from, second, nil, "--for", "Sam")
		h.finds(changed, second)
		h.finds(mine, first)
	})

	t.Run("one's own trace record after another's", func(t *testing.T) {
		h := newTraceHarness(t)
		wrong := mine
		wrong.picture = scene(7)
		h.imports(exitOK, "", h.recordFile("sender.json", h.trace(wrong, "org_SENDER")))
		own := h.trace(mine, "org_01TEST")
		h.imports(exitOK, "", "--for", "Dana", h.recordFile("own.json", own))
		if m := h.finds(mine, own); m["label"] != "Dana" {
			t.Errorf("trace = %v", m)
		}
	})

	// The ids that a half is kept apart under can be taken too.
	t.Run("after two records with this picture and another fingerprint", func(t *testing.T) {
		h := newTraceHarness(t)
		for i, score := range []float64{0.5, 0.2} {
			wrong := mine
			wrong.print = toward(score)
			h.imports(exitOK, "", h.recordFile("sender"+string(rune('1'+i))+".json", h.trace(wrong, "org_SENDER")))
		}
		own := h.trace(mine, "org_01TEST")
		h.imports(exitOK, "", h.recordFile("own.json", own))
		h.finds(mine, own)
	})
}

// An id that is taken by another photo key is named, with how to free it.
func TestAPlainRecordThatCannotBeKeptSaysWhichPhotoIsInTheWay(t *testing.T) {
	h := newTraceHarness(t)
	mine := ownShot()
	answer := h.trace(mine, "org_01TEST")
	planted := h.trace(newShot(2, toward(0.2)), "org_01TEST")
	planted.PhotoID = answer.PhotoID
	if err := h.store.AddPlain(planted); err != nil {
		t.Fatal(err)
	}
	h.tr.copied = copyReply(t, answer, nil, signedJPEG)
	photo := h.file("photo.jpg", jpeg)
	code := h.run("copy", photo, "--for", "Dana", "--plain-record", "--json")
	message, _ := failureOf(h.json())
	if code != exitInternal || !strings.Contains(message, "under photo "+answer.PhotoID+" has another photo key") ||
		!strings.Contains(message, "`lps records delete "+answer.PhotoID+"`") {
		t.Errorf("exit %d, message %q", code, message)
	}
}

const keepTheKey = "--photo-key-from <a record of it>"

func TestTheAdviceToDeleteAndImportSaysHowToKeepThePhotoKey(t *testing.T) {
	h := newTraceHarness(t)
	mine := ownShot()
	answer := h.trace(mine, "org_01TEST")
	h.tr.copied = copyReply(t, answer, nil, signedJPEG)
	photo := h.file("photo.jpg", jpeg)
	run := func(exit int, args ...string) map[string]any {
		t.Helper()
		h.stdout.Reset()
		if code := h.run(append(args, "--json")...); code != exit {
			t.Fatalf("%v: exit %d\n%s", args, code, h.stdout.String())
		}
		return h.json()
	}
	photoID := run(exitOK, "copy", photo, "--for", "Dana")["photoId"].(string)
	export := filepath.Join(t.TempDir(), "export.json")
	run(exitOK, "records", "export", "-o", export)
	run(exitOK, "records", "delete", photoID, "--yes")
	run(exitOK, "records", "import", export)

	// Long after, when the state folder no longer holds the first run.
	h.now = h.now.Add(31 * 24 * time.Hour)
	sent := len(h.api.requests())
	m := run(exitNeedsNewKey, "copy", photo, "--for", "Dana", "--photo-key-from", filepath.Join(h.store.Dir, photoID, "photo.json"))
	if errCode(m) != "copy_exists" || len(h.api.requests()) != sent {
		t.Errorf("%v", m)
	}

	planted := h.trace(newShot(2, toward(0.2)), "org_01TEST")
	planted.PhotoID = records.PhotoID(mine.key, "org_01PLANTED")
	if err := h.store.AddPlain(planted); err != nil {
		t.Fatal(err)
	}
	from := answer
	from.PhotoID = planted.PhotoID
	m = run(exitRefused, "copy", photo, "--for", "Sam", "--photo-key-from", h.recordFile("from.json", from))
	if _, hint := failureOf(m); errCode(m) != "photo_key_conflict" || !strings.Contains(hint, keepTheKey) {
		t.Errorf("%v", m)
	}
}

func TestAHalfKeptApartStaysThroughARotationAnExportAndAnImport(t *testing.T) {
	h := newSavedHarness(t)
	mine := ownShot()
	wrong := mine
	wrong.picture = scene(7)
	first, second := h.trace(wrong, "org_SENDER"), h.trace(mine, "org_SENDER")
	ids := []string{}
	for i, record := range []records.Trace{first, second} {
		m := h.imports(exitOK, "", h.recordFile("record"+string(rune('1'+i))+".json", record))
		ids = append(ids, listOf(t, m, "copies")[0]["photoId"].(string))
	}
	if ids[0] == ids[1] {
		t.Fatal("the second half was not kept apart, so this proves nothing")
	}

	next := filepath.Join(h.dir, "next-key.pem")
	newKeyFile(t, next)
	h.do(exitOK, "", "records", "rotate", "--to-key", next)
	h.vars["LPS_RECORDS_KEY"] = next
	export := filepath.Join(h.dir, "export.json")
	h.do(exitOK, "", "records", "export", "-o", export)
	for _, id := range ids {
		h.do(exitOK, "", "records", "delete", id, "--yes")
	}
	h.do(exitOK, "", "records", "import", export)

	h.finds(wrong, first)
	h.finds(mine, second)
}

func TestCopyCountsTheLabelOfACopyKeptApart(t *testing.T) {
	for what, flags := range map[string][]string{"sealed": nil, "unsealed": {"--plain-record"}} {
		t.Run(what, func(t *testing.T) {
			h := newTraceHarness(t)
			mine := ownShot()
			wrong := mine
			wrong.picture = scene(7)
			h.imports(exitOK, "", append(flags, h.recordFile("sender.json", h.trace(wrong, "org_SENDER")))...)
			own := h.recordFile("own.json", h.trace(mine, "org_01TEST"))
			m := h.imports(exitOK, "", append(flags, "--for", "Dana", own)...)
			if listOf(t, m, "copies")[0]["photoId"] == records.PhotoID(mine.key, "local") {
				t.Fatal("the copy was not kept apart, so this proves nothing")
			}

			h.tr.copied = copyReply(t, h.trace(mine, "org_01TEST"), nil, signedJPEG)
			sent := len(h.api.requests())
			h.stdout.Reset()
			args := append(flags, "copy", h.file("edited.jpg", append(bytes.Clone(jpeg), 'x')), "--for", "Dana", "--photo-key-from", own, "--json")
			args = append(args[len(flags):], flags...)
			if code := h.run(args...); code != exitNeedsNewKey || errCode(h.json()) != "copy_exists" || len(h.api.requests()) != sent {
				t.Errorf("exit %d\n%s", code, h.stdout.String())
			}
		})
	}
}

func TestCopyIsNotStoppedByADamagedRecordOfAnotherPhoto(t *testing.T) {
	h := newTraceHarness(t)
	mine := ownShot()
	own := h.recordFile("own.json", h.trace(mine, "org_01TEST"))
	other := filepath.Join(h.store.Dir, strings.Repeat("e", 32))
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, strings.Repeat("f", 32)+".json"), []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.tr.copied = copyReply(t, h.trace(mine, "org_01TEST"), nil, signedJPEG)
	if code := h.run("copy", h.file("photo.jpg", jpeg), "--for", "Dana", "--photo-key-from", own, "--json"); code != exitOK {
		t.Errorf("exit %d\n%s", code, h.stdout.String())
	}
}

func TestOnlyTheSameHalfIsJoined(t *testing.T) {
	mine := ownShot()
	if again := sceneOf(1, 256, 64, 60); bytes.Equal(again, mine.picture) {
		t.Fatal("the two qualities give the same bytes, so they prove nothing")
	}
	for what, c := range map[string]struct {
		change func(s *shot)
		joined bool
	}{
		"the same":                             {change: func(*shot) {}, joined: true},
		"its picture written at quality 60":    {change: func(s *shot) { s.picture = sceneOf(1, 256, 64, 60) }, joined: true},
		"a fingerprint with a cosine of 0.99":  {change: func(s *shot) { s.print = toward(0.90) }, joined: true},
		"a fingerprint with a cosine of 0.97":  {change: func(s *shot) { s.print = toward(0.85) }},
		"another model":                        {change: func(s *shot) { s.model = "sscd-2" }},
		"another picture":                      {change: func(s *shot) { s.picture = scene(2) }},
		"its picture in another size":          {change: func(s *shot) { s.picture = sceneOf(1, 256, 72, 90) }},
		"a picture that differs in one corner": {change: func(s *shot) { s.picture = cornered(t, mine.picture) }},
	} {
		t.Run(what, func(t *testing.T) {
			h := newTraceHarness(t)
			h.sealed(mine, "org_01TEST", "Kim Poe")
			next := mine
			c.change(&next)
			m := h.imports(exitOK, "", h.recordFile("record.json", h.trace(next, "org_01TEST")))
			want := records.PhotoID(mine.key, "local")
			if c.joined {
				want = records.PhotoID(mine.key, "org_01TEST")
			}
			if got := listOf(t, m, "copies")[0]["photoId"]; got != want {
				t.Errorf("kept under %v, want %s", got, want)
			}
		})
	}
}

// cornered is picture with a sixteenth of it painted white.
func cornered(t *testing.T, picture []byte) []byte {
	t.Helper()
	m, err := stdjpeg.Decode(bytes.NewReader(picture))
	if err != nil {
		t.Fatal(err)
	}
	painted := image.NewRGBA(m.Bounds())
	for y := range m.Bounds().Dy() {
		for x := range m.Bounds().Dx() {
			painted.Set(x, y, m.At(x, y))
			if x < 64 && y < 16 {
				painted.Set(x, y, color.White)
			}
		}
	}
	var b bytes.Buffer
	if err := stdjpeg.Encode(&b, painted, &stdjpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestImportSaysAPhotoHasNoCopyWhenTheFileHasOnlyAJunkOne(t *testing.T) {
	h := newTraceHarness(t)
	export, _ := h.exportOf(h.key, ownShot())
	export.Labels = []records.Label{}
	for i := range export.Records {
		if export.Records[i].CopyID != "" {
			export.Records[i].CopyID, export.Records[i].Photo, export.Records[i].Index = "junk", "", ""
		}
	}
	m := h.imports(exitRefused, "record_unreadable", h.recordFile("export.json", export))
	if m["photosKeptWithoutCopies"] != 1.0 {
		t.Errorf("%v", m)
	}
}

func TestAnExportIsNotJoinedToAnotherHalf(t *testing.T) {
	h := newTraceHarness(t)
	mine := ownShot()
	export, kept := h.exportOf(h.key, mine)
	photoID := kept[0].PhotoID
	name, err := records.OpenCopy(mine.key, kept[0])
	if err != nil {
		t.Fatal(err)
	}
	// The sender's file holds a photo's part and no copy, under the id of one's own.
	wrong := mine
	wrong.picture = scene(7)
	alone, err := h.key.Seal("org_01TEST", h.trace(wrong, "org_01TEST"), true)
	if err != nil {
		t.Fatal(err)
	}
	alone.Copy, alone.CopyID = "", ""
	sender := h.recordFile("sender.json", records.Export{Version: 1, Records: []records.Record{alone}, Labels: []records.Label{}})
	m := h.imports(exitOK, "", sender)
	if m["photosKeptWithoutCopies"] != 1.0 || !strings.Contains(notices(m), "Kept 1 photo for which the file had no copy") {
		t.Errorf("%v", m)
	}

	before := recordsFiles(t, h.store)
	file := h.recordFile("own.json", export)
	m = h.imports(exitRefused, "photo_key_conflict", file)
	message, hint := failureOf(m)
	if !strings.Contains(message, photoID) || !strings.Contains(hint, "not the picture of this photo") ||
		!strings.Contains(hint, "`lps records delete "+photoID+"`") || !strings.Contains(hint, "import your own file again") || !strings.Contains(hint, keepTheKey) {
		t.Errorf("message %q, hint %q", message, hint)
	}
	// The photo and its copy are each named, and nothing of either is kept, the label included.
	if tally(t, m) != [4]int{0, 0, 0, 2} || m["photosKeptWithoutCopies"] != 0.0 || !maps.Equal(recordsFiles(t, h.store), before) {
		t.Errorf("%v", m)
	}

	if code := h.run("records", "delete", photoID, "--yes"); code != exitOK {
		t.Fatal(code, h.stderr.String())
	}
	m = h.imports(exitOK, "", file)
	if tally(t, m) != [4]int{1, 0, 1, 0} || m["photosKeptWithoutCopies"] != 0.0 {
		t.Errorf("%v", m)
	}
	copied := records.Trace{Key: h.keys[0], Name: name}
	h.finds(mine, copied)

	// One sealed again, of the same half, is no conflict.
	again, _ := h.exportOf(h.key, mine)
	if m = h.imports(exitOK, "", h.recordFile("again.json", again)); tally(t, m) != [4]int{1, 0, 1, 0} {
		t.Errorf("%v", m)
	}
}

const testOrg, asideOrg = "org_01TEST", "local-0000000000000000"

// sentFor is how many records of the photo save sent.
func (h *savedHarness) sentFor(photoID string) (n int) {
	for _, r := range h.sentTo("/v1/records") {
		var sent records.Record
		if json.Unmarshal(r.body, &sent) != nil || sent.PhotoID == photoID {
			n++
		}
	}
	return n
}

func TestSaveDoesNotSendTwoHalvesUnderOnePhoto(t *testing.T) {
	for what, orgs := range map[string][2]string{ // of one's own half and of the crafted one
		"both local, own first":        {"local", asideOrg},
		"both local, crafted first":    {asideOrg, "local"},
		"crafted for the organization": {"local", testOrg},
		"own for the organization":     {testOrg, "local"},
	} {
		t.Run(what, func(t *testing.T) {
			h := newSavedHarness(t)
			mine := ownShot()
			crafted := mine
			crafted.picture = scene(7)
			ownName, own := h.sealed(mine, orgs[0], "Kim Poe")
			_, bad := h.sealed(crafted, orgs[1], "Sam Roe")
			other := newShot(2, toward(0.5))
			h.sealed(other, "local", "")

			m := h.do(exitRefused, "photo_key_conflict", "records", "save", "--org", testOrg)
			target := records.PhotoID(mine.key, testOrg)
			if h.sentFor(target) != 0 || len(h.opened(records.PhotoID(other.key, testOrg))) != 1 {
				t.Errorf("sent %d records of the photo", h.sentFor(target))
			}
			message, hint := failureOf(m)
			if !strings.Contains(message, own.PhotoID) || !strings.Contains(message, bad.PhotoID) ||
				!strings.Contains(hint, "may not be the picture of this photo") || !strings.Contains(hint, "`lps records delete <photoId>`") ||
				!strings.Contains(hint, "If both are your own, delete neither") {
				t.Errorf("message %q, hint %q", message, hint)
			}
			here := []string{}
			for _, row := range listOf(t, m, "skipped") {
				if row["photoId"] != target || row["code"] != "photo_key_conflict" {
					t.Errorf("skipped %v", row)
				}
				here = append(here, row["localPhotoId"].(string))
			}
			if !slices.Equal(sorted(here...), sorted(own.PhotoID, bad.PhotoID)) {
				t.Errorf("skipped names %v", here)
			}

			h.do(exitOK, "", "records", "delete", bad.PhotoID, "--yes")
			h.do(exitOK, "", "records", "save", "--org", testOrg)
			_, saved := h.cab.find(target)
			if saved == nil {
				t.Fatal("the photo was not saved after the delete")
			}
			if _, picture, err := h.key.OpenPhoto(saved.photo); err != nil || !bytes.Equal(picture, mine.picture) {
				t.Errorf("another picture was saved (%v)", err)
			}
			if got := h.opened(target); !slices.Equal(got, []string{ownName}) {
				t.Errorf("saved %d copies", len(got))
			}
		})
	}

	// A file that was changed between two copies leaves two halves that are both one's own. They
	// are saved as before import was there: together, under the first picture.
	for what, orgs := range map[string][2]string{
		"both one's own, local":                    {"local", asideOrg},
		"both one's own, one for the organization": {testOrg, "local"},
	} {
		for _, indexed := range []string{"both", "both, and the second is listed first", "the first", "the second"} {
			t.Run(what+", made here: "+indexed, func(t *testing.T) {
				h := newSavedHarness(t)
				mine := ownShot()
				for (records.PhotoID(mine.key, orgs[0]) > records.PhotoID(mine.key, orgs[1])) != strings.HasSuffix(indexed, "listed first") {
					mine = ownShot()
				}
				changed := mine
				changed.picture = scene(7)
				firstName, first := h.sealed(mine, orgs[0], "")
				secondName, second := h.sealed(changed, orgs[1], "")
				for i, r := range []records.Record{first, second} {
					if strings.HasPrefix(indexed, "both") || indexed == []string{"the first", "the second"}[i] {
						if err := h.store.SetIndex(strings.Repeat(strconv.Itoa(i), 64), r.PhotoID); err != nil {
							t.Fatal(err)
						}
					}
				}
				target := records.PhotoID(mine.key, testOrg)
				if !strings.HasPrefix(indexed, "both") {
					h.do(exitRefused, "photo_key_conflict", "records", "save", "--org", testOrg)
					if n := h.sentFor(target); n != 0 {
						t.Errorf("sent %d records", n)
					}
					return
				}
				h.do(exitOK, "", "records", "save", "--org", testOrg)
				if got := h.opened(target); !slices.Equal(got, sorted(firstName, secondName)) {
					t.Errorf("saved %d copies", len(got))
				}
				_, saved := h.cab.find(target)
				if _, picture, err := h.key.OpenPhoto(saved.photo); err != nil || !bytes.Equal(picture, mine.picture) {
					t.Errorf("the first picture was not the one saved (%v)", err)
				}
			})
		}
	}

	t.Run("one picture written again with other bytes is saved as one", func(t *testing.T) {
		h := newSavedHarness(t)
		mine := ownShot()
		again := mine
		again.picture = sceneOf(1, 256, 64, 60)
		first, _ := h.sealed(mine, "local", "")
		second, _ := h.sealed(again, asideOrg, "")
		h.do(exitTryLater, "deadline_exceeded", "records", "save", "--org", testOrg, "--timeout", "1ns")
		if n := len(h.sentTo("/v1/records")); n != 0 {
			t.Errorf("%d records sent after the time ran out", n)
		}
		h.do(exitOK, "", "records", "save", "--org", testOrg)
		if got := h.opened(records.PhotoID(mine.key, testOrg)); !slices.Equal(got, sorted(first, second)) {
			t.Errorf("saved %d copies", len(got))
		}
	})

	t.Run("a refusal of another photo does not take the place of the conflict", func(t *testing.T) {
		h := newSavedHarness(t)
		mine := ownShot()
		crafted := mine
		crafted.picture = scene(7)
		h.sealed(mine, "local", "")
		h.sealed(crafted, asideOrg, "")
		other := newShot(2, toward(0.5))
		h.sealed(other, "local", "")
		h.instead = func(r got) (reply, bool) {
			return reply{status: 404, code: "photo_not_found"}, r.path == "/v1/records"
		}
		if m := h.do(exitRefused, "photo_key_conflict", "records", "save", "--org", testOrg); len(listOf(t, m, "skipped")) != 3 {
			t.Errorf("%v", m["skipped"])
		}
	})

	t.Run("nor does a later half that cannot be read", func(t *testing.T) {
		h := newSavedHarness(t)
		mine := ownShot()
		h.sealed(mine, testOrg, "")
		junk := mine
		junk.picture = []byte("no picture")
		h.sealed(junk, "local", "")

		h.do(exitRefused, "record_unreadable", "records", "save", "--org", testOrg)
		if n := h.sentFor(records.PhotoID(mine.key, testOrg)); n != 0 {
			t.Errorf("sent %d records of the photo", n)
		}
	})

	t.Run("a half that does not open lets no other through", func(t *testing.T) {
		h := newSavedHarness(t)
		mine := ownShot()
		h.sealed(mine, "local", "")
		another, err := records.NewKey()
		if err != nil {
			t.Fatal(err)
		}
		crafted := mine
		crafted.picture = scene(7)
		h.keepSealed(another, h.trace(crafted, testOrg), testOrg, "")
		other := newShot(2, toward(0.5))
		h.sealed(other, "local", "")

		h.do(exitRefused, "record_other_key", "records", "save", "--org", testOrg)
		if n := h.sentFor(records.PhotoID(mine.key, testOrg)); n != 0 || len(h.opened(records.PhotoID(other.key, testOrg))) != 1 {
			t.Errorf("sent %d records of the photo", n)
		}
	})
}

func TestAHalfKeptApartIsSavedAsALocalOneIs(t *testing.T) {
	h := newSavedHarness(t)
	mine := ownShot()
	h.sealed(mine, "local", "Kim Poe")
	other := mine
	other.picture = scene(7)
	second := h.trace(other, "org_SENDER")
	m := h.imports(exitOK, "", h.recordFile("record.json", second))
	apart := listOf(t, m, "copies")[0]["photoId"]
	if apart == records.PhotoID(mine.key, "local") {
		t.Fatal("the second half was not kept apart, so this proves nothing")
	}
	// The two are not saved together, so the first one goes.
	h.do(exitOK, "", "records", "delete", records.PhotoID(mine.key, "local"), "--yes")
	h.do(exitOK, "", "records", "save", "--org", "org_01TEST")
	if got := h.opened(records.PhotoID(mine.key, "org_01TEST")); !slices.Equal(got, []string{second.Name}) {
		t.Errorf("saved %d copies", len(got))
	}
	for _, r := range h.sentTo("/v1/records") {
		var sent records.Record
		if json.Unmarshal(r.body, &sent) != nil || sent.OrgID != "org_01TEST" {
			t.Errorf("sent for organization %q", sent.OrgID)
		}
	}
	// The id it is kept apart under is no organization.
	h.do(exitUsage, "usage", "records", "save", "--org", "local-0123456789abcdef")
}
