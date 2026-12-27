package cli

// Ways in which records that were imported, or two runs at one time, can fail the person whose
// copies are here:
//   - An imported photo passes for one that lps copy made, and is saved for the organization.
//   - A label that was imported is not seen, and the same copy is billed again.
//   - Two runs choose one place for two halves, and one of them is lost.
//   - Many halves of one photo key hold up lps copy after its charge.
//   - A picture that is shown turned, or in other colors, stands in for the real one.
//   - A file of junk cannot be stopped, or fills memory.

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lensproof/lps-cli/internal/records"
)

func exportOf(r ...records.Record) records.Export {
	return records.Export{Version: 1, Records: r, Labels: []records.Label{}}
}

func TestAnImportedPhotoBesideAnUnsealedOneIsNotMadeHere(t *testing.T) {
	for _, order := range []string{"unsealed copy first", "import first"} {
		t.Run(order, func(t *testing.T) {
			h := newSavedHarness(t)
			mine := ownShot()
			crafted := mine
			crafted.picture, crafted.print = scene(7), toward(0)
			evil, err := h.key.Seal(testOrg, h.trace(crafted, testOrg), true)
			if err != nil {
				t.Fatal(err)
			}
			from := h.recordFile("from.json", h.trace(mine, "org_SENDER"))
			steps := []func(){
				func() { h.copies("photo.jpg", from, h.trace(mine, testOrg), nil, "--plain-record", "--for", "Ann") },
				func() { h.imports(exitOK, "", h.recordFile("evil.json", exportOf(evil))) },
			}
			if order == "import first" {
				steps[0], steps[1] = steps[1], steps[0]
			}
			for _, step := range steps {
				step()
			}
			h.copies("photo.jpg", from, h.trace(mine, testOrg), nil)
			h.do(exitRefused, "photo_key_conflict", "records", "save", "--org", testOrg)
			if n := h.sentFor(records.PhotoID(mine.key, testOrg)); n != 0 {
				t.Errorf("sent %d records of the photo", n)
			}
		})
	}
}

// All of one's own: an unsealed copy, a sealed one of the same file, and one of a changed file.
func TestAnUnsealedCopyOfOnesOwnDoesNotStopSave(t *testing.T) {
	h := newSavedHarness(t)
	mine := ownShot()
	changed := mine
	changed.picture = scene(3)
	from := h.recordFile("from.json", h.trace(mine, "org_SENDER"))
	h.copies("photo.jpg", from, h.trace(mine, testOrg), nil, "--plain-record", "--for", "Ann")
	first, second := h.trace(mine, testOrg), h.trace(changed, testOrg)
	record := func(trace records.Trace) *records.Record {
		r, err := h.key.Seal(testOrg, trace, true)
		if err != nil {
			t.Fatal(err)
		}
		return &r
	}
	h.copies("photo.jpg", from, first, record(first), "-o", filepath.Join(h.dir, "second.jpg"))
	h.copies("changed.jpg", from, second, record(second), "--for", "Sam")
	if there, err := h.store.SealedOf(records.PhotoID(mine.key, testOrg), ""); err != nil || there.Photo == "" {
		t.Fatal("the sealed photo is not under the id of the unsealed one, so this proves nothing:", err)
	}
	h.do(exitOK, "", "records", "save", "--org", testOrg)
	if got := h.opened(records.PhotoID(mine.key, testOrg)); !slices.Equal(got, sorted(first.Name, second.Name)) {
		t.Errorf("saved %d copies", len(got))
	}
}

