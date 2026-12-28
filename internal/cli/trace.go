package cli

// lps trace says which kept copy a picture came from. It compares the picture's fingerprints
// with the records on this computer, and with --remote with those saved with Lens Proof too. It
// sends the reference pictures of the few photos that look like it to /v1/matches, and asks
// /v1/traces about the one that matched, then about the next until a mark matches. None of the
// routes is billed or takes an Idempotency-Key, so the published retry rules are all they need.

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"math"
	"mime/multipart"
	"net/textproto"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lensproof/lps-cli/internal/api"
	"github.com/lensproof/lps-cli/internal/c2pa"
	"github.com/lensproof/lps-cli/internal/formats"
	"github.com/lensproof/lps-cli/internal/records"
)

const (
	// matchFloor is the least fingerprint score worth sending to /v1/matches.
	matchFloor = 0.55
	// The most one request takes: reference pictures for /v1/matches, names for /v1/traces.
	maxReferences = 5
	maxCopyNames  = 1000
)

type verdict string

const (
	verdictMatched verdict = "matched"
	verdictLead    verdict = "lead"
	verdictNone    verdict = "none"
)

// verdicts is the one place a verdict gets its exit code and its words.
var verdicts = map[verdict]struct {
	exit int
	// nameField is where --json puts the copy's name, so a lead's never reads as a match's.
	nameField, headline, caveat string
}{
	verdictMatched: {exitOK, "name", "Matched", "This says which copy the picture came from, not who shared it, and it is not proof."},
	verdictLead:    {exitLead, "unconfirmedName", "Lead, unconfirmed", "Only the public mark was read, which anyone can forge. It is not confirmed, and it is not evidence against anyone."},
	verdictNone:    {exitNoMatch, "", "None", "The picture can still be one of your copies, because a mark can be lost."},
}

// reason is why a trace with the verdict none read no mark.
type reason string

const (
	reasonNoMark      reason = "no_mark"
	reasonNotCompared reason = "not_compared"
	reasonNoLookalike reason = "no_lookalike"
)

// reasons is the one place a reason gets its words. %s in a line is the photo that looks like the
// picture.
var reasons = map[reason]struct{ line, advice string }{
	reasonNoMark:      {"The picture looks like %s, but no copy's mark could be read.", "If you have a larger or less cropped version of the picture, trace that one."},
	reasonNotCompared: {line: "None of the records could be compared with this picture."},
	reasonNoLookalike: {line: "None of the photos compared looks like this picture."},
}

// tracedPhoto is one photo key with every copy of it that this computer can read, whatever
// photo ids and forms their records are kept under.
type tracedPhoto struct {
	key    []byte // a secret, nil for a photo that is only saved until it is read
	prints []photoPrint
	copies []*tracedCopy
	// saved is the id the photo is saved under with Lens Proof, until that has been read.
	saved string
}

// photoPrint is one kept fingerprint of a photo, with the reference picture beside it and the
// photo id the two are kept under.
type photoPrint struct {
	id      string
	model   string
	numbers []float64
	picture []byte
}

// tracedCopy is one marked copy, with every record of it on this computer.
type tracedCopy struct {
	name string // a secret
	kept []records.Entry
}

func (t *tracedPhoto) holds(copyID string) bool {
	return slices.ContainsFunc(t.copies, func(c *tracedCopy) bool { return c.kept[0].CopyID == copyID })
}

// holder is the record that shows a copy, and who the copy is for when a label here can be
// read: one of its own records with its label, or else the first. The details are the ones kept
// beside that label. labelled is every record here with a label for this copy id, whatever its
// photo id and whether it opens.
func (t *tracedCopy) holder(key *records.Key, labelled []records.Entry) (records.Entry, string, *records.Details) {
	for _, e := range t.kept {
		if label, details := labelOf(e, key); label != "" {
			return e, label, details
		}
	}
	for _, e := range labelled {
		if label, details := labelOf(e, key); label != "" {
			return t.kept[0], label, details
		}
	}
	return t.kept[0], "", nil
}

func labelOf(e records.Entry, key *records.Key) (string, *records.Details) {
	if e.Label != nil && key != nil {
		label, err := key.OpenLabel(*e.Label)
		if err == nil {
			// Details that do not open are left out: the label still says who the copy is for.
			details, _ := key.OpenDetails(*e.Label)
			return label, details
		}
	}
	return e.PlainLabel, e.PlainDetails
}

