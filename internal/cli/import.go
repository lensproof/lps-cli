package cli

// lps records import reads record files into the records folder, so that copies made in the Sign
// console or on another computer can be traced. A file holds one trace record, as the console
// saves it and lps records open writes it, or is a file of lps records export. Nothing is sent,
// and the files stay as they are.

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	hexenc "encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	stdjpeg "image/jpeg"
	"io"
	"io/fs"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/lensproof/lps-cli/internal/api"
	"github.com/lensproof/lps-cli/internal/records"
)

// consoleName mirrors personInRecordName in lens-proof-sign, src/lib/console/copy-people.ts: the
// person in the name of a record saved on the Sign page. The end allows for the number a browser
// or a file system gives a second download.
var consoleName = regexp.MustCompile(`(?i)^\d{4}-\d{2}-\d{2}_(?:.+?--)?(.+)-trace(?:[ (][^-]*)?\.json$`)

// personInName is who a file's name says its copy is for, or "".
func personInName(path string) string {
	m := consoleName.FindStringSubmatch(filepath.Base(path))
	if m == nil || strings.TrimSpace(m[1]) == "" || !utf8.ValidString(m[1]) {
		return ""
	}
	return m[1]
}

// importedCopy is a copy that the run kept, or found kept already.
type importedCopy struct {
	PhotoID string `json:"photoId"`
	CopyID  string `json:"copyId"`
	Label   string `json:"label"`
	File    string `json:"file"`
	// unread is set for a copy that has a label here which this run could not open.
	unread bool
}