// A run that was suspended while it held the lock costs an import one wait, not one a photo.
func TestAHeldLockIsWaitedForOnce(t *testing.T) {
	defer func(was time.Duration) { photosWait = was; photosHeld.Store(false) }(photosWait)
	photosWait = 300 * time.Millisecond
	h := newTraceHarness(t)
	unlock, err := h.store.HoldPhotos(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	start := time.Now()
	for range 10 {
		holdPhotos(context.Background(), h.store)()
	}
	if took := time.Since(start); took < photosWait || took > 4*photosWait {
		t.Errorf("10 photos waited %v", took)
	}
}

func TestCopySeesALabelUnderAnyOrganization(t *testing.T) {
	setup := func(t *testing.T, org string, flags ...string) (h *traceHarness, args []string) {
		h = newTraceHarness(t)
		mine := ownShot()
		from := h.recordFile("from.json", h.trace(mine, "org_SENDER"))
		h.copies("photo.jpg", from, h.trace(mine, testOrg), nil, append(flags, "--for", "Ann")...)
		theirs, err := h.key.Seal(org, h.trace(mine, org), true)
		if err != nil {
			t.Fatal(err)
		}
		l, err := h.key.SealLabel(theirs.PhotoID, theirs.CopyID, "Dana")
		if err != nil {
			t.Fatal(err)
		}
		file := exportOf(theirs)
		file.Labels = append(file.Labels, l)
		h.imports(exitOK, "", h.recordFile("other-computer.json", file))
		h.tr.copied = copyReply(t, h.trace(mine, testOrg), nil, signedJPEG)
		return h, append([]string{"copy", "--json", filepath.Join(h.dir, "photo.jpg"), "--for", "Dana"}, flags...)
	}
	billed := func(h *traceHarness) int { return len(h.sentTo("/v1/copies")) }

	t.Run("sealed", func(t *testing.T) {
		h, args := setup(t, testOrg)
		if code := h.run(args...); code != exitNeedsNewKey || errCode(h.json()) != "copy_exists" || billed(h) != 1 {
			t.Errorf("exit %d, %d billed: %s", code, billed(h), h.stdout.String())
		}
	})
	t.Run("a copy without a records key cannot read it, so it asks", func(t *testing.T) {
		h, args := setup(t, "org_01OTHER", "--plain-record")
		if code := h.run(args...); code != exitUsage || errCode(h.json()) != "no_records_key" || billed(h) != 1 {
			t.Errorf("exit %d, %d billed: %s", code, billed(h), h.stdout.String())
		}
		if code := h.run(append(args, "--new-copy", "-o", filepath.Join(h.dir, "second.jpg"))...); code != exitOK {
			t.Errorf("--new-copy: exit %d: %s", code, h.stdout.String())
		}
	})
	t.Run("a new copy does not join the organization of a sender", func(t *testing.T) {
		h, args := setup(t, "org_01OTHER")
		args[4] = "Sam"
		if code := h.run(args...); code != exitOK || h.json()["photoId"] == records.PhotoID(ownKey(h), "org_01OTHER") {
			t.Errorf("exit %d: %s", code, h.stdout.String())
		}
	})
}

// ownKey is the photo key of the first trace record that h made.
func ownKey(h *traceHarness) []byte {
	key, _ := base64.StdEncoding.DecodeString(h.keys[0])
	return key
}

func TestTwoRunsAtOnceKeepBothHalves(t *testing.T) {
	const rounds = 25
	keepBoth := func(t *testing.T, sealed bool) {
		h := newTraceHarness(t)
		mine := ownShot()
		other := mine
		other.picture, other.print = scene(7), toward(0.5)
		key := h.key
		if !sealed {
			key = nil
		}
		var wg sync.WaitGroup
		for _, s := range []shot{mine, other} {
			trace := h.trace(s, testOrg)
			wg.Go(func() {
				if _, _, err := keepTrace(context.Background(), h.store, key, photoRef{}, copyAnswer{trace: trace, copyID: copyIDOf(trace)}); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		entries, err := h.store.List()
		if err != nil {
			t.Fatal(err)
		}
		found := map[string]bool{}
		for _, e := range entries {
			_, print, err := openPrint(h.store, key, e)
			if err != nil {
				t.Fatal(err)
			}
			found[string(print.picture)] = true
		}
		if len(found) != 2 {
			t.Fatalf("%d pictures kept of 2", len(found))
		}
	}
	t.Run("sealed", func(t *testing.T) {
		for range rounds {
			keepBoth(t, true)
		}
	})
	t.Run("unsealed", func(t *testing.T) {
		for range rounds {
			keepBoth(t, false)
		}
	})
	t.Run("two exports", func(t *testing.T) {
		for range rounds {
			h := newTraceHarness(t)
			mine := ownShot()
			other := mine
			other.picture = scene(7)
			var wg sync.WaitGroup
			kept, refused := make(chan bool, 2), make(chan *failure, 2)
			for _, s := range []shot{mine, other} {
				r, err := h.key.Seal(testOrg, h.trace(s, testOrg), true)
				if err != nil {
					t.Fatal(err)
				}
				wg.Go(func() {
					k, f := (&importer{store: h.store, key: h.key}).keepPhoto(context.Background(), r)
					kept <- k
					refused <- f
				})
			}
			wg.Wait()
			if a, b := <-kept, <-kept; a == b {
				t.Fatalf("kept %v and %v, want one of the two", a, b)
			}
			if a, b := <-refused, <-refused; (a == nil) == (b == nil) {
				t.Fatal("the photo that was not kept was not named")
			}
		}
	})
}

func TestManyHalvesOfOneKeyDoNotHoldUpACopy(t *testing.T) {
	h := newTraceHarness(t)
	mine := ownShot()
	for n := range byte(30) {
		crafted := mine
		crafted.picture = scene(n + 10)
		h.sealed(crafted, fmt.Sprintf("local-%d", n), "")
	}
	from := h.recordFile("from.json", h.trace(mine, "org_SENDER"))
	answer := h.trace(mine, testOrg)
	decoded := 0
	real := decodePicture
	defer func() { decodePicture = real }()
	decodePicture = func(r io.Reader) (image.Image, error) {
		decoded++
		return real(r)
	}
	copied := h.copies("photo.jpg", from, answer, nil)
	if decoded > 2*maxCompared {
		t.Errorf("decoded %d pictures after the charge", decoded)
	}
	// The crafted ones look as much like the photo, so a trace can leave this one out. It is kept
	// with its own picture all the same.
	entries, err := h.store.Photo(copied["photoId"].(string))
	if err != nil || len(entries) != 1 {
		t.Fatal(len(entries), err)
	}
	if _, print, err := openPrint(h.store, h.key, entries[0]); err != nil || !bytes.Equal(print.picture, mine.picture) {
		t.Errorf("the copy is kept with another picture (%v)", err)
	}
}

// The API writes its reference pictures with none of these, and it turns a picture as they say.
func TestImportRefusesAPictureThatIsShownOtherwise(t *testing.T) {
	segment := func(marker byte, data string) string {
		return string([]byte{0xFF, marker, 0, byte(len(data) + 2)}) + data
	}
	for what, extra := range map[string]string{
		"Exif":            segment(0xE1, "Exif\x00\x00MM\x00*\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x06\x00\x00\x00\x00\x00\x00"),
		"XMP":             segment(0xE1, "http://ns.adobe.com/xap/1.0/\x00<x tiff:Orientation=\"6\"/>"),
		"a color profile": segment(0xE2, "ICC_PROFILE\x00\x01\x01profile"),
	} {
		t.Run(what, func(t *testing.T) {
			h := newTraceHarness(t)
			crafted := ownShot()
			crafted.picture = append([]byte{0xFF, 0xD8}, append([]byte(extra), crafted.picture[2:]...)...)
			h.imports(exitRefused, "record_unreadable", h.recordFile("sender.json", h.trace(crafted, testOrg)))
			r, err := h.key.Seal(testOrg, h.trace(crafted, testOrg), true)
			if err != nil {
				t.Fatal(err)
			}
			h.imports(exitRefused, "record_unreadable", h.recordFile("export.json", exportOf(r)))
			if entries, _ := h.store.List(); len(entries) != 0 {
				t.Errorf("%d records kept", len(entries))
			}
		})
	}
}

// endless is an export that never ends, and stops the run after some reads.
type endless struct {
	stop  func()
	reads int
}

func (e *endless) Read(p []byte) (int, error) {
	e.reads++
	switch {
	case e.reads == 1:
		return copy(p, `{"records":[],`), nil
	case e.reads == 5:
		e.stop()
	case e.reads > 1000:
		return 0, errors.New("still reading after the run was stopped")
	}
	return copy(p, `"a":1,`), nil
}

func TestAnImportStopsWhileItReads(t *testing.T) {
	h := newTraceHarness(t)
	ctx, stop := context.WithTimeout(context.Background(), time.Minute)
	defer stop()
	file := &endless{stop: stop}
	im := &importer{store: h.store, key: h.key}
	if f := im.export(ctx, "junk.json", file); f == nil || file.reads > 10 {
		t.Errorf("failure %v after %d reads", f, file.reads)
	}
}

func TestAnExportIsHeldOnlyUpToALimit(t *testing.T) {
	defer func(was int) { maxHeld = was }(maxHeld)
	maxHeld = 3
	h := newTraceHarness(t)
	var all []records.Record
	for range 5 {
		r, err := h.key.Seal(testOrg, h.trace(ownShot(), testOrg), true)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, r)
	}
	m := h.imports(exitRefused, "record_unreadable", h.recordFile("big.json", exportOf(all...)))
	if message, _ := failureOf(m); m["copiesKept"] != 3.0 || !strings.Contains(message, "more than 3") {
		t.Errorf("%v", m)
	}
	labels := make([]records.Label, 5)
	for i := range labels {
		labels[i] = records.Label{PhotoID: all[0].PhotoID, CopyID: all[i].CopyID}
	}
	m = h.imports(exitRefused, "record_unreadable", h.recordFile("labels.json", records.Export{Version: 1, Records: []records.Record{}, Labels: labels}))
	if message, _ := failureOf(m); !strings.Contains(message, "more than 3") {
		t.Errorf("%v", m)
	}
}

// A record can have the photo key and the name of one's own copy and another picture. When it was
// imported first, one's own is still kept, or lps trace never finds that copy.
func TestAnImportedCopyDoesNotKeepOutTheSameCopyWithItsOwnPicture(t *testing.T) {
	for _, flags := range [][]string{nil, {"--plain-record"}} {
		h := newTraceHarness(t)
		mine := ownShot()
		own := h.trace(mine, testOrg)
		crafted := mine
		crafted.picture, crafted.print = scene(9), toward(0)
		other := h.trace(crafted, testOrg)
		bad := own
		bad.Picture, bad.Fingerprint = other.Picture, other.Fingerprint

		h.imports(exitOK, "", append(flags, "--for", "Eve", h.recordFile("bad.json", bad))...)
		file := h.recordFile("own.json", own)
		m := h.imports(exitOK, "", append(flags, "--for", "Dana", file)...)
		if tally(t, m) != [4]int{1, 0, 0, 0} || !strings.Contains(notices(m), "The label Dana was not used") {
			t.Errorf("%v: %v", flags, m)
		}
		h.finds(mine, own)
		// Now that both are here, neither is kept again.
		for _, again := range []string{file, h.recordFile("bad.json", bad)} {
			if m := h.imports(exitOK, "", append(flags, again)...); tally(t, m) != [4]int{0, 1, 0, 0} {
				t.Errorf("%v again: %v", flags, m)
			}
		}
		if n := len(h.entries()); n != 2 {
			t.Errorf("%v: %d copies are kept, want 2", flags, n)
		}
	}
}

// Without the records key a sealed copy cannot be compared, so import says that it was not.
func TestAPlainImportSaysWhenItCannotCompareASealedCopy(t *testing.T) {
	h := newTraceHarness(t)
	mine := ownShot()
	own := h.trace(mine, testOrg)
	crafted := mine
	crafted.picture, crafted.print = scene(9), toward(0)
	other := h.trace(crafted, testOrg)
	bad := own
	bad.Picture, bad.Fingerprint = other.Picture, other.Fingerprint
	h.imports(exitOK, "", h.recordFile("bad.json", bad))
	file := h.recordFile("own.json", own)
	if m := h.imports(exitOK, "", "--plain-record", file); !strings.Contains(notices(m), "import the file again without --plain-record") {
		t.Errorf("%v", m)
	}
	if m := h.imports(exitOK, "", file); tally(t, m) != [4]int{1, 0, 0, 0} {
		t.Errorf("%v", m)
	}
	h.finds(mine, own)
	// An unsealed one that is the same is no reason to say anything.
	h = newTraceHarness(t)
	own = h.trace(mine, testOrg)
	file = h.recordFile("own.json", own)
	h.imports(exitOK, "", "--plain-record", file)
	if m := h.imports(exitOK, "", "--plain-record", file); strings.Contains(notices(m), "cannot compare") {
		t.Errorf("%v", m)
	}
}

// What cannot be used is remembered too, so that its labels are not named again.
func TestAnExportOfJunkIsReadOnlyUpToALimit(t *testing.T) {
	defer func(was int) { maxHeld = was }(maxHeld)
	maxHeld = 3
	h := newTraceHarness(t)
	var copies, photos []records.Record
	for range 6 {
		r, err := h.key.Seal(testOrg, h.trace(ownShot(), testOrg), true)
		if err != nil {
			t.Fatal(err)
		}
		copies = append(copies, records.Record{Version: 9, OrgID: testOrg, PhotoID: r.PhotoID, CopyID: r.CopyID, Copy: r.Copy})
		photos = append(photos, records.Record{Version: 1, OrgID: testOrg, PhotoID: r.PhotoID, Photo: "junk", Index: "junk"})
	}
	for what, junk := range map[string][]records.Record{"copies": copies, "photos": photos} {
		if code := h.run("records", "import", "--json", h.recordFile("junk.json", exportOf(junk...))); code != exitRefused {
			t.Fatalf("%s: exit %d", what, code)
		}
		if m := h.json(); m["skippedCount"] != 4.0 || !strings.Contains(h.stdout.String(), "more than 3") {
			t.Errorf("%s: %v", what, m)
		}
	}
}

// lps pads the details of a label, so that a label is about 5 KB. As many copies with a label as
// the count allows have to fit.
func TestTheSizeLimitHoldsWhatTheCountAllows(t *testing.T) {
	h := newCopyHarness(t, sameKeyReplies(t, photoKey(), 1)...)
	copied := h.expect(exitOK, "", h.photo, "--for", label)
	l, err := h.store.LabelOf(copied["photoId"].(string), copied["copyId"].(string))
	if err != nil {
		t.Fatal(err)
	}
	size := len(l.PhotoID) + len(l.CopyID) + len(l.KeyID) + len(l.Suite) + len(l.Label) + len(l.Details)
	if need := maxHeld / 2 * (size + 250); need > maxHeldBytes {
		t.Errorf("a label is %d bytes, so %d are needed, and the limit is %d", size, need, maxHeldBytes)
	}
}

// Few entries can be as large as many: a record or a label can hold megabytes.
func TestAnExportIsHeldOnlyUpToASize(t *testing.T) {
	defer func(was int) { maxHeldBytes = was }(maxHeldBytes)
	maxHeldBytes = 5_000
	h := newTraceHarness(t)
	r, err := h.key.Seal(testOrg, h.trace(ownShot(), testOrg), true)
	if err != nil {
		t.Fatal(err)
	}
	big := strings.Repeat("A", 3_000)
	records3 := []records.Record{r, r, r}
	for i := range records3 {
		records3[i].Copy = big
	}
	orgs := []records.Record{r, r, r}
	for i := range orgs {
		orgs[i].OrgID = big
	}
	label := records.Label{PhotoID: r.PhotoID, CopyID: r.CopyID, Label: big}
	for what, export := range map[string]records.Export{
		"copies":        exportOf(records3...),
		"organizations": exportOf(orgs...),
		"labels":        {Version: 1, Records: []records.Record{}, Labels: []records.Label{label, label, label}},
	} {
		if code := h.run("records", "import", "--json", h.recordFile("big.json", export)); code != exitRefused || !strings.Contains(h.stdout.String(), "the rest was not read") {
			t.Errorf("%s: exit %d %.600s", what, code, h.stdout.String())
		}
	}
}