// keptPhotos is what a picture can be compared with.
type keptPhotos struct {
	photos []*tracedPhoto
	// unopened is each copy that could not be read, by its id, with its photo's. A saved photo
	// that does not open counts as one, under its own id. why says why one of them could not.
	unopened map[string]string
	why      error
	// labelled is the records here that have a label, by copy id, which does not depend on the
	// organization.
	labelled map[string][]records.Entry
}

func (k *keptPhotos) miss(id, photoID string, err error) {
	k.unopened[id] = photoID
	// A missing records key is what the caller can fix, so it is the reason given.
	if k.why == nil || errors.Is(err, errSealed) {
		k.why = err
	}
}

var errSealed = errors.New("the record is sealed, and there is no records key")

var copyNamePattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// loadKept reads every copy in the store, grouped by photo key. A record that does not open
// is counted and left out, so that one does not stop the rest.
func loadKept(store records.Store, key *records.Key) (out keptPhotos, err error) {
	entries, err := store.List()
	if err != nil {
		return out, err
	}
	type half struct {
		photo *tracedPhoto
		err   error
	}
	halves := map[string]half{} // by photo id and form
	byKey := map[string]*tracedPhoto{}
	type named struct {
		photo *tracedPhoto
		name  string
	}
	byName := map[named]*tracedCopy{}
	out.unopened, out.labelled = map[string]string{}, map[string][]records.Entry{}
	opened := map[string]bool{}
	var photos []*tracedPhoto
	for _, e := range entries {
		if e.CopyID == "" {
			continue // a photo with no copy has no name to look for
		}
		if e.Label != nil || e.PlainLabel != "" {
			out.labelled[e.CopyID] = append(out.labelled[e.CopyID], e)
		}
		at := e.PhotoID + "/" + strconv.FormatBool(e.Sealed)
		h, seen := halves[at]
		if !seen {
			var photoKey []byte
			var fp photoPrint
			if photoKey, fp, h.err = openPrint(store, key, e); h.err == nil {
				if h.photo = byKey[string(photoKey)]; h.photo == nil {
					h.photo = &tracedPhoto{key: photoKey}
					byKey[string(photoKey)], photos = h.photo, append(photos, h.photo)
				}
				h.photo.prints = append(h.photo.prints, fp)
			}
			halves[at] = h
		}
		name, err := "", h.err
		if err == nil {
			name, err = copyName(h.photo.key, e)
		}
		if err != nil {
			out.miss(e.CopyID, e.PhotoID, err)
			continue
		}
		opened[e.CopyID] = true
		copied := byName[named{h.photo, name}]
		if copied == nil {
			copied = &tracedCopy{name: name}
			byName[named{h.photo, name}], h.photo.copies = copied, append(h.photo.copies, copied)
		}
		copied.kept = append(copied.kept, e)
	}
	for id := range opened {
		delete(out.unopened, id)
	}
	out.photos = slices.DeleteFunc(photos, func(p *tracedPhoto) bool { return len(p.copies) == 0 })
	return out, nil
}

// openPrint reads the photo's half of a record: its key, fingerprint and reference picture.
func openPrint(store records.Store, key *records.Key, e records.Entry) (photoKey []byte, fp photoPrint, err error) {
	var numbers json.RawMessage
	switch {
	case !e.Sealed:
		plain, err := store.PlainPhotoOf(e.PhotoID)
		if err != nil {
			return nil, fp, err
		}
		// What does not decode is left empty, and refused below.
		photoKey, _ = base64.StdEncoding.DecodeString(plain.Key)
		fp.picture, _ = base64.StdEncoding.DecodeString(plain.Picture)
		fp.model, numbers = plain.FingerprintModel, plain.Fingerprint
	case key == nil:
		return nil, fp, errSealed
	default:
		index, err := key.OpenIndex(e.Photo)
		if err != nil {
			return nil, fp, err
		}
		if photoKey, fp.picture, err = key.OpenPhoto(e.Photo); err != nil {
			return nil, fp, err
		}
		fp.model, numbers = index.FingerprintModel, index.Fingerprint
	}
	if len(photoKey) != 32 || !isPicture(fp.picture) || json.Unmarshal(numbers, &fp.numbers) != nil {
		return nil, fp, fmt.Errorf("the record of photo %s lacks its key, fingerprint, or a JPEG or PNG picture", e.PhotoID)
	}
	fp.id = e.PhotoID
	return photoKey, fp, nil
}