type importSkip struct {
	File    string `json:"file"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

type importer struct {
	c     *cmd
	store records.Store
	key   *records.Key // nil with --plain-record
	label string       // --for

	kept, here, labels int
	copies             []importedCopy
	skipped            []importSkip // the first maxListed of them
	skippedCount       int
	unmarked           int      // photos with no marked copies, which have nothing to trace
	noCopy             int      // photos kept for which their export held no copy
	first              *failure // why the first thing was skipped
	notes              int      // notices about the files, the first maxListed of them given
	traced             bool     // a trace record was imported, whose file holds its secrets unsealed
}

// maxListed is the most skipped things an answer names, and the most notices. A file can hold
// millions of them.
const maxListed = 100

// maxHeld is the most copies and labels held of one export, so that a file of junk cannot fill
// memory. A test makes it small.
var maxHeld = 500_000

// maxHeldBytes is the most text in them. lps pads what a label holds to about 5 KB, and half of
// maxHeld copies with a label each fit.
var maxHeldBytes = 1280 << 20

// maxQuoted is the most of one piece of text from a file that a message quotes. Every id and
// suite that lps writes fits in it.
const maxQuoted = 64

// quoted is the start of a piece of text from a file.
func quoted(text string) string {
	if r := []rune(text); len(r) > maxQuoted {
		return string(r[:maxQuoted]) + "..."
	}
	return text
}

func (im *importer) skip(path string, f *failure) {
	if im.first == nil {
		im.first = f
	}
	im.skippedCount++
	if len(im.skipped) < maxListed {
		im.skipped = append(im.skipped, importSkip{api.Printable(path), f.Code, api.Printable(f.Message)})
	}
}

// note says something about one file, with its name and the labels made safe to show.
func (im *importer) note(format string, args ...any) {
	if im.notes++; im.notes <= maxListed {
		im.c.note(api.Printable(fmt.Sprintf(format, args...)))
	}
}

// about is f, naming the part of an export that it is about.
func about(f *failure, what string) *failure {
	named := *f
	named.Message = what + ": " + f.Message
	return &named
}

// notKept is why a record or a label, as what says, could not be written.
func notKept(what string, err error) *failure {
	return fail(exitRefused, "record_write_failed", fmt.Sprintf("The %s could not be kept: %v.", what, err))
}

func keptDoesNotOpen() *failure {
	return fail(exitRefused, "record_does_not_open", "The record kept for this copy does not open with your records key.")
}

var errNotAsWritten = errors.New("it is not as lps writes it")

func importStopped(ctx context.Context) *failure {
	const again = "Run the same command again. It goes on from there."
	switch {
	case ctx.Err() == nil:
		return nil
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return fail(exitTryLater, "deadline_exceeded", "The --timeout ran out before every file was imported. What was kept stays.").hint(again)
	}
	return fail(exitTryLater, "interrupted", "Stopped before every file was imported. What was kept stays.").hint(again)
}

func (c *cmd) recordsImport(ctx context.Context, rf recordsFlags, store records.Store, files []string) (map[string]any, *failure) {
	im := &importer{c: c, store: store, label: rf.label, copies: []importedCopy{}, skipped: []importSkip{}}
	if !rf.plain {
		var f *failure
		if im.key, f = c.recordsKey(rf); f != nil {
			return nil, f
		}
		if im.key == nil {
			return nil, fail(exitUsage, "no_records_key", "There is no records key, so nothing could be kept sealed. Nothing was imported.").
				hint("Pass --key-file <file> or set " + recordsKeyEnv + ". A trace record can also be kept unsealed, with --plain-record.")
		}
	}
	if err := store.Prepare(); err != nil {
		return nil, storeFailure(err)
	}
	unlock, f := c.shareStore(ctx, store, "Nothing was imported.")
	if f != nil {
		return nil, f
	}
	defer unlock()

	// A replaced key is taken, because old exports open only with it. Read under the lock, so that
	// a rotation this run waited for counts.
	if im.key != nil {
		by, err := store.ReplacedBy(im.key.ID())
		if err != nil {
			return nil, storeFailure(err)
		}
		if by != "" {
			c.note(fmt.Sprintf("lps records rotate replaced this records key, key id %s, with key id %s. What is imported with this key stays on it, and lps trace does not open it with the new key. To move it, run lps records rotate again, with this key file as --key-file and the new one as --to-key.", im.key.ID(), by))
		}
	}
	var stopped *failure
	for _, path := range files {
		if stopped = im.file(ctx, path); stopped != nil {
			break
		}
	}
	return im.answer(stopped)
}

// errUnmarked is why a photo with no photo key is not kept. It has nothing to trace, and nothing
// ties it to its id, so it could lie under the id of another photo.
var errUnmarked = fail(exitRefused, "record_unreadable", "Its photo has no marked copies to trace, so it was not imported.")

// answer words what the run did. stopped is why it did not get to the end, if it did not.
func (im *importer) answer(stopped *failure) (map[string]any, *failure) {
	c := im.c
	labels := map[string]string{} // by copy id
	for _, row := range im.copies {
		if row.Label != "" {
			labels[row.CopyID] = row.Label
		}
	}
	if !c.asJSON {
		c.note(fmt.Sprintf("Imported %s and %d label(s). Already here: %d.", countCopies(im.kept), im.labels, im.here))
		for _, s := range im.skipped {
			c.note(fmt.Sprintf("Skipped %s: %s: %s", s.File, s.Code, s.Message))
		}
		if more := im.skippedCount - len(im.skipped); more > 0 {
			c.note(fmt.Sprintf("Skipped %d more, not listed.", more))
		}
	}
	switch {
	case im.unmarked == 1:
		c.note("Left out 1 photo with no marked copies. There is nothing in it to trace.")
	case im.unmarked > 1:
		c.note(fmt.Sprintf("Left out %d photos with no marked copies. There is nothing in them to trace.", im.unmarked))
	}
	switch {
	case im.noCopy == 1:
		c.note("Kept 1 photo for which the file had no copy. lps trace compares it once a copy of it is here.")
	case im.noCopy > 1:
		c.note(fmt.Sprintf("Kept %d photos for which the file had no copy. lps trace compares each once a copy of it is here.", im.noCopy))
	}
	if im.traced {
		c.note("The trace record files that were imported still hold the secret records unsealed. Keep them somewhere safe, or delete them.")
	}
	told := map[string]bool{}
	for i := range im.copies {
		row := &im.copies[i]
		// A later file may have given an earlier one's copy its label.
		row.Label = labels[row.CopyID]
		// A run that stopped may not have got to a copy's label.
		if row.Label == "" && !row.unread && stopped == nil && !told[row.CopyID] {
			told[row.CopyID] = true
			im.note("No label: copy %s from %s. To add one, import its trace record with --for <label>.", row.CopyID, row.File)
		}
		row.Label, row.File = api.Printable(row.Label), api.Printable(row.File)
	}
	if more := im.notes - maxListed; more > 0 {
		c.note(fmt.Sprintf("%d more notices, not listed.", more))
	}
	result := map[string]any{"action": "import", "copiesKept": im.kept, "alreadyHere": im.here, "labelsKept": im.labels,
		"copies": im.copies, "skipped": im.skipped, "skippedCount": im.skippedCount,
		"photosWithoutCopies": im.unmarked, "photosKeptWithoutCopies": im.noCopy}

	ended := stopped
	if ended == nil && im.skippedCount > 0 {
		f := *im.first
		f.exit = exitRefused
		f.Message = "Not everything was imported. " + im.skipped[0].File + ": " + im.skipped[0].Message
		if more := im.skippedCount - 1; more > 0 {
			f.Message += fmt.Sprintf(" And %d more.", more)
		}
		f.Hint = cmp.Or(f.Hint, "Fix what was skipped, then run the same command again.")
		ended = &f
	}
	if ended != nil {
		maps.Copy(c.extra, result)
		return nil, ended
	}
	return result, nil
}

// file imports one file. It returns a failure only when the whole run has to stop.
func (im *importer) file(ctx context.Context, path string) *failure {
	if f := importStopped(ctx); f != nil {
		return f
	}
	if strings.EqualFold(filepath.Ext(path), ".pem") {
		im.skip(path, unreadable(errors.New("a .pem file can hold a private key, so it is not read")))
		return nil
	}
	record, export, err := records.OpenImport(path)
	switch {
	case err != nil:
		im.skip(path, unreadable(err))
		return nil
	case export == nil:
		return im.trace(ctx, path, record)
	}
	defer export.Close()
	return im.export(ctx, path, export)
}

// traceRecord reads a file that holds one trace record, as POST /v1/copies answers it.
func traceRecord(data []byte) (records.Trace, error) {
	var t struct {
		records.Trace
		OrgID string `json:"orgId"`
	}
	switch {
	case json.Unmarshal(data, &t) != nil:
		return t.Trace, errors.New("it is not a trace record or an export")
	case t.OrgID != "":
		return t.Trace, errors.New("it is a sealed record. lps records open makes a trace record of it, which can be imported")
	}
	if err := t.Check(); err != nil {
		return t.Trace, err
	}
	picture, _ := base64.StdEncoding.DecodeString(t.Picture) // Check has decoded it
	switch {
	case !records.IsID(t.PhotoID):
		return t.Trace, errors.New("the trace record's photoId is missing or not as the API writes it")
	}
	if _, ok := usablePicture(picture); !ok {
		return t.Trace, errors.New("the trace record's picture is not a JPEG that lps trace can send")
	}
	return t.Trace, nil
}

// The API writes a reference picture as a color or gray JPEG of one scan, and its longest side is
// at most 1,024 pixels. The bounds on scans and on the longest side are well above that, so that
// decoding one takes little memory and time: a decoder cannot be stopped, and each scan of a JPEG
// costs work over the whole picture. The other bounds are what the API takes back.
const (
	maxPictureBytes          = 1_000_000
	maxScans                 = 4
	minShortSide             = 8
	minLongSide, maxLongSide = 256, 2048
)

// usablePicture decodes a reference picture that lps trace can send, and ok is false for any
// other. One that it cannot send would make every trace that compares it fail.
func usablePicture(data []byte) (m image.Image, ok bool) {
	// FF DA starts a scan. FF E1 and FF E2 start the parts that say to show the picture turned or
	// in other colors, which the API follows and never writes. Inside a scan's data an FF byte is
	// followed by none of these.
	if len(data) > maxPictureBytes || bytes.Count(data, []byte{0xFF, 0xDA}) > maxScans ||
		bytes.Contains(data, []byte{0xFF, 0xE1}) || bytes.Contains(data, []byte{0xFF, 0xE2}) {
		return nil, false
	}
	size, err := stdjpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil || size.ColorModel != color.YCbCrModel && size.ColorModel != color.GrayModel {
		return nil, false
	}
	if long := max(size.Width, size.Height); min(size.Width, size.Height) < minShortSide || long < minLongSide || long > maxLongSide {
		return nil, false
	}
	m, err = decodePicture(bytes.NewReader(data))
	return m, err == nil
}

// decodePicture is the JPEG decoder. A test counts what goes through it.
var decodePicture = stdjpeg.Decode

func (im *importer) trace(ctx context.Context, path string, data []byte) *failure {
	t, err := traceRecord(data)
	if err != nil {
		im.skip(path, unreadable(err))
		return nil
	}
	photoKey, _ := base64.StdEncoding.DecodeString(t.Key) // Check has decoded both
	name, _ := hexenc.DecodeString(t.Name)
	copyID := records.CopyID(photoKey, name)
	entries, err := im.store.List()
	if err != nil {
		return storeFailure(err)
	}
	ref := photoRef{ids: []string{records.PhotoID(photoKey, localOrg)}}
	var mine []records.Entry
	for _, e := range entries {
		if e.CopyID == copyID {
			mine = append(mine, e)
		}
		// A sealed record's id says whether it is of this photo key, also when it does not open.
		if e.Sealed && records.PhotoID(photoKey, cmp.Or(e.Record.OrgID, e.Photo.OrgID)) == e.PhotoID {
			ref.ids = append(ref.ids, e.PhotoID)
		}
	}
	slices.Sort(ref.ids)
	ref.ids = slices.Compact(ref.ids)
	if im.key != nil {
		if f := checkKept(im.store, im.key, ref); f != nil {
			im.skip(path, f)
			return nil
		}
	}
	label := cmp.Or(im.label, personInName(path))
	// The same copy can be kept here with another picture, from a record that someone made up. This
	// one is then kept beside it, and who the copy is for stays as it is.
	half, isHere := joiner{store: im.store, key: im.key, own: traceHalf(t)}, false
	unread := false // a sealed one is here, and there is no records key to compare it with
	for _, e := range mine {
		if e.Sealed && im.key == nil {
			unread = true
		} else if isHere, err = half.joins(ctx, e); isHere || err != nil {
			break
		}
	}
	if unread && !isHere && err == nil {
		isHere = true
		im.note("%s: copy %s is kept here sealed, and lps cannot compare its picture without your records key. To compare them, import the file again without --plain-record.", path, copyID)
	}
	switch {
	case err != nil:
		return importStopped(ctx)
	case isHere:
		im.alreadyHere(path, t, mine, label)
		return nil
	}
	keptFor := ""
	for _, e := range mine {
		text, _ := labelOf(e, im.key)
		keptFor = cmp.Or(keptFor, text)
	}

	if im.key == nil {
		// The photo id in the file is its sender's word. It stands only when an unsealed photo of
		// this key and half is kept under it already.
		claimed := false
		if there, err := im.store.PlainPhotoOf(t.PhotoID); err == nil && there.Key == t.Key {
			if claimed, err = (&joiner{store: im.store, own: traceHalf(t)}).joins(ctx, records.Entry{PhotoID: t.PhotoID}); err != nil {
				return importStopped(ctx)
			}
		}
		if !claimed {
			t.PhotoID = records.PhotoID(photoKey, localOrg)
		}
	}
	photoID, _, err := keepTrace(ctx, im.store, im.key, ref, copyAnswer{trace: t, copyID: copyID})
	if err != nil {
		if f := importStopped(ctx); f != nil {
			return f
		}
		im.skip(path, notKept("record", err))
		return nil
	}
	row := importedCopy{PhotoID: photoID, CopyID: copyID, File: path}
	switch {
	case keptFor != "":
		row.Label = keptFor
		if label != "" && label != keptFor {
			im.notUsed(path, copyID, keptFor, label)
		}
	case label != "":
		err := keepLabel(im.store, im.key, photoID, copyID, label, nil)
		if err == nil {
			row.Label, err = im.countLabel(path, im.key, photoID, copyID, label)
		}
		if err != nil {
			im.skip(path, notKept("label", err))
		}
	}
	im.traced = true
	im.kept++
	im.copies = append(im.copies, row)
	return nil
}

func (im *importer) notUsed(path, copyID, kept, label string) {
	im.note("%s: copy %s is kept for %s, and stays so. The label %s was not used.", path, copyID, quoted(kept), quoted(label))
}

// countLabel reads back who a copy is kept for after label was written beside it, sealed when key
// is given: another run may have written one first, which the store takes as done. It counts
// label when that is the one kept, and gives the one that is.
func (im *importer) countLabel(path string, key *records.Key, photoID, copyID, label string) (string, error) {
	var kept string
	var err error
	if key != nil {
		var l records.Label
		if l, err = im.store.LabelOf(photoID, copyID); err == nil {
			kept, err = key.OpenLabel(l)
		}
	} else {
		var entries []records.Entry
		entries, err = im.store.Photo(photoID)
		for _, e := range entries {
			if !e.Sealed && e.CopyID == copyID {
				kept = e.PlainLabel
			}
		}
	}
	switch {
	case err != nil:
		return "", err
	case kept != label:
		im.notUsed(path, copyID, kept, label)
	default:
		im.labels++
	}
	return kept, nil
}

// alreadyHere takes a copy that is kept already: its record is not written again, and it gets
// the label when it has none.
func (im *importer) alreadyHere(path string, t records.Trace, mine []records.Entry, label string) {
	labelled, kept := false, ""
	for _, e := range mine {
		if e.Sealed && im.key != nil {
			if err := readBack(im.store, im.key, e.Record, t); err != nil {
				im.skip(path, keptDoesNotOpen())
				return
			}
		}
		text := e.PlainLabel
		if e.Label != nil && im.key != nil {
			opened, err := im.key.OpenLabel(*e.Label)
			if err != nil {
				im.skip(path, openFailure(err))
				return
			}
			text = opened
		}
		labelled = labelled || e.Label != nil || e.PlainLabel != ""
		kept = cmp.Or(kept, text)
	}
	// The label goes beside a record of the form that this run keeps, when there is one.
	at := mine[0]
	if i := slices.IndexFunc(mine, func(e records.Entry) bool { return e.Sealed == (im.key != nil) }); i >= 0 {
		at = mine[i]
	}
	switch {
	case label == "" || label == kept:
	case !labelled:
		var sealTo *records.Key
		if at.Sealed {
			if sealTo = im.key; sealTo == nil {
				im.skip(path, fail(exitRefused, "no_records_key", "The copy is kept here sealed, so its label needs your records key. Leave out --plain-record."))
				return
			}
		}
		err := keepLabel(im.store, sealTo, at.PhotoID, at.CopyID, label, nil)
		if err == nil {
			kept, err = im.countLabel(path, sealTo, at.PhotoID, at.CopyID, label)
		}
		switch {
		case err != nil:
			im.skip(path, notKept("label", err))
		case sealTo == nil && im.key != nil:
			im.note("%s: copy %s is kept unsealed here, so its label is unsealed too.", path, at.CopyID)
		}
	case kept != "":
		im.notUsed(path, at.CopyID, kept, label)
	default: // only without a records key: with one, a label that does not open is a skip
		im.note("%s: copy %s has a label here that is sealed, and lps does not read it without your records key, so the label %s was not used.", path, at.CopyID, quoted(label))
	}
	im.traced = true
	im.here++
	im.copies = append(im.copies, importedCopy{PhotoID: at.PhotoID, CopyID: at.CopyID, Label: kept, File: path, unread: labelled && kept == ""})
}

// stoppable is a reader that ends with ctx.
type stoppable struct {
	ctx context.Context
	r   io.Reader
}

func (s stoppable) Read(p []byte) (int, error) {
	if err := s.ctx.Err(); err != nil {
		return 0, err
	}
	return s.r.Read(p)
}

// export reads a file of lps records export. Its photos are kept as they are read, then its
// copies, and then their labels, so that no label is kept without its record.
func (im *importer) export(ctx context.Context, path string, r io.Reader) *failure {
	if im.key == nil || im.label != "" {
		im.skip(path, fail(exitRefused, "usage", "--for and --plain-record are for a trace record, and this is an export. Import it without them."))
		return nil
	}
	var copies []records.Record
	var labels []records.Label
	failed := map[string]*failure{} // why a photo, by its id, or a copy, by both ids, was not kept
	added := map[string]bool{}      // the ids of the photos that this file added
	skipCopy := func(rec records.Record, f *failure) {
		if records.IsID(rec.PhotoID) && records.IsID(rec.CopyID) {
			failed[rec.PhotoID+"/"+rec.CopyID] = f
		}
		im.skip(path, about(f, "copy "+quoted(rec.CopyID)+" of photo "+quoted(rec.PhotoID)))
	}
	skipLabel := func(l records.Label, f *failure) {
		im.skip(path, about(f, "the label of copy "+quoted(l.CopyID)+" of photo "+quoted(l.PhotoID)))
	}
	// A copy or a label of the wrong form is skipped as it is read and not held, so that a file of
	// millions of them takes no memory.
	held := 0 // bytes of text in copies and labels
	hold := func(texts ...string) error {
		for _, text := range texts {
			held += len(text)
		}
		switch {
		case len(copies)+len(labels) >= maxHeld:
			return fmt.Errorf("it holds more than %d copies and labels, and the rest was not read", maxHeld)
		case held > maxHeldBytes:
			return fmt.Errorf("its copies and labels are larger than %d MB together, and the rest was not read", maxHeldBytes>>20)
		}
		return nil
	}
	err := records.ReadExport(stoppable{ctx, r}, func(rec records.Record) error {
		if len(failed) >= maxHeld {
			return fmt.Errorf("it holds more than %d copies and photos that cannot be used, and the rest was not read", maxHeld)
		}
		isPhoto := rec.Photo != "" || rec.Index != ""
		if isPhoto {
			kept, f := im.keepPhoto(ctx, rec)
			if kept {
				added[rec.PhotoID] = true
			}
			if f != nil {
				if records.IsID(rec.PhotoID) {
					failed[rec.PhotoID] = f
				}
				if f == errUnmarked {
					im.unmarked++
				} else {
					im.skip(path, about(f, "photo "+quoted(rec.PhotoID)))
				}
			}
		}
		switch {
		case isPhoto && rec.Copy == "" && rec.CopyID == "":
		case rec.Version != records.Version || rec.OrgID == "" || !records.IsID(rec.PhotoID) || !records.IsID(rec.CopyID):
			skipCopy(rec, unreadable(errNotAsWritten))
		default:
			// Only what keepCopy needs, and not the photo's part.
			rec = records.Record{Version: rec.Version, OrgID: rec.OrgID, PhotoID: rec.PhotoID, CopyID: rec.CopyID, Copy: rec.Copy}
			if err := hold(rec.OrgID, rec.PhotoID, rec.CopyID, rec.Copy); err != nil {
				return err
			}
			copies = append(copies, rec)
		}
		return ctx.Err()
	}, func(l records.Label) error {
		if !records.IsID(l.PhotoID) || !records.IsID(l.CopyID) {
			skipLabel(l, unreadable(errNotAsWritten))
		} else if err := hold(l.PhotoID, l.CopyID, l.KeyID, l.Suite, l.Label, l.Details); err != nil {
			return err
		} else {
			labels = append(labels, l)
		}
		return ctx.Err()
	})
	if f := importStopped(ctx); f != nil {
		return f
	}
	if err != nil {
		im.skip(path, unreadable(err))
	}

	for _, rec := range copies {
		delete(added, rec.PhotoID)
	}
	im.noCopy += len(added)

	first := len(im.copies)
	photoKeys := map[string][]byte{}
	for _, rec := range copies {
		if f := importStopped(ctx); f != nil {
			return f
		}
		kept, f := im.keepCopy(rec, photoKeys, failed)
		if f != nil {
			skipCopy(rec, f)
			continue
		}
		if kept {
			im.kept++
		} else {
			im.here++
		}
		im.copies = append(im.copies, importedCopy{PhotoID: rec.PhotoID, CopyID: rec.CopyID, File: path})
	}
	here, err := im.labelsHere()
	if err != nil {
		return storeFailure(err)
	}
	for _, l := range labels {
		if f := importStopped(ctx); f != nil {
			return f
		}
		if failed[l.PhotoID+"/"+l.CopyID] != nil {
			continue // its copy is named already
		}
		if f := im.keepExportLabel(path, l, here[l.CopyID]); f != nil {
			skipLabel(l, f)
		}
	}
	for i := first; i < len(im.copies); i++ {
		row := &im.copies[i]
		if l, err := im.store.LabelOf(row.PhotoID, row.CopyID); !errors.Is(err, fs.ErrNotExist) {
			if err == nil {
				row.Label, err = im.key.OpenLabel(l)
			}
			row.unread = err != nil
		}
		row.Label = cmp.Or(row.Label, here[row.CopyID])
	}
	return nil
}

// labelsHere is who each copy that is kept here is for, by copy id, as far as its labels open. A
// copy can be kept in two forms and under two photo ids.
func (im *importer) labelsHere() (map[string]string, error) {
	entries, err := im.store.List()
	labels := map[string]string{}
	for _, e := range entries {
		label, _ := labelOf(e, im.key)
		labels[e.CopyID] = cmp.Or(labels[e.CopyID], label)
	}
	return labels, err
}

// keepPhoto keeps a photo's part of an export as it is. One that is here stays, and when it is
// not the same half the one in the file is refused. kept says that this call added it.
func (im *importer) keepPhoto(ctx context.Context, rec records.Record) (kept bool, f *failure) {
	if !records.IsID(rec.PhotoID) {
		return false, unreadable(errNotAsWritten)
	}
	rec.CopyID, rec.Copy = "", ""
	if err := im.key.CheckPhoto(rec); err != nil {
		return false, openFailure(err)
	}
	photoKey, picture, err := im.key.OpenPhoto(rec)
	if err != nil {
		return false, openFailure(err)
	}
	if photoKey == nil {
		return false, errUnmarked
	}
	if ctx.Err() != nil {
		return false, nil // the caller stops
	}
	if _, ok := usablePicture(picture); !ok {
		return false, fail(exitRefused, "record_unreadable", "Its picture is not a JPEG that lps trace can send, so it was not imported.")
	}
	index, err := im.key.OpenIndex(rec)
	if err != nil {
		return false, openFailure(err)
	}
	if !index.Usable() {
		return false, fail(exitRefused, "record_unreadable", "Its fingerprint is not as the API writes it, so it was not imported.")
	}
	defer holdPhotos(ctx, im.store)()
	if ctx.Err() != nil {
		return false, nil
	}
	there, err := im.store.SealedOf(rec.PhotoID, "")
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := im.store.Add(rec); err != nil {
			return false, notKept("record", err)
		}
		return true, nil
	case err != nil:
		return false, unreadable(err)
	}
	own := photoPrint{model: index.FingerprintModel, picture: picture}
	_ = json.Unmarshal(index.Fingerprint, &own.numbers)
	// One here that does not open is for keepCopy to refuse.
	_, here, err := openPrint(im.store, im.key, records.Entry{PhotoID: rec.PhotoID, Sealed: true, Photo: there})
	if err != nil {
		return false, nil
	}
	// The error is that ctx ended, which the caller sees for itself.
	if same, err := sameHalf(ctx, here, own); err != nil || same {
		return false, nil
	}
	f = fail(exitRefused, "photo_key_conflict", "The photo kept here under this id has another picture or fingerprint, so neither this one nor its copies were imported.")
	return false, f.hint("One of the two is not the picture of this photo. `lps records delete " + rec.PhotoID + "` removes all its records here. " +
		"Then import your own file again." + fileForgotten)
}

// keepCopy keeps one copy of an export, once it opens with the key of the photo's part that is
// here. kept is false for a copy that is here already.
func (im *importer) keepCopy(rec records.Record, photoKeys map[string][]byte, failed map[string]*failure) (kept bool, f *failure) {
	// The copies of a refused half are not put beside the one that is here.
	if f := failed[rec.PhotoID]; f != nil && f.Code == "photo_key_conflict" {
		return false, f
	}
	photoKey, opened := photoKeys[rec.PhotoID]
	if !opened {
		photo, err := im.store.SealedOf(rec.PhotoID, "")
		switch {
		case errors.Is(err, fs.ErrNotExist) && failed[rec.PhotoID] != nil:
			return false, failed[rec.PhotoID]
		case errors.Is(err, fs.ErrNotExist):
			return false, unreadable(errors.New("the photo's record is neither in the file nor on this computer"))
		case err != nil:
			return false, unreadable(err)
		}
		if photoKey, _, err = im.key.OpenPhoto(photo); err != nil {
			return false, openFailure(err)
		}
		photoKeys[rec.PhotoID] = photoKey
	}
	if _, err := records.OpenCopy(photoKey, rec); err != nil {
		return false, openFailure(err)
	}
	// A copy sealed for another organization than its photo's opens by itself, and not for
	// lps trace. The photo's id says which organization that is.
	if records.PhotoID(photoKey, rec.OrgID) != rec.PhotoID {
		return false, openFailure(records.ErrDoesNotOpen)
	}
	switch there, err := im.store.SealedOf(rec.PhotoID, rec.CopyID); {
	case errors.Is(err, fs.ErrNotExist):
		if err := im.store.Add(rec); err != nil {
			return false, notKept("record", err)
		}
		return true, nil
	case err != nil:
		return false, unreadable(err)
	default:
		if _, err := records.OpenCopy(photoKey, there); err != nil {
			return false, keptDoesNotOpen()
		}
		return false, nil
	}
}

// keepExportLabel keeps one label of an export as it is, beside its copy. One that is here stays.
// other is who the copy was for here before this file's labels, in any form, or "".
func (im *importer) keepExportLabel(path string, l records.Label, other string) *failure {
	switch _, err := im.store.SealedOf(l.PhotoID, l.CopyID); {
	case errors.Is(err, fs.ErrNotExist):
		return unreadable(errors.New("the copy it is for is neither in the file nor on this computer"))
	case err != nil:
		return unreadable(err)
	}
	if err := im.key.CheckLabel(l); err != nil {
		return openFailure(err)
	}
	kept := other
	there, err := im.store.LabelOf(l.PhotoID, l.CopyID)
	beside := err == nil
	switch {
	case beside:
		if kept, err = im.key.OpenLabel(there); err != nil {
			return openFailure(err)
		}
	case !errors.Is(err, fs.ErrNotExist):
		return unreadable(err)
	}
	text, _ := im.key.OpenLabel(l) // CheckLabel has opened it
	switch {
	case kept != "" && kept != text:
		im.notUsed(path, l.CopyID, kept, text)
	case !beside:
		err := im.store.AddLabel(l)
		if err == nil {
			_, err = im.countLabel(path, im.key, l.PhotoID, l.CopyID, text)
		}
		if err != nil {
			return notKept("label", err)
		}
	}
	return nil
}