// statCopy is os.Stat. A test puts a stand-in in its place.
var statCopy = os.Stat

// isThere says whether there is a file at path. The path can come from someone else's record,
// and a stat on a network mount that does not answer can hang, so no answer in 2 seconds counts
// as no file.
func isThere(path string) bool {
	answered, stat := make(chan error, 1), statCopy
	go func() {
		_, err := stat(path)
		answered <- err
	}()
	select {
	case err := <-answered:
		return err == nil
	case <-time.After(2 * time.Second):
		return false
	}
}

// isPicture says whether data is a picture the tracing routes take.
func isPicture(data []byte) bool {
	format, _ := formats.Sniff(data)
	return format.ID == "jpeg" || format.ID == "png"
}

func copyName(photoKey []byte, e records.Entry) (string, error) {
	if e.Sealed {
		return records.OpenCopy(photoKey, e.Record)
	}
	if !copyNamePattern.MatchString(e.PlainName) {
		return "", fmt.Errorf("the record of copy %s holds no copy name", e.CopyID)
	}
	return e.PlainName, nil
}

// addSaved adds the photos saved with Lens Proof. One that is here too, known by the id its
// photo key has in that organization, stays one photo and is compared with what is here. Only
// the fingerprint of a photo that is not here has to be opened.
func (k *keptPhotos) addSaved(saved []records.Record, key *records.Key) {
	local := k.photos
	here := map[string]*tracedPhoto{}
	orgs := map[string]bool{}
	for _, r := range saved {
		if !orgs[r.OrgID] {
			orgs[r.OrgID] = true
			for _, p := range local {
				here[records.PhotoID(p.key, r.OrgID)] = p
			}
		}
		if p := here[r.PhotoID]; p != nil {
			p.saved = r.PhotoID
			continue
		}
		var fp photoPrint
		index, err := key.OpenIndex(r)
		if err == nil {
			err = json.Unmarshal(index.Fingerprint, &fp.numbers)
		}
		switch {
		case err == nil:
			fp.id, fp.model = r.PhotoID, index.FingerprintModel
			k.photos = append(k.photos, &tracedPhoto{prints: []photoPrint{fp}, saved: r.PhotoID})
		case !slices.Contains(slices.Collect(maps.Values(k.unopened)), r.PhotoID): // not counted already
			k.miss(r.PhotoID, r.PhotoID, err)
		}
	}
}

// fetchSaved reads the saved records of one photo into it. A copy that is here stays as it is
// here. A photo that is only saved also gets its key and picture here, and is left without
// copies when they do not open.
func (c *cmd) fetchSaved(ctx context.Context, client *api.Client, key *records.Key, kept *keptPhotos, p *tracedPhoto) *failure {
	saved, f := c.readSaved(ctx, client, p.saved)
	if f != nil {
		return f
	}
	p.saved = ""
	if p.key == nil {
		photoKey, picture, err := key.OpenPhoto(saved.Record)
		if err == nil && photoKey == nil {
			return nil // a photo with no marked copies
		}
		if err == nil && !isPicture(picture) {
			err = fmt.Errorf("the saved record of photo %s holds no JPEG or PNG picture", saved.PhotoID)
		}
		if err != nil {
			kept.miss(saved.PhotoID, saved.PhotoID, err)
			return nil
		}
		p.key, p.prints[0].picture = photoKey, picture
	}
	for _, r := range saved.Copies {
		if p.holds(r.CopyID) {
			continue // it stays as it is here
		}
		name, err := records.OpenCopy(p.key, r)
		if err != nil {
			kept.miss(r.CopyID, r.PhotoID, err)
			continue
		}
		delete(kept.unopened, r.CopyID)
		p.copies = append(p.copies, &tracedCopy{name: name, kept: []records.Entry{{PhotoID: r.PhotoID, CopyID: r.CopyID, Sealed: true}}})
	}
	return nil
}

// lookalike is a kept picture of a photo that looks enough like the picture to compare closely,
// and the photo id it is kept under.
type lookalike struct {
	photo   *tracedPhoto
	id      string
	picture []byte
	score   float64
}

// cosine is how alike the directions of two fingerprints of one length are, from -1 to 1. Their
// sizes do not count, or an imported record with huge numbers would score above every real one.
// Each is divided by its largest number first, so that no square overflows or vanishes. ok is
// false for a fingerprint that is all zeros.
func cosine(a, b []float64) (c float64, ok bool) {
	var largestA, largestB float64
	for i := range a {
		largestA, largestB = max(largestA, math.Abs(a[i])), max(largestB, math.Abs(b[i]))
	}
	var dot, aa, bb float64
	for i := range a {
		x, y := a[i]/largestA, b[i]/largestB
		dot, aa, bb = dot+x*y, aa+x*x, bb+y*y
	}
	c = dot / math.Sqrt(aa*bb)
	return c, !math.IsNaN(c) && !math.IsInf(c, 0)
}

// shortlist scores each kept picture of each photo by the best of the fingerprints kept with
// it, against any region of the picture, drops those under matchFloor, and puts the best first.
// A photo kept with two pictures is compared with each, so that neither hides the other.
// compared says whether any photo had a fingerprint that can be compared. skipped counts the
// copies of photos with none, and one for such a photo whose copies are not read.
func shortlist(photos []*tracedPhoto, model string, regions [][]float64) (best []lookalike, compared bool, skipped int) {
	for _, p := range photos {
		var pictures []lookalike
		for _, fp := range p.prints {
			for _, region := range regions {
				if fp.model != model || len(fp.numbers) != len(region) {
					continue
				}
				score, ok := cosine(region, fp.numbers)
				if !ok {
					continue
				}
				switch i := slices.IndexFunc(pictures, func(l lookalike) bool { return bytes.Equal(l.picture, fp.picture) }); {
				case i < 0:
					pictures = append(pictures, lookalike{p, fp.id, fp.picture, score})
				case score > pictures[i].score:
					pictures[i].id, pictures[i].score = fp.id, score
				}
			}
		}
		if len(pictures) == 0 {
			skipped += max(len(p.copies), 1)
			continue
		}
		compared = true
		for _, l := range pictures {
			if l.score >= matchFloor-1e-12 { // a cosine of exactly the floor can come out one bit under
				best = append(best, l)
			}
		}
	}
	slices.SortStableFunc(best, func(a, b lookalike) int { return cmp.Compare(b.score, a.score) })
	return best, compared, skipped
}

// candidates is the five best of the pictures ranked, and how many photos had a picture left out
// because there were five already. A photo that is only saved has no picture here, so it is read
// first, and one that cannot be used gives its place to the next.
func (c *cmd) candidates(ctx context.Context, client *api.Client, key *records.Key, kept *keptPhotos, ranked []lookalike) (best []lookalike, left int, f *failure) {
	for i, l := range ranked {
		if len(best) == maxReferences {
			others := map[*tracedPhoto]bool{}
			for _, other := range ranked[i:] {
				others[other.photo] = true
			}
			return best, len(others), nil
		}
		if l.photo.key == nil {
			if f := c.fetchSaved(ctx, client, key, kept, l.photo); f != nil {
				return nil, 0, f
			}
			if len(l.photo.copies) == 0 {
				continue
			}
			l.picture = l.photo.prints[0].picture
		}
		best = append(best, l)
	}
	return best, 0, nil
}

type formPart struct {
	name, contentType string
	data              []byte
}

// pictureForm writes the form that /v1/matches and /v1/traces take. A part's file name is its
// own name, so no file name from this computer is sent.
func pictureForm(parts []formPart) (body []byte, contentType string, err error) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for _, p := range parts {
		out, err := w.CreatePart(textproto.MIMEHeader{
			"Content-Disposition": {fmt.Sprintf(`form-data; name=%q; filename=%q`, p.name, p.name)},
			"Content-Type":        {p.contentType},
		})
		if err == nil {
			_, err = out.Write(p.data)
		}
		if err != nil {
			return nil, "", err
		}
	}
	err = w.Close()
	return buf.Bytes(), w.FormDataContentType(), err
}

func picturePart(name string, data []byte) formPart {
	format, _ := formats.Sniff(data)
	return formPart{name, format.MIME, data}
}

// ask sends one picture request and decodes its JSON answer. usable says whether the decoded
// answer is one lps can act on.
func (c *cmd) ask(ctx context.Context, client *api.Client, req api.Request, answer any, usable func() bool) *failure {
	res, err := client.Do(ctx, req)
	if err != nil {
		var apiErr *api.Error
		if !errors.As(err, &apiErr) {
			return fail(exitInternal, "internal_error", err.Error())
		}
		f := apiFailure(apiErr, ctx)
		if f.exit == exitTryLater {
			f.Hint = "Run the same command again later. It is not billed."
		}
		return f
	}
	if json.Unmarshal(res.Body, answer) != nil || !usable() {
		return &failure{exit: exitTryLater, Code: "unexpected_response", RequestID: res.RequestID(),
			Message: "The API answered 200 to " + req.Path + ", but not with an answer lps can use.",
			Hint:    "Run the same command again. It is not billed."}
	}
	return nil
}

// askForm is ask for the two routes that take a form.
func (c *cmd) askForm(ctx context.Context, client *api.Client, path string, parts []formPart, answer any, usable func() bool) *failure {
	body, contentType, err := pictureForm(parts)
	if err != nil {
		return fail(exitInternal, "internal_error", err.Error())
	}
	return c.ask(ctx, client, api.Request{Method: "POST", Path: path, Body: body, Header: map[string]string{"Content-Type": contentType}}, answer, usable)
}

// finding is what the marks in the picture say, about checked copies.
type finding struct {
	verdict verdict
	copy    *tracedCopy // nil for none
	notice  string      // the API's words on the verdict
	checked int
	// alike is the first photo that /v1/matches matched, which fits the picture best. compared
	// is whether any kept fingerprint could be compared with the picture.
	alike    *tracedPhoto
	compared bool
	// uncompared is how many photos looked enough like the picture to compare and were not,
	// because lps compares at most maxReferences.
	uncompared int
}

// reason is why no mark was read, for a none.
func (f finding) reason() reason {
	switch {
	case f.alike != nil:
		return reasonNoMark
	case !f.compared, f.uncompared > 0:
		return reasonNotCompared
	}
	return reasonNoLookalike
}

// add counts next's copies and keeps the stronger answer: matched over lead over none, and the
// first of two leads.
func (f *finding) add(next finding) {
	f.checked += next.checked
	if next.verdict == verdictMatched || f.copy == nil {
		f.verdict, f.copy, f.notice = next.verdict, next.copy, next.notice
	}
}

// namePhotos adds the photos that were sent to a refusal. One bad picture among them makes every
// trace that compares it fail, and the API can only say which reference it was.
func namePhotos(f *failure, sent []lookalike) *failure {
	if f == nil || f.exit != exitRefused {
		return f
	}
	var ids []string
	for _, l := range sent {
		ids = append(ids, l.id)
	}
	return f.hint("If the message is about a reference, it is one of these kept photos, in this order: " + strings.Join(ids, ", ") +
		". `lps records delete <photoId>` removes every record of a photo here, and the next trace runs without it.")
}

// traceOnline narrows the kept photos down to one copy, sending as little as each step needs.
func (c *cmd) traceOnline(ctx context.Context, client *api.Client, picture []byte, contentType string, key *records.Key, kept *keptPhotos) (out finding, skipped int, f *failure) {
	out.verdict = verdictNone
	var report struct {
		Model        string `json:"model"`
		Fingerprints []struct {
			Fingerprint []float64 `json:"fingerprint"`
		} `json:"fingerprints"`
	}
	req := api.Request{Method: "POST", Path: "/v1/fingerprints", Body: picture, Header: map[string]string{"Content-Type": contentType, "X-Lens-Regions": "include"}}
	var regions [][]float64
	if f = c.ask(ctx, client, req, &report, func() bool {
		for _, r := range report.Fingerprints {
			if len(r.Fingerprint) == 0 {
				return false
			}
			regions = append(regions, r.Fingerprint)
		}
		return report.Model != "" && len(regions) > 0
	}); f != nil {
		return out, 0, f
	}
	var ranked []lookalike
	ranked, out.compared, skipped = shortlist(kept.photos, report.Model, regions)
	var best []lookalike
	if best, out.uncompared, f = c.candidates(ctx, client, key, kept, ranked); f != nil {
		return out, skipped, f
	}

	// The photo that looks most like the picture is not always the one the copy was made from,
	// so until a mark matches, the rest are asked about without it.
	suspect := picturePart("suspect", picture)
	asked := map[*tracedPhoto]bool{}
	for len(best) > 0 && out.verdict != verdictMatched {
		parts := []formPart{suspect}
		for _, l := range best {
			parts = append(parts, picturePart("reference", l.picture))
		}
		var match struct {
			Matched   *bool `json:"matched"`
			BestIndex *int  `json:"bestIndex"`
		}
		if f = c.askForm(ctx, client, "/v1/matches", parts, &match, func() bool {
			return match.Matched != nil && (!*match.Matched || match.BestIndex != nil && *match.BestIndex >= 0 && *match.BestIndex < len(best))
		}); f != nil || !*match.Matched {
			return out, skipped, namePhotos(f, best)
		}
		alike := best[*match.BestIndex]
		out.alike = cmp.Or(out.alike, alike.photo)
		if alike.photo.saved != "" { // it may have copies made on another computer
			if f := c.fetchSaved(ctx, client, key, kept, alike.photo); f != nil {
				return out, skipped, f
			}
		}
		marks, f := c.traceCopies(ctx, client, suspect, alike)
		if f != nil {
			return out, skipped, namePhotos(f, []lookalike{alike})
		}
		if asked[alike.photo] {
			marks.checked = 0 // the same copies, asked about with another picture of the photo
		}
		asked[alike.photo] = true
		out.add(marks)
		best = slices.Delete(best, *match.BestIndex, *match.BestIndex+1)
	}
	return out, skipped, nil
}

// traceCopies asks about every copy of the matched photo, in as many requests as that takes.
// A match ends it. A lead is kept while the rest are asked about, because a match beats it.
func (c *cmd) traceCopies(ctx context.Context, client *api.Client, suspect formPart, l lookalike) (out finding, f *failure) {
	out.verdict = verdictNone
	for batch := range slices.Chunk(l.photo.copies, maxCopyNames) {
		asked := struct {
			Key   []byte   `json:"key"` // encoding/json writes base64, as the API takes it
			Names []string `json:"names"`
		}{Key: l.photo.key}
		for _, t := range batch {
			asked.Names = append(asked.Names, t.name)
		}
		copies, err := json.Marshal(asked)
		if err != nil {
			return out, fail(exitInternal, "internal_error", err.Error())
		}
		var report struct {
			Verdict         verdict `json:"verdict"`
			Name            string  `json:"name"`
			UnconfirmedName string  `json:"unconfirmedName"`
			Notice          string  `json:"notice"`
		}
		var named *tracedCopy
		among := func(name string) bool {
			if i := slices.IndexFunc(batch, func(t *tracedCopy) bool { return t.name == name }); i >= 0 {
				named = batch[i]
			}
			return named != nil
		}
		parts := []formPart{suspect, picturePart("reference", l.picture), {"copies", "application/json", copies}}
		if f := c.askForm(ctx, client, "/v1/traces", parts, &report, func() bool {
			switch report.Verdict {
			case verdictMatched:
				return among(report.Name)
			case verdictLead:
				return among(report.UnconfirmedName)
			}
			return report.Verdict == verdictNone
		}); f != nil {
			return out, f
		}
		out.add(finding{verdict: report.Verdict, copy: named, notice: report.Notice, checked: len(batch)})
		if report.Verdict == verdictMatched {
			break
		}
	}
	return out, nil
}

func runTrace(ctx context.Context, c *cmd, args []string) (map[string]any, *failure) {
	set, co := newFlags(c, traceHelp)
	var rf recordsFlags
	var reportPath string
	var force bool
	set.StringVar(&rf.keyFile, "key-file", "", "")
	set.BoolVar(&rf.remote, "remote", false, "")
	set.StringVar(&reportPath, "report", "", "")
	set.BoolVar(&force, "force", false, "")
	pos, f, helped := parseArgs(c, set, args, traceHelp)
	if helped || f != nil {
		return nil, f
	}
	if len(pos) != 1 {
		return nil, fail(exitUsage, "usage", "lps trace takes exactly one picture.").hint("Run lps help trace.")
	}
	input := pos[0]
	picture, format, f := readInput(input, formats.Sign)
	if f != nil {
		return nil, f
	}
	if format.ID != "jpeg" && format.ID != "png" {
		return nil, fail(exitRefused, "unsupported_photo_type", fmt.Sprintf("Only a JPEG or a PNG picture can be traced, and %s is %s. Nothing was sent.", input, format.Label))
	}
	c.subject = shorten(api.Printable(filepath.Base(input)))
	key, f := c.recordsKey(rf)
	if f != nil {
		return nil, f
	}
	dir, err := recordsDir(runtime.GOOS, c.env.Getenv)
	if err != nil {
		return nil, storeFailure(err)
	}
	kept, err := loadKept(records.Store{Dir: dir}, key)
	if err != nil {
		return nil, storeFailure(err)
	}
	switch {
	case rf.remote && key == nil:
		return nil, fail(exitUsage, "no_records_key", "The records saved with Lens Proof are sealed, so --remote needs your records key. Nothing was sent.").
			hint("Pass --key-file <file> or set " + recordsKeyEnv + ".")
	case !rf.remote && len(kept.photos) == 0:
		return nil, nothingToTrace(kept, false)
	}
	var pending *pendingOutput
	if reportPath != "" {
		if pending, f = prepareOutput(input, reportPath, "--report", force); f != nil {
			return nil, f
		}
		defer pending.abort()
		pending.mode = 0o600 // the report names who the copy is for, whoever may read the picture
	}

	ctx, cancel := context.WithTimeout(ctx, co.timeout)
	defer cancel()
	client, f := c.client(ctx)
	if f != nil {
		return nil, f
	}
	c.extra["input"] = input
	// Under GODEBUG, net/http logs what it sends and gets, which here holds a photo key and names.
	log.SetOutput(io.Discard)
	// The saved records are listed first: the picture is not sent when nothing can be compared.
	if rf.remote {
		saved, f := c.listSaved(ctx, client)
		if f != nil {
			return nil, f
		}
		kept.addSaved(saved, key)
		if len(kept.photos) == 0 {
			return nil, nothingToTrace(kept, true)
		}
	}
	found, skipped, f := c.traceOnline(ctx, client, picture, format.MIME, key, &kept)
	if f != nil {
		return nil, f
	}
	result, report := c.traceResult(input, picture, key, &kept, found, skipped)
	if pending != nil {
		if err := pending.commit(redactKeys([]byte(report), c.key)); err != nil {
			return nil, fail(exitInternal, "output_write_failed", fmt.Sprintf("Writing %s failed: %v.", reportPath, err)).
				hint("Tracing is not billed, so it is safe to run the same command again.")
		}
		result["reportPath"] = reportPath
		result["_stderr"] = fmt.Sprintf("%sWrote the report to %s.\n", result["_stderr"], api.Printable(reportPath))
	}
	return result, nil
}

func nothingToTrace(kept keptPhotos, remote bool) *failure {
	where, sent := "on this computer", "Nothing was sent."
	if remote {
		where, sent = "on this computer or saved with Lens Proof", "The picture was not sent."
	}
	switch {
	case kept.why == nil:
		return fail(exitRefused, "record_not_found", "There are no trace records "+where+" to compare with. "+sent).
			hint("lps records list shows them, and --remote the saved ones. " + recordsDirEnv + " names another folder.")
	case errors.Is(kept.why, errSealed):
		return fail(exitUsage, "no_records_key", "The records on this computer are sealed, so comparing them needs your records key. Nothing was sent.").
			hint("Pass --key-file <file> or set " + recordsKeyEnv + ".")
	}
	f := openFailure(kept.why)
	f.Message += " " + sent
	return f
}

// photoName is a photo's id, and its file name when the label of one of its copies has it.
func (k *keptPhotos) photoName(p *tracedPhoto, key *records.Key) (photoID, name string) {
	for _, t := range p.copies {
		if e, _, details := t.holder(key, k.labelled[t.kept[0].CopyID]); details != nil {
			return e.PhotoID, details.PhotoName
		}
	}
	return p.copies[0].kept[0].PhotoID, ""
}

// traceResult words one finding, for the screen and for the file that --report writes. It names
// no copy but the one the finding is about. The file is handed on, so it also leaves out that
// copy's name and every folder.
func (c *cmd) traceResult(input string, picture []byte, key *records.Key, kept *keptPhotos, found finding, skipped int) (map[string]any, string) {
	said, unopened := verdicts[found.verdict], len(kept.unopened)
	result := map[string]any{"input": input, "verdict": found.verdict, "copiesChecked": found.checked,
		"recordsSkippedForModel": skipped, "recordsNotOpened": unopened, "_exit": said.exit}
	if found.notice != "" {
		result["notice"] = found.notice
	}
	var out, report strings.Builder
	fmt.Fprintf(&report, "Lens Proof Sign trace result\nReport made %s\n\n", c.env.Now().UTC().Format("2006-01-02 15:04 UTC"))
	both := io.MultiWriter(&out, &report)
	var why reason
	unread := "" // of a label that is here and was not read
	if found.copy == nil {
		fmt.Fprintf(both, "%s: no marked copy was found in this picture.\n", said.headline)
		why = found.reason()
		result["reason"] = why
		line := reasons[why].line
		if why == reasonNotCompared && found.uncompared > 0 {
			line = "lps compared the five kept pictures that looked most like this one, and none of them matches it."
		}
		if why == reasonNoMark {
			photoID, name := kept.photoName(found.alike, key)
			result["photoId"] = photoID
			photo := "photo " + api.Printable(photoID)
			if name != "" {
				result["photoName"], photo = name, "your photo "+api.Printable(name)
			}
			line = fmt.Sprintf(line, photo)
		}
		fmt.Fprintln(both, line)
	} else {
		e, label, details := found.copy.holder(key, kept.labelled[found.copy.kept[0].CopyID])
		result["photoId"], result["copyId"], result[said.nameField] = e.PhotoID, e.CopyID, found.copy.name
		fmt.Fprintf(both, "%s: copy %s of photo %s\n", said.headline, e.CopyID, e.PhotoID)
		if label != "" {
			result["label"] = label
			fmt.Fprintf(both, "For: %s\n", api.Printable(label))
		} else {
			fmt.Fprintf(&out, "Name: %s\n", found.copy.name)
			if len(kept.labelled[e.CopyID]) > 0 {
				result["labelNotOpened"] = true
				unread = "This copy has a label here that does not open with this records key. If lps records rotate was stopped, run it again until it exits 0.\n"
				if key == nil {
					unread = fmt.Sprintf("This copy has a label here that is sealed. Reading it needs your records key: pass --key-file or set %s.\n", recordsKeyEnv)
				}
			}
		}
		if details != nil {
			// Only whether a file is there: the signed copy is never opened.
			there := isThere(details.CopyPath)
			result["photoName"], result["madeAt"] = details.PhotoName, details.Made.UTC().Format(time.RFC3339)
			result["copyPath"], result["copyPathFound"] = details.CopyPath, there
			gone := ""
			if !there {
				gone = " (not there now)"
			}
			fmt.Fprintf(both, "Photo: %s\nMade: %s\n", api.Printable(details.PhotoName), details.Made.Local().Format(time.DateOnly))
			fmt.Fprintf(&out, "Signed copy: %s%s\n", api.Printable(details.CopyPath), gone)
			fmt.Fprintf(&report, "Signed copy: %s\n", api.Printable(filepath.Base(details.CopyPath)))
			// An imported label can hold any text here.
			if c2pa.IsLabel(details.ManifestID) {
				result["manifestId"] = details.ManifestID
				// The line says whose it is: the traced picture may hold another ID, or none.
				fmt.Fprintf(both, "Signed copy's manifest ID: %s\n", api.Printable(details.ManifestID))
			}
		}
	}
	checked := fmt.Sprintf("Copies checked: %d.\n", found.checked)
	var missed []string // what was not compared or not read
	if unread != "" {
		missed = append(missed, unread)
	}
	if n := found.uncompared; n > 0 && found.verdict != verdictMatched {
		result["photosNotCompared"] = n
		line := "1 more photo looked like the picture and was not compared."
		if n > 1 {
			line = fmt.Sprintf("%d more photos looked like the picture and were not compared.", n)
		}
		missed = append(missed, line+"\n")
	}
	if skipped > 0 {
		missed = append(missed, fmt.Sprintf("Skipped %s made with another fingerprint model.\n", countRecords(skipped)))
	}
	if unopened > 0 {
		line := countRecords(unopened) + " could not be opened, so not compared."
		if key == nil {
			line += fmt.Sprintf(" Sealed records need your records key: pass --key-file or set %s.", recordsKeyEnv)
		}
		missed = append(missed, line+"\n")
	}
	caveats := said.caveat + "\n"
	if advice := reasons[why].advice; advice != "" {
		caveats += advice + "\n"
	}
	msg := checked
	for _, line := range missed {
		msg += c.errp.mark("!", c.errp.warn) + line
	}
	result["_stdoutText"], result["_stderr"] = out.String(), msg+caveats
	fmt.Fprintf(&report, "%s\nPicture traced: %s\nSHA-256: %x\n%s%s", caveats, api.Printable(filepath.Base(input)),
		sha256.Sum256(picture), checked, strings.Join(missed, ""))
	// A text editor also breaks a line at these two, which Printable leaves as they are.
	return result, strings.NewReplacer("\u2028", " ", "\u2029", " ").Replace(report.String())
}

func countRecords(n int) string {
	if n == 1 {
		return "1 record"
	}
	return fmt.Sprintf("%d records", n)
}
