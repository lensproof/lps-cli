package cli

// Ways lps trace can hurt a user:
//   - A lead or a none is taken for a match: it exits 0, or a lead is not called unconfirmed.
//   - It sends the reference picture of a photo that does not look like the one found, or more
//     than five of them, or not the five that look most like it.
//   - It misses a copy: one kept under another id or unsealed, one past the first 1,000, or a
//     match hidden behind an earlier lead.
//   - A record from someone else takes a place among the five with the size of its numbers.
//   - More photos looked like the picture than it compared, and it does not say so, or says
//     that none looks like it.
//   - It prints a photo key, the private key, or the name of a copy that did not match.
//   - The label, which names a person, leaves the computer, or is not shown when it is here.
//   - It says nothing about the records it could not compare, so a none looks complete.
//   - It sends something before it knows that it can answer.
//   - It takes an unusable answer for a verdict, or says that a person leaked the picture.
//   - It stops at the first photo that looks like the picture, so the photo the copy was made
//     from is never asked about.
//   - After a lead it reports the lead although a later request failed, which may hide a match.
//   - It sends a kept reference picture that is not a picture.
//   - It retries outside the published table, or sends an Idempotency-Key that the routes refuse.
//   - A none does not say why, or gives the wrong reason, so the person stops although a larger
//     picture might do, or believes that records were compared that were not.
//   - A none names a copy or a person, or a photo other than the first that looked like the
//     picture, or reads as a match.
//   - The report that --report writes, which is handed on, holds a folder, a copy's name, a
//     photo key, an API key, or where the records or the API are.
//   - The report says something other than the screen, or does not say which picture it is about.
//   - A report path that cannot be used is found only after the picture was sent, or it replaces
//     a file without --force, or the picture itself.
//   - A trace that fails leaves a report or a temp file, or damages a file already there.
//   - Others on the computer can read the report, which names who the copy is for.
//   - A file name or a label starts a new line in the report.
//   - --report changes the exit code or the answer.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	hexenc "encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	stdjpeg "image/jpeg"
	"io"
	"log"
	"math"
	"mime"
	"mime/multipart"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lensproof/lps-cli/internal/records"
)

var found = append(append([]byte{}, jpeg...), "found"...)

// tracer stands in for the three picture routes. The photo found shows the photo whose
// reference picture is shows, and holds the mark of the copy named matched, or only the public
// mark of the one named lead.
type tracer struct {
	t       *testing.T
	regions [][]float64
	shows   []byte
	// also are more photos the picture looks like, picked when those before them are not sent.
	also    [][]byte
	matched string
	lead    string
	// marks, when set, answers each trace request in turn in place of matched and lead.
	marks []string
	asked int
	// copied is the answer to POST /v1/copies.
	copied reply
}

func formOf(t *testing.T, r got) map[string][][]byte {
	_, params, err := mime.ParseMediaType(r.header.Get("Content-Type"))
	if err != nil {
		t.Errorf("%s: %v", r.path, err)
		return nil
	}
	parts := map[string][][]byte{}
	for reader := multipart.NewReader(bytes.NewReader(r.body), params["boundary"]); ; {
		p, err := reader.NextRawPart()
		if err != nil {
			return parts
		}
		data, _ := io.ReadAll(p)
		parts[p.FormName()] = append(parts[p.FormName()], data)
	}
}

type sentCopies struct {
	Key   string   `json:"key"`
	Names []string `json:"names"`
}

func copiesOf(t *testing.T, r got) sentCopies {
	var c sentCopies
	parts := formOf(t, r)["copies"]
	if len(parts) != 1 || json.Unmarshal(parts[0], &c) != nil {
		t.Errorf("the copies part is not as the API takes it: %q", parts)
	}
	return c
}

func answered(v any) reply {
	body, _ := json.Marshal(v)
	return reply{body: body}
}

func (tr *tracer) answer(r got) reply {
	switch r.path {
	case "/v1/copies":
		return tr.copied
	case "/v1/fingerprints":
		var prints []map[string]any
		for _, f := range tr.regions {
			prints = append(prints, map[string]any{"region": map[string]int{"x": 0, "y": 0, "width": 9, "height": 9}, "fingerprint": f})
		}
		return answered(map[string]any{"model": "sscd-1", "width": 900, "height": 600, "fingerprints": prints})
	case "/v1/matches":
		references := formOf(tr.t, r)["reference"]
		for _, alike := range append([][]byte{tr.shows}, tr.also...) {
			for i, reference := range references {
				if bytes.Equal(reference, alike) {
					return answered(map[string]any{"matched": true, "bestIndex": i, "score": 0.9, "basis": "visual_match_only", "notice": "Visual only."})
				}
			}
		}
		return answered(map[string]any{"matched": false, "basis": "visual_match_only", "notice": "Visual only."})
	case "/v1/traces":
		names := copiesOf(tr.t, r).Names
		verdict := "none"
		if len(tr.marks) > 0 {
			verdict = tr.marks[min(tr.asked, len(tr.marks)-1)]
		} else if slices.Contains(names, tr.matched) {
			verdict = "matched"
		} else if slices.Contains(names, tr.lead) {
			verdict = "lead"
		}
		tr.asked++
		out := map[string]any{"verdict": verdict, "notice": "Stub notice."}
		pick := func(want string) string {
			if slices.Contains(names, want) {
				return want
			}
			return names[0]
		}
		switch verdict {
		case "matched":
			out["name"] = pick(tr.matched)
		case "lead":
			out["unconfirmedName"] = pick(tr.lead)
		}
		return answered(out)
	}
	return reply{status: 404, code: "not_found"}
}

type traceHarness struct {
	*harness
	api     *fakeAPI
	tr      *tracer
	key     *records.Key
	store   records.Store
	suspect string
	names   []string // every copy name kept
	keys    []string // every photo key kept
}

// toward is a fingerprint that scores s against the whole picture found, [1,0,0].
func toward(s float64) []float64 { return []float64{s, 0, math.Sqrt(1 - s*s)} }

func newTraceHarness(t *testing.T) *traceHarness {
	api := newAPI(t)
	h := &traceHarness{harness: newHarness(t, api), api: api, tr: &tracer{t: t, regions: [][]float64{{1, 0, 0}}}}
	api.answer = h.tr.answer
	h.vars["LPS_RECORDS_DIR"] = filepath.Join(t.TempDir(), "records")
	h.store = records.Store{Dir: h.vars["LPS_RECORDS_DIR"]}
	k, err := records.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	h.key = k
	h.vars["LPS_RECORDS_KEY"] = filepath.Join(h.dir, "records-key.pem")
	if err := k.WriteNew(h.vars["LPS_RECORDS_KEY"]); err != nil {
		t.Fatal(err)
	}
	h.suspect = h.file("found.jpg", found)
	return h
}

// shot is one photo, as the answers of lps copy describe it.
type shot struct {
	key, picture []byte
	print        []float64
	model        string
}

// smallJPEG is a real JPEG, about the smallest that import takes as a reference picture.
var smallJPEG = jpegOf(256, 8)

// jpegOf is a gray JPEG of that size.
func jpegOf(width, height int) []byte {
	var b bytes.Buffer
	if err := stdjpeg.Encode(&b, image.NewGray(image.Rect(0, 0, width, height)), nil); err != nil {
		panic(err)
	}
	return b.Bytes()
}

// The bytes after a JPEG's end tell one shot's picture from another's.
func newShot(n byte, print []float64) shot {
	return shot{key: photoKey(), picture: append(bytes.Clone(smallJPEG), 'p', n), print: print, model: "sscd-1"}
}

func (h *traceHarness) trace(s shot, org string) records.Trace {
	print, _ := json.Marshal(s.print)
	t := records.Trace{Version: 1, PhotoID: records.PhotoID(s.key, org), Key: base64.StdEncoding.EncodeToString(s.key), Name: hexenc.EncodeToString(photoKey()),
		Picture: base64.StdEncoding.EncodeToString(s.picture), FingerprintModel: s.model, Fingerprint: print}
	h.names, h.keys = append(h.names, t.Name), append(h.keys, t.Key)
	return t
}

// keepSealed keeps a trace record sealed to key, with who it is for when label is not empty.
func (h *traceHarness) keepSealed(key *records.Key, trace records.Trace, org, label string) records.Record {
	h.t.Helper()
	r, err := key.Seal(org, trace, true)
	if err != nil {
		h.t.Fatal(err)
	}
	if err := h.store.Add(r); err != nil {
		h.t.Fatal(err)
	}
	if label != "" {
		l, err := key.SealLabel(r.PhotoID, r.CopyID, label)
		if err != nil {
			h.t.Fatal(err)
		}
		if err := h.store.AddLabel(l); err != nil {
			h.t.Fatal(err)
		}
	}
	return r
}

func (h *traceHarness) sealed(s shot, org, label string) (string, records.Record) {
	trace := h.trace(s, org)
	return trace.Name, h.keepSealed(h.key, trace, org, label)
}

func (h *traceHarness) plain(s shot, org, label string) (string, records.Trace) {
	h.t.Helper()
	trace := h.trace(s, org)
	if err := h.store.AddPlain(trace); err != nil {
		h.t.Fatal(err)
	}
	if label != "" {
		name, _ := hexenc.DecodeString(trace.Name)
		if err := h.store.AddPlainLabel(trace.PhotoID, records.CopyID(s.key, name), label, nil); err != nil {
			h.t.Fatal(err)
		}
	}
	return trace.Name, trace
}

func (h *traceHarness) expect(exit int, code string, args ...string) map[string]any {
	h.t.Helper()
	got := h.run(append([]string{"trace", "--json"}, args...)...)
	m := h.json()
	if got != exit || errCode(m) != code {
		h.t.Fatalf("trace %v: exit %d %q, want %d %q\n%s", args, got, errCode(m), exit, code, h.stdout.String())
	}
	if h.stderr.Len() != 0 {
		h.t.Errorf("trace %v: stderr under --json: %s", args, h.stderr.String())
	}
	return m
}

// noSecrets fails when the output holds a photo key, the private key, or a copy's name other
// than the one the answer is about.
func (h *traceHarness) noSecrets(answer string) {
	h.t.Helper()
	pem, _ := os.ReadFile(filepath.Join(h.dir, "records-key.pem"))
	out := h.stdout.String() + h.stderr.String()
	for _, key := range h.keys {
		if strings.Contains(out, key) {
			h.t.Errorf("a photo key was printed:\n%s", out)
		}
	}
	for _, name := range h.names {
		if name != answer && strings.Contains(out, name) {
			h.t.Errorf("the name of a copy that did not match was printed:\n%s", out)
		}
	}
	if strings.Contains(out, strings.Split(string(pem), "\n")[1]) {
		h.t.Errorf("the private key was printed:\n%s", out)
	}
}

func (h *traceHarness) paths() []string {
	var paths []string
	for _, r := range h.api.requests() {
		paths = append(paths, r.path)
	}
	return paths
}

func (h *traceHarness) sentTo(path string) []got {
	var found []got
	for _, r := range h.api.requests() {
		if r.path == path {
			found = append(found, r)
		}
	}
	return found
}

// nothingOf says that no request holds any of words. A request has a random key in base64, where three
// letters turn up by chance, so a name needs more than that.
func (h *traceHarness) nothingOf(words ...string) {
	h.t.Helper()
	for _, word := range words {
		if len(word) < 4 {
			h.t.Fatalf("%q is too short to look for in a random key", word)
		}
	}
	for _, r := range h.api.requests() {
		var all strings.Builder
		r.header.Write(&all)
		for _, word := range words {
			if strings.Contains(all.String()+r.path+string(r.body), word) {
				h.t.Errorf("%q was sent to %s", word, r.path)
			}
		}
	}
}

func TestTraceNamesTheCopyThatMatched(t *testing.T) {
	h := newTraceHarness(t)
	a, b := newShot(1, toward(0.9)), newShot(2, toward(0.2))
	dana, record := h.sealed(a, "org_01TEST", label)
	sam, _ := h.sealed(a, "org_01TEST", "Sam Roe")
	h.sealed(b, "org_01TEST", "Kim Poe")
	h.tr.shows, h.tr.matched = a.picture, dana

	m := h.expect(exitOK, "", h.suspect)
	for field, want := range map[string]any{"verdict": "matched", "photoId": record.PhotoID, "copyId": record.CopyID, "name": dana, "label": label,
		"copiesChecked": float64(2), "recordsSkippedForModel": float64(0), "notice": "Stub notice."} {
		if m[field] != want {
			t.Errorf("%s = %v, want %v", field, m[field], want)
		}
	}
	h.noSecrets(dana)

	if got := h.paths(); !slices.Equal(got, []string{"/v1/fingerprints", "/v1/matches", "/v1/traces"}) {
		t.Fatalf("sent %v", got)
	}
	first := h.api.requests()[0]
	if first.header.Get("X-Lens-Regions") != "include" || first.header.Get("Content-Type") != "image/jpeg" || !bytes.Equal(first.body, found) {
		t.Errorf("the picture was not sent as the API takes it: %v", first.header)
	}
	match := formOf(t, h.api.requests()[1])
	if len(match["suspect"]) != 1 || !bytes.Equal(match["suspect"][0], found) || len(match["reference"]) != 1 || !bytes.Equal(match["reference"][0], a.picture) {
		t.Error("matches got other pictures than the one found and the one photo that looks like it")
	}
	trace := h.api.requests()[2]
	parts, copies := formOf(t, trace), copiesOf(t, trace)
	slices.Sort(copies.Names)
	want := []string{dana, sam}
	slices.Sort(want)
	if !bytes.Equal(parts["suspect"][0], found) || !bytes.Equal(parts["reference"][0], a.picture) || copies.Key != base64.StdEncoding.EncodeToString(a.key) || !slices.Equal(copies.Names, want) {
		t.Errorf("traces got other than the matched photo and its copies: %v", copies.Names)
	}
	for _, r := range h.api.requests() {
		if r.header.Get("Idempotency-Key") != "" {
			t.Errorf("%s takes no Idempotency-Key", r.path)
		}
	}
	h.nothingOf("Dana", "Sam Roe", "Kim Poe", record.PhotoID, "found.jpg")

	if code := h.run("trace", h.suspect); code != exitOK {
		t.Fatal(code, h.stderr.String())
	}
	out := h.stdout.String()
	for _, want := range []string{"Matched", record.CopyID, record.PhotoID, label} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout lacks %q: %s", want, out)
		}
	}
	if strings.Contains(out, dana) {
		t.Error("the name is for a copy without a label:", out)
	}
	if said := h.stderr.String(); !strings.Contains(said, "Copies checked: 2") || !strings.Contains(said, "not who shared it") || strings.Contains(strings.ToLower(out+said), "leaked") {
		t.Errorf("stderr: %s", said)
	}
	h.noSecrets(dana)
}

// A label that is here and was not read says so: the copy is for someone, and this answer alone
// would read as if nobody had been named.
func TestTraceShowsTheNameWhenThereIsNoLabelHere(t *testing.T) {
	stranger, _ := records.NewKey()
	for what, c := range map[string]struct {
		told string // what a person is told of a label that is here, "" when there is none
		keep func(h *traceHarness, s shot) string
	}{
		"no label": {"", func(h *traceHarness, s shot) string { name, _ := h.sealed(s, "local", ""); return name }},
		"a label sealed to another key, as a stopped rotation leaves it": {"lps records rotate", func(h *traceHarness, s shot) string {
			name, r := h.sealed(s, "local", "")
			l, _ := stranger.SealLabel(r.PhotoID, r.CopyID, label)
			h.store.AddLabel(l)
			return name
		}},
		"a sealed label and no records key": {"LPS_RECORDS_KEY", func(h *traceHarness, s shot) string {
			name, trace := h.plain(s, "local", "")
			h.keepSealed(h.key, trace, "local", label)
			delete(h.vars, "LPS_RECORDS_KEY")
			return name
		}},
	} {
		h := newTraceHarness(t)
		a := newShot(1, toward(0.9))
		name := c.keep(h, a)
		h.tr.shows, h.tr.matched = a.picture, name
		m := h.expect(exitOK, "", h.suspect)
		if m["label"] != nil || m["name"] != name || (m["labelNotOpened"] == true) != (c.told != "") {
			t.Errorf("%s: %v", what, m)
		}
		if code := h.run("trace", h.suspect); code != exitOK || !strings.Contains(h.stdout.String(), name) {
			t.Errorf("%s: the copy cannot be told apart: %d %s", what, code, h.stdout.String())
		}
		if said := h.stderr.String(); strings.Contains(said, "label") != (c.told != "") || !strings.Contains(said, c.told) {
			t.Errorf("%s: stderr %s", what, said)
		}
	}
}

func TestTraceNeverTakesALeadForAMatch(t *testing.T) {
	h := newTraceHarness(t)
	a := newShot(1, toward(0.9))
	name, record := h.sealed(a, "local", label)
	h.sealed(a, "local", "Sam")
	h.tr.shows, h.tr.lead = a.picture, name

	m := h.expect(11, "", h.suspect)
	if m["verdict"] != "lead" || m["unconfirmedName"] != name || m["name"] != nil || m["copyId"] != record.CopyID || m["exitCode"] != float64(11) {
		t.Fatalf("%v", m)
	}
	h.noSecrets(name)
	if code := h.run("trace", h.suspect); code != 11 {
		t.Fatal(code, h.stderr.String())
	}
	out, said := h.stdout.String(), h.stderr.String()
	if !strings.Contains(out, "unconfirmed") || strings.Contains(out, "Matched") || !strings.Contains(said, "not evidence against anyone") || strings.Contains(strings.ToLower(out+said), "leaked") {
		t.Fatalf("a lead reads as more than it is:\n%s%s", out, said)
	}
	h.noSecrets(name)
}

func TestTraceNoneHasItsOwnExitCode(t *testing.T) {
	for what, c := range map[string]struct {
		score   float64
		shows   bool
		paths   int
		checked float64
	}{
		"no mark":                    {score: 0.9, shows: true, paths: 3, checked: 2},
		"no photo matches":           {score: 0.9, shows: false, paths: 2, checked: 0},
		"no photo is over the floor": {score: 0.54, shows: true, paths: 1, checked: 0},
	} {
		h := newTraceHarness(t)
		a := newShot(1, toward(c.score))
		h.sealed(a, "local", label)
		h.sealed(a, "local", "Sam")
		if c.shows {
			h.tr.shows = a.picture
		}
		m := h.expect(12, "", h.suspect)
		if m["verdict"] != "none" || m["copiesChecked"] != c.checked || len(h.api.requests()) != c.paths {
			t.Errorf("%s: %v, sent %v", what, m, h.paths())
		}
		for _, field := range []string{"name", "unconfirmedName", "copyId", "label"} {
			if m[field] != nil {
				t.Errorf("%s: none names a %s: %v", what, field, m[field])
			}
		}
		if (m["photoId"] != nil) != (what == "no mark") {
			t.Errorf("%s: photoId = %v", what, m["photoId"])
		}
		h.noSecrets("")
		if code := h.run("trace", h.suspect); code != 12 || !strings.Contains(h.stdout.String(), "None") || !strings.Contains(h.stderr.String(), "can still be one of your copies") {
			t.Errorf("%s: %d %s%s", what, code, h.stdout.String(), h.stderr.String())
		}
		h.noSecrets("")
	}
}

func TestTraceSendsOnlyTheFiveBestPhotosOverTheFloor(t *testing.T) {
	h := newTraceHarness(t)
	// A part of the picture found, [0,1,0], is one photo that the whole picture does not show.
	h.tr.regions = append(h.tr.regions, []float64{0, 1, 0})
	var shots []shot
	for i, print := range [][]float64{toward(0.6), toward(0.9), toward(0.55), toward(0.7), toward(0.549), toward(0.58), toward(0.8),
		{0, 0.99, math.Sqrt(1 - 0.99*0.99)}} {
		s := newShot(byte(i), print)
		h.sealed(s, "local", "")
		shots = append(shots, s)
	}
	h.tr.shows = shots[6].picture // the third best
	m := h.expect(12, "", h.suspect)
	if m["copiesChecked"] != float64(1) {
		t.Fatalf("%v", m)
	}
	references := formOf(t, h.sentTo("/v1/matches")[0])["reference"]
	best := []int{7, 1, 6, 3, 0}
	if len(references) != len(best) {
		t.Fatalf("sent %d references", len(references))
	}
	for i, n := range best {
		if !bytes.Equal(references[i], shots[n].picture) {
			t.Errorf("reference %d is not photo %d, scoring best first", i, n)
		}
	}
	// No mark in the third best, so the rest of the five are asked about, and no sixth joins them.
	if again := h.sentTo("/v1/matches"); len(again) != 2 || !slices.EqualFunc(formOf(t, again[1])["reference"], [][]byte{shots[7].picture, shots[1].picture, shots[3].picture, shots[0].picture}, bytes.Equal) {
		t.Errorf("after no mark, %d match requests", len(again))
	}
	trace := h.sentTo("/v1/traces")[0]
	if !bytes.Equal(formOf(t, trace)["reference"][0], shots[6].picture) || copiesOf(t, trace).Key != base64.StdEncoding.EncodeToString(shots[6].key) {
		t.Error("traces was not asked about the photo that matched")
	}

	// 0.55 is worth sending, and anything under it never leaves.
	h = newTraceHarness(t)
	at, under := newShot(1, toward(0.55)), newShot(2, toward(0.5499))
	h.sealed(at, "local", "")
	h.sealed(under, "local", "")
	h.expect(12, "", h.suspect)
	references = formOf(t, h.sentTo("/v1/matches")[0])["reference"]
	if len(references) != 1 || !bytes.Equal(references[0], at.picture) {
		t.Fatalf("sent %d references", len(references))
	}
	h.nothingOf(string(under.picture), base64.StdEncoding.EncodeToString(under.key))
}

// sealedShots keeps one photo for each fingerprint, and gives them.
func (h *traceHarness) sealedShots(prints ...[]float64) (shots []shot) {
	for i, print := range prints {
		s := newShot(byte(i+1), print)
		h.sealed(s, "local", "")
		shots = append(shots, s)
	}
	return shots
}

// comparedIn fails unless the first /v1/matches request compared exactly these, in this order.
func (h *traceHarness) comparedIn(want ...shot) {
	h.t.Helper()
	references := formOf(h.t, h.sentTo("/v1/matches")[0])["reference"]
	if !slices.EqualFunc(references, want, func(b []byte, s shot) bool { return bytes.Equal(b, s.picture) }) {
		var got []byte
		for _, r := range references {
			got = append(got, r[len(r)-1])
		}
		h.t.Errorf("compared photos %v", got)
	}
}

// A fingerprint is a direction. How large its numbers are buys no place among the five.
func TestTraceRanksPhotosByDirectionNotByLength(t *testing.T) {
	long := func(by float64, print []float64) []float64 {
		for i := range print {
			print[i] *= by
		}
		return print
	}
	h := newTraceHarness(t)
	// Real fingerprints are about one long, and keep their order. The five others score 0.707.
	huge := []float64{1e300, 1e300, 0}
	shots := h.sealedShots(long(1.001, toward(0.8)), long(0.999, toward(0.9)), toward(0.85), huge, huge, huge, huge, huge)
	h.expect(exitNoMatch, "", h.suspect)
	references := formOf(t, h.sentTo("/v1/matches")[0])["reference"]
	for i, s := range []shot{shots[1], shots[2], shots[0]} {
		if len(references) != 5 || !bytes.Equal(references[i], s.picture) {
			t.Fatalf("reference %d of %d is not the real photo it should be", i, len(references))
		}
	}

	// Numbers too large or too small to square are compared too, and a fingerprint of no length
	// is not.
	h = newTraceHarness(t)
	shots = h.sealedShots([]float64{1e308, 1e308, 1e308}, []float64{3e-300, 0, 4e-300}, []float64{0, 0, 0})
	m := h.expect(exitNoMatch, "", h.suspect)
	h.comparedIn(shots[1], shots[0])
	if m["recordsSkippedForModel"] != float64(1) {
		t.Errorf("%v", m)
	}
}

// Only five photos are compared. When more looked like the picture, an answer that is not a
// match is not complete, and a none must not say that no photo looks like it.
func TestTraceNamesTheKeptPhotosWhenTheAPIRefusesAPicture(t *testing.T) {
	for _, path := range []string{"/v1/matches", "/v1/traces"} {
		t.Run(path, func(t *testing.T) {
			h := newTraceHarness(t)
			a, b := newShot(1, toward(0.8)), newShot(2, toward(0.9))
			h.sealed(a, "local", label)
			h.sealed(b, "local", "Kim")
			h.tr.shows = a.picture
			h.api.answer = func(r got) reply {
				if r.path == path {
					return reply{status: 422, code: "unreadable_file"}
				}
				return h.tr.answer(r)
			}
			// In the order in which they were sent, so that the API's "Reference 2" can be found.
			want := ": " + records.PhotoID(b.key, "local") + ", " + records.PhotoID(a.key, "local") + "."
			if path == "/v1/traces" {
				want = ": " + records.PhotoID(a.key, "local") + "."
			}
			_, hint := failureOf(h.expect(exitRefused, "unreadable_file", h.suspect))
			if !strings.Contains(hint, want) || !strings.Contains(hint, "`lps records delete <photoId>`") {
				t.Errorf("hint = %q, want %q in it", hint, want)
			}
		})
	}
}

func TestTraceSaysWhenMorePhotosLookedLikeThePictureThanItCompared(t *testing.T) {
	const (
		one  = "1 more photo looked like the picture and was not compared."
		two  = "2 more photos looked like the picture and were not compared."
		five = "lps compared the five kept pictures that looked most like this one, and none of them matches it."
	)
	for what, c := range map[string]struct {
		photos          int
		shows           bool // /v1/matches takes the best photo for the picture
		matched, lead   bool
		exit            int
		notCompared     any
		why, line, more any
	}{
		"five are all compared":   {photos: 5, exit: exitNoMatch, why: "no_lookalike", line: noLookalike},
		"a sixth is not":          {photos: 6, exit: exitNoMatch, notCompared: float64(1), why: "not_compared", line: five, more: one},
		"a seventh is not either": {photos: 7, exit: exitNoMatch, notCompared: float64(2), why: "not_compared", line: five, more: two},
		"one looks alike":         {photos: 7, shows: true, exit: exitNoMatch, notCompared: float64(2), why: "no_mark", more: two},
		"a lead":                  {photos: 7, shows: true, lead: true, exit: exitLead, notCompared: float64(2), more: two},
		"a match":                 {photos: 7, shows: true, matched: true, exit: exitOK},
	} {
		t.Run(what, func(t *testing.T) {
			h := newTraceHarness(t)
			var prints [][]float64
			for i := range c.photos {
				prints = append(prints, toward(0.9-0.04*float64(i)))
			}
			shots := h.sealedShots(prints...)
			if c.shows {
				h.tr.shows = shots[0].picture
			}
			if c.matched {
				h.tr.matched = h.names[0]
			}
			if c.lead {
				h.tr.lead = h.names[0]
			}
			m := h.expect(c.exit, "", h.suspect)
			if m["photosNotCompared"] != c.notCompared || m["reason"] != c.why {
				t.Errorf("photosNotCompared = %v, reason = %v", m["photosNotCompared"], m["reason"])
			}
			report := h.reported(c.exit, h.suspect)
			h.run("trace", h.suspect)
			screen := h.stdout.String() + h.stderr.String()
			for where, said := range map[string]string{"the screen": screen, "the report": report} {
				if c.more == nil {
					if strings.Contains(said, "were not compared") || strings.Contains(said, "was not compared") {
						t.Errorf("%s: %s", where, said)
					}
				} else if !strings.Contains(said, c.more.(string)) {
					t.Errorf("%s lacks %q:\n%s", where, c.more, said)
				}
				if c.line != nil && !strings.Contains(said, c.line.(string)) {
					t.Errorf("%s lacks %q:\n%s", where, c.line, said)
				}
				if c.notCompared != nil && strings.Contains(said, noLookalike) {
					t.Errorf("%s says that none looks like it:\n%s", where, said)
				}
			}
		})
	}
}

func TestTraceFindsEveryCopyOfAPhotoHoweverItIsKept(t *testing.T) {
	a := newShot(1, toward(0.9))
	for _, target := range []string{"plain", "sealed", "both"} {
		h := newTraceHarness(t)
		plainName, plainTrace := h.plain(a, "org_SERVER", "Patricia")
		sealedName, sealedRecord := h.sealed(a, "local", "Samantha")
		// One copy kept both ways, with its label on the sealed one only.
		_, both := h.plain(a, "org_SERVER", "")
		bothRecord := h.keepSealed(h.key, both, "local", label)
		h.tr.shows = a.picture
		var name, photoID, who string
		switch target {
		case "plain":
			name, photoID, who = plainName, plainTrace.PhotoID, "Patricia"
		case "sealed":
			name, photoID, who = sealedName, sealedRecord.PhotoID, "Samantha"
		case "both":
			name, photoID, who = both.Name, bothRecord.PhotoID, label
		}
		h.tr.matched = name
		m := h.expect(exitOK, "", h.suspect)
		if m["label"] != who || m["photoId"] != photoID || m["copiesChecked"] != float64(3) {
			t.Errorf("%s: %v", target, m)
		}
		if refs := formOf(t, h.sentTo("/v1/matches")[0])["reference"]; len(refs) != 1 {
			t.Errorf("%s: one photo went out as %d", target, len(refs))
		}
		sent := copiesOf(t, h.sentTo("/v1/traces")[0]).Names
		slices.Sort(sent)
		want := []string{plainName, sealedName, both.Name}
		slices.Sort(want)
		if !slices.Equal(sent, want) {
			t.Errorf("%s: the API refuses a name sent twice, and needs each once: %v", target, sent)
		}
		h.noSecrets(name)
		h.nothingOf("Patricia", "Samantha", "Dana")
	}
}

// manyCopies keeps n plain copies of one photo, written as the store lays them out: the
// store's own writes sync each file, which takes too long for a thousand of them.
func (h *traceHarness) manyCopies(s shot, n int) []string {
	h.t.Helper()
	_, first := h.plain(s, "local", "")
	names := []string{first.Name}
	for len(names) < n {
		name := photoKey()
		id := records.CopyID(s.key, name)
		data, _ := json.Marshal(records.PlainCopy{Version: 1, PhotoID: first.PhotoID, CopyID: id, Name: hexenc.EncodeToString(name)})
		if err := os.WriteFile(filepath.Join(h.store.Dir, first.PhotoID, id+".plain.json"), data, 0o600); err != nil {
			h.t.Fatal(err)
		}
		names = append(names, hexenc.EncodeToString(name))
	}
	h.names = names
	return names
}

func TestTraceAsksAboutEveryCopyAndAMatchBeatsALead(t *testing.T) {
	h := newTraceHarness(t)
	a := newShot(1, toward(0.9))
	all := h.manyCopies(a, 1001)
	slices.Sort(all)
	h.tr.shows = a.picture
	for _, c := range []struct {
		marks   []string
		exit    int
		verdict string
		from    int // the request whose name is the answer
		asked   int
		checked float64
	}{
		{[]string{"lead", "matched"}, exitOK, "matched", 1, 2, 1001},
		{[]string{"matched"}, exitOK, "matched", 0, 1, 1000},
		{[]string{"lead", "none"}, 11, "lead", 0, 2, 1001},
		{[]string{"none", "lead"}, 11, "lead", 1, 2, 1001},
		{[]string{"none", "none"}, 12, "none", -1, 2, 1001},
	} {
		before := len(h.sentTo("/v1/traces"))
		h.tr.marks, h.tr.asked = c.marks, 0
		m := h.expect(c.exit, "", h.suspect)
		asked := h.sentTo("/v1/traces")[before:]
		if m["verdict"] != c.verdict || m["copiesChecked"] != c.checked || len(asked) != c.asked {
			t.Fatalf("%v: %v %v, %d requests", c.marks, m["verdict"], m["copiesChecked"], len(asked))
		}
		var sent []string
		for _, r := range asked {
			names := copiesOf(t, r).Names
			if len(names) > 1000 {
				t.Fatalf("%v: %d names in one request", c.marks, len(names))
			}
			sent = append(sent, names...)
		}
		slices.Sort(sent)
		if len(asked) == 2 && !slices.Equal(sent, all) {
			t.Fatalf("%v: not every copy was asked about: %d", c.marks, len(sent))
		}
		if c.from >= 0 {
			name, _ := m["name"].(string)
			if c.verdict == "lead" {
				name, _ = m["unconfirmedName"].(string)
			}
			if name != copiesOf(t, asked[c.from]).Names[0] {
				t.Fatalf("%v: the answer is not request %d's", c.marks, c.from)
			}
		}
	}
}

func TestTraceSaysWhatItCouldNotCompare(t *testing.T) {
	h := newTraceHarness(t)
	a, old, theirs := newShot(1, toward(0.9)), newShot(2, toward(0.95)), newShot(3, toward(0.99))
	old.model = "sscd-0"
	h.plain(a, "local", "Pat")
	h.sealed(old, "local", "")
	h.sealed(old, "local", "")
	stranger, _ := records.NewKey()
	h.keepSealed(stranger, h.trace(theirs, "local"), "local", "")
	h.tr.shows = a.picture

	m := h.expect(12, "", h.suspect)
	if m["recordsSkippedForModel"] != float64(2) || m["recordsNotOpened"] != float64(1) || m["copiesChecked"] != float64(1) {
		t.Fatalf("%v", m)
	}
	h.nothingOf(string(old.picture), string(theirs.picture))
	if code := h.run("trace", h.suspect); code != 12 {
		t.Fatal(code, h.stderr.String())
	}
	for _, want := range []string{"Skipped 2 records made with another fingerprint model", "1 record could not be opened"} {
		if !strings.Contains(h.stderr.String(), want) {
			t.Errorf("stderr lacks %q: %s", want, h.stderr.String())
		}
	}

	// With no records key the unsealed ones still trace, and the sealed ones are counted.
	delete(h.vars, "LPS_RECORDS_KEY")
	if m := h.expect(12, "", h.suspect); m["recordsNotOpened"] != float64(3) || m["recordsSkippedForModel"] != float64(0) || m["copiesChecked"] != float64(1) {
		t.Fatalf("%v", m)
	}
	if h.run("trace", h.suspect); !strings.Contains(h.stderr.String(), "LPS_RECORDS_KEY") {
		t.Errorf("it does not say how to open them: %s", h.stderr.String())
	}
}

func TestTraceSendsNothingUntilItCanAnswer(t *testing.T) {
	h := newTraceHarness(t)
	big := make([]byte, 10_000_001)
	copy(big, jpeg)
	refuse := func(exit int, code string, args ...string) {
		t.Helper()
		h.expect(exit, code, args...)
		if n := len(h.api.requests()); n != 0 {
			t.Fatalf("%v: sent %d requests", args, n)
		}
	}
	// An empty records folder has nothing to compare with, and reading does not create it.
	refuse(exitRefused, "record_not_found", h.suspect)
	if _, err := os.Stat(h.store.Dir); err == nil {
		t.Error("trace made the records folder")
	}
	h.sealed(newShot(1, toward(0.9)), "local", label)

	refuse(exitUsage, "usage")
	refuse(exitUsage, "usage", h.suspect, h.suspect)
	refuse(exitRefused, "input_unreadable", filepath.Join(h.dir, "nope.jpg"))
	refuse(exitRefused, "unrecognized_file", h.file("words.jpg", []byte("hello")))
	refuse(exitRefused, "unsupported_photo_type", h.file("a.gif", []byte("GIF89a......")))
	refuse(exitRefused, "file_too_large", h.file("big.jpg", big))
	refuse(exitRefused, "key_file_shared", h.suspect, "--key-file", h.suspect)
	stranger, _ := records.NewKey()
	other := filepath.Join(h.dir, "stranger.pem")
	stranger.WriteNew(other)
	refuse(exitRefused, "record_other_key", h.suspect, "--key-file", other)
	keyFile := h.vars["LPS_RECORDS_KEY"]
	delete(h.vars, "LPS_RECORDS_KEY")
	refuse(exitUsage, "no_records_key", h.suspect)
	h.vars["LPS_RECORDS_KEY"] = keyFile
	h.vars["LPS_RECORDS_DIR"] = "relative"
	refuse(exitRefused, "records_folder_unusable", h.suspect)
	h.vars["LPS_RECORDS_DIR"] = h.store.Dir
	delete(h.vars, "LENS_PROOF_SIGN_API_KEY")
	refuse(exitAuth, "missing_api_key", h.suspect)
}

func TestTraceTakesNoVerdictFromAnAnswerItCannotUse(t *testing.T) {
	stray := strings.Repeat("ab", 32)
	for what, bad := range map[string]struct {
		path string
		body string
	}{
		"fingerprints: not JSON":     {"/v1/fingerprints", "<html>"},
		"fingerprints: none":         {"/v1/fingerprints", `{"model":"sscd-1","fingerprints":[]}`},
		"fingerprints: no model":     {"/v1/fingerprints", `{"fingerprints":[{"fingerprint":[1,0,0]}]}`},
		"fingerprints: no numbers":   {"/v1/fingerprints", `{"model":"sscd-1","fingerprints":[{}]}`},
		"matches: no such reference": {"/v1/matches", `{"matched":true,"bestIndex":1}`},
		"matches: no reference":      {"/v1/matches", `{"matched":true}`},
		"matches: no answer":         {"/v1/matches", `{}`},
		"traces: unknown verdict":    {"/v1/traces", `{"verdict":"maybe"}`},
		"traces: a name not sent":    {"/v1/traces", `{"verdict":"matched","name":"` + stray + `"}`},
		"traces: a lead not sent":    {"/v1/traces", `{"verdict":"lead","unconfirmedName":"` + stray + `"}`},
		"traces: not JSON":           {"/v1/traces", ``},
	} {
		h := newTraceHarness(t)
		a := newShot(1, toward(0.9))
		h.sealed(a, "local", label)
		h.tr.shows = a.picture
		h.api.answer = func(r got) reply {
			if r.path == bad.path {
				return reply{body: []byte(bad.body)}
			}
			return h.tr.answer(r)
		}
		m := h.expect(exitTryLater, "unexpected_response", h.suspect)
		if m["verdict"] != nil {
			t.Errorf("%s: %v", what, m)
		}
		h.noSecrets("")
	}
}

func TestTraceRetriesOnlyAsPublished(t *testing.T) {
	h := newTraceHarness(t)
	a := newShot(1, toward(0.9))
	name, _ := h.sealed(a, "local", label)
	h.tr.shows, h.tr.matched = a.picture, name
	limited := true
	h.api.answer = func(r got) reply {
		if r.path == "/v1/matches" && limited {
			limited = false
			return reply{status: 429, code: "rate_limited_per_minute", headers: map[string]string{"Retry-After": "7"}}
		}
		return h.tr.answer(r)
	}
	var waits []time.Duration
	h.sleep = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	h.expect(exitOK, "", h.suspect)
	if !slices.Equal(waits, []time.Duration{7 * time.Second}) {
		t.Fatalf("waited %v", waits)
	}

	for _, c := range []struct {
		status, exit, attempts int
		code                   string
	}{
		{500, exitTryLater, 5, "internal_error"},
		{404, exitRefused, 1, "not_found"},
		{422, exitRefused, 1, "photo_size_unsupported"},
		{401, exitAuth, 1, "unauthorized"},
	} {
		before := len(h.api.requests())
		h.api.answer = func(got) reply { return reply{status: c.status, code: c.code} }
		m := h.expect(c.exit, c.code, h.suspect)
		if n := len(h.api.requests()) - before; n != c.attempts {
			t.Errorf("%s: %d attempts, want %d", c.code, n, c.attempts)
		}
		if hint := m["error"].(map[string]any)["hint"]; strings.Contains(strconv.Quote(h.stdout.String()), "Idempotency-Key") {
			t.Errorf("%s: tracing has no Idempotency-Key: %v", c.code, hint)
		}
	}
}

// GODEBUG makes net/http log what it sends and gets, which here holds the key and the names.
func TestTraceKeepsTheLogOutOfTheOutput(t *testing.T) {
	h := newTraceHarness(t)
	a := newShot(1, toward(0.9))
	name, _ := h.sealed(a, "local", "")
	h.tr.shows, h.tr.matched = a.picture, name
	h.api.before = func() { log.Print("wire dump: secret") }
	if code := h.run("trace", h.suspect); code != exitOK || strings.Contains(h.stderr.String()+h.stdout.String(), "wire dump") {
		t.Fatal(code, h.stderr.String())
	}
}

// A label is the caller's text, and may have come from elsewhere.
func TestTracePrintsALabelSafely(t *testing.T) {
	h := newTraceHarness(t)
	a := newShot(1, toward(0.9))
	name, _ := h.sealed(a, "local", hostile)
	h.tr.shows, h.tr.matched = a.picture, name
	if code := h.run("trace", h.suspect); code != exitOK {
		t.Fatal(code, h.stderr.String())
	}
	assertTerminalSafe(t, "stdout", h.stdout.String())
	if m := h.expect(exitOK, "", h.suspect); m["label"] != hostile {
		t.Fatalf("json label = %q", m["label"])
	}
}

func TestTraceHelpNamesItsExitCodes(t *testing.T) {
	h := newHarness(t, nil)
	for _, args := range [][]string{{"help", "trace"}, {"trace", "--help"}, {"help"}} {
		if code := h.run(args...); code != exitOK || !strings.Contains(h.stdout.String(), "lps trace <picture>") || !strings.Contains(h.stdout.String(), "11") || !strings.Contains(h.stdout.String(), "12") {
			t.Errorf("%v: %d %s", args, code, h.stdout.String())
		}
	}
}

// Two photos can look alike, such as two shots of one scene, so the first that matches by eye is
// not always the one the copy was made from.
func TestTraceTriesTheNextPhotoUntilAMarkMatches(t *testing.T) {
	for what, c := range map[string]struct {
		marks           []string // what each trace request reads, in turn
		onlyFirst       bool     // the picture looks like the first photo alone
		exit            int
		verdict         string
		answer          int // the trace request whose name is the answer, -1 none
		checked         float64
		matches, traces int
	}{
		"none then matched":           {marks: []string{"none", "matched"}, exit: exitOK, verdict: "matched", answer: 1, checked: 3, matches: 2, traces: 2},
		"a lead then matched":         {marks: []string{"lead", "matched"}, exit: exitOK, verdict: "matched", answer: 1, checked: 3, matches: 2, traces: 2},
		"a lead then none":            {marks: []string{"lead", "none"}, exit: 11, verdict: "lead", answer: 0, checked: 3, matches: 2, traces: 2},
		"none then a lead":            {marks: []string{"none", "lead"}, exit: 11, verdict: "lead", answer: 1, checked: 3, matches: 2, traces: 2},
		"two leads keep the first":    {marks: []string{"lead", "lead"}, exit: 11, verdict: "lead", answer: 0, checked: 3, matches: 2, traces: 2},
		"none twice":                  {marks: []string{"none", "none"}, exit: 12, verdict: "none", answer: -1, checked: 3, matches: 2, traces: 2},
		"matched at once":             {marks: []string{"matched"}, exit: exitOK, verdict: "matched", answer: 0, checked: 2, matches: 1, traces: 1},
		"a lead, nothing else alike":  {marks: []string{"lead"}, onlyFirst: true, exit: 11, verdict: "lead", answer: 0, checked: 2, matches: 2, traces: 1},
		"no mark, nothing else alike": {marks: []string{"none"}, onlyFirst: true, exit: 12, verdict: "none", answer: -1, checked: 2, matches: 2, traces: 1},
	} {
		h := newTraceHarness(t)
		a, b := newShot(1, toward(0.9)), newShot(2, toward(0.8))
		h.sealed(a, "local", label)
		h.sealed(a, "local", "Samantha")
		h.sealed(b, "local", "Kimberly")
		h.tr.shows, h.tr.marks = a.picture, c.marks
		if !c.onlyFirst {
			h.tr.also = [][]byte{b.picture}
		}
		m := h.expect(c.exit, "", h.suspect)
		matches, traces := h.sentTo("/v1/matches"), h.sentTo("/v1/traces")
		if m["verdict"] != c.verdict || m["copiesChecked"] != c.checked || len(matches) != c.matches || len(traces) != c.traces {
			t.Fatalf("%s: %v %v, %d matches and %d traces", what, m["verdict"], m["copiesChecked"], len(matches), len(traces))
		}
		if len(matches) == 2 && !slices.EqualFunc(formOf(t, matches[1])["reference"], [][]byte{b.picture}, bytes.Equal) {
			t.Errorf("%s: the second request holds other than the photo not yet tried", what)
		}
		named, _ := m["name"].(string)
		if c.verdict == "lead" {
			named, _ = m["unconfirmedName"].(string)
		}
		if c.answer < 0 {
			if m["copyId"] != nil || named != "" {
				t.Errorf("%s: none names a copy: %v", what, m)
			}
		} else {
			asked := copiesOf(t, traces[c.answer])
			key, _ := base64.StdEncoding.DecodeString(asked.Key)
			if named != asked.Names[0] || m["photoId"] != records.PhotoID(key, "local") {
				t.Errorf("%s: the answer is not request %d's: %v", what, c.answer, m)
			}
		}
		h.noSecrets(named)
		h.nothingOf("Dana", "Samantha", "Kimberly")
	}
}

func TestTraceFailsWholeWhenALaterRequestFails(t *testing.T) {
	for what, c := range map[string]struct {
		path string
		bad  reply
		exit int
		code string
	}{
		"the second match request": {"/v1/matches", reply{status: 500, code: "internal_error"}, exitTryLater, "internal_error"},
		"the second match answer":  {"/v1/matches", reply{body: []byte(`{}`)}, exitTryLater, "unexpected_response"},
		"the second trace request": {"/v1/traces", reply{status: 422, code: "unreadable_file"}, exitRefused, "unreadable_file"},
	} {
		h := newTraceHarness(t)
		a, b := newShot(1, toward(0.9)), newShot(2, toward(0.8))
		h.sealed(a, "local", label)
		h.sealed(b, "local", "Kim")
		h.tr.shows, h.tr.also, h.tr.marks = a.picture, [][]byte{b.picture}, []string{"lead"}
		seen := 0
		h.api.answer = func(r got) reply {
			if r.path == c.path {
				// Retries of the failed request count too, so it fails from the second on.
				if seen++; seen > 1 {
					return c.bad
				}
			}
			return h.tr.answer(r)
		}
		m := h.expect(c.exit, c.code, h.suspect)
		for _, field := range []string{"verdict", "unconfirmedName", "copyId", "label"} {
			if m[field] != nil {
				t.Errorf("%s: a failed trace still answers %s = %v", what, field, m[field])
			}
		}
		h.noSecrets("")
	}
}

func TestTraceNeverSendsAKeptPictureThatIsNotOne(t *testing.T) {
	for _, form := range []string{"sealed", "plain"} {
		h := newTraceHarness(t)
		bad := newShot(1, toward(0.99))
		bad.picture = []byte("<svg>not a picture</svg>")
		if form == "sealed" {
			h.sealed(bad, "local", "")
		} else {
			h.plain(bad, "local", "")
		}
		// Alone, there is nothing to compare with, so nothing is sent.
		h.expect(exitRefused, "record_unreadable", h.suspect)
		if n := len(h.api.requests()); n != 0 {
			t.Fatalf("%s: sent %d requests", form, n)
		}
		good := newShot(2, toward(0.9))
		h.sealed(good, "local", "")
		m := h.expect(12, "", h.suspect)
		if m["recordsNotOpened"] != float64(1) {
			t.Errorf("%s: %v", form, m)
		}
		h.nothingOf("not a picture")
	}
}

const (
	noLookalike = "None of the photos compared looks like this picture."
	notCompared = "None of the records could be compared with this picture."
	largerOne   = "If you have a larger or less cropped version of the picture, trace that one."
)

func looksLike(what string) string {
	return "The picture looks like " + what + ", but no copy's mark could be read."
}

// saysNone traces the picture found, as JSON and as text, and checks why each says that no copy
// was found. It gives the JSON answer.
func (h *traceHarness) saysNone(why, line string, args ...string) map[string]any {
	h.t.Helper()
	args = append(args, h.suspect)
	m := h.expect(exitNoMatch, "", args...)
	if m["verdict"] != "none" || m["reason"] != why {
		h.t.Errorf("%v with reason %v, want none with %s", m["verdict"], m["reason"], why)
	}
	h.noSecrets("")
	if code := h.run(append([]string{"trace"}, args...)...); code != exitNoMatch {
		h.t.Fatal(code, h.stderr.String())
	}
	if want := "None: no marked copy was found in this picture.\n" + line + "\n"; h.stdout.String() != want {
		h.t.Errorf("%s: stdout = %q, want %q", why, h.stdout.String(), want)
	}
	if said := h.stderr.String(); !strings.Contains(said, "can still be one of your copies") || strings.Contains(said, largerOne) != (why == "no_mark") {
		h.t.Errorf("%s: stderr = %q", why, said)
	}
	h.noSecrets("")
	return m
}

func TestTraceSaysWhyItFoundNoCopy(t *testing.T) {
	for what, c := range map[string]struct {
		score float64
		model string
		shows bool
		why   string
		paths int
	}{
		"no photo is over the floor": {score: 0.54, model: "sscd-1", shows: true, why: "no_lookalike", paths: 1},
		"no photo matches":           {score: 0.9, model: "sscd-1", why: "no_lookalike", paths: 2},
		"a photo matches, no mark":   {score: 0.9, model: "sscd-1", shows: true, why: "no_mark", paths: 3},
		"another fingerprint model":  {score: 0.9, model: "sscd-0", shows: true, why: "not_compared", paths: 1},
	} {
		h := newTraceHarness(t)
		a := newShot(1, toward(c.score))
		a.model = c.model
		_, record := h.sealed(a, "local", label)
		h.sealed(a, "local", "Sam")
		if c.shows {
			h.tr.shows = a.picture
		}
		line, photoID := noLookalike, any(nil)
		switch c.why {
		case "no_mark":
			line, photoID = looksLike("photo "+record.PhotoID), record.PhotoID
		case "not_compared":
			line = notCompared
		}
		m := h.saysNone(c.why, line)
		if m["photoId"] != photoID || m["photoName"] != nil {
			t.Errorf("%s: photoId = %v, photoName = %v", what, m["photoId"], m["photoName"])
		}
		if n := len(h.api.requests()); n != 2*c.paths {
			t.Errorf("%s: two traces sent %v", what, h.paths())
		}
	}
}

func TestTraceNamesThePhotoThatLooksLikeThePicture(t *testing.T) {
	for _, form := range [][]string{nil, {"--plain-record"}} {
		h := newTraceHarness(t)
		a := newShot(1, toward(0.9))
		_, copied := h.lpsCopy(a, append([]string{h.file("harbour.jpg", jpeg), "--for", label}, form...)...)
		h.tr.shows = a.picture
		m := h.saysNone("no_mark", looksLike("your photo harbour.jpg"))
		if m["photoName"] != "harbour.jpg" || m["photoId"] != copied["photoId"] {
			t.Errorf("%v: %v", form, m)
		}
	}

	// Without details there is no file name to give, so the photo id says which photo it is.
	stranger, _ := records.NewKey()
	for what, keep := range map[string]func(h *traceHarness, s shot) string{
		"a sealed label without details": func(h *traceHarness, s shot) string { _, r := h.sealed(s, "local", label); return r.PhotoID },
		"a plain label without details":  func(h *traceHarness, s shot) string { _, r := h.plain(s, "local", label); return r.PhotoID },
		"no label":                       func(h *traceHarness, s shot) string { _, r := h.sealed(s, "local", ""); return r.PhotoID },
		"a label sealed to another key": func(h *traceHarness, s shot) string {
			_, r := h.sealed(s, "local", "")
			l, _ := stranger.SealLabel(r.PhotoID, r.CopyID, label)
			h.store.AddLabel(l)
			return r.PhotoID
		},
	} {
		h := newTraceHarness(t)
		a := newShot(1, toward(0.9))
		id := keep(h, a)
		h.tr.shows = a.picture
		if m := h.saysNone("no_mark", looksLike("photo "+id)); m["photoId"] != id || m["photoName"] != nil {
			t.Errorf("%s: %v", what, m)
		}
	}

	// The name comes from any copy that has it, not only from the first one the store lists.
	h := newTraceHarness(t)
	a := newShot(1, toward(0.9))
	photo := h.file("harbour.jpg", jpeg)
	_, first := h.lpsCopy(a, photo, "--for", label)
	_, second := h.lpsCopy(a, photo, "--for", "Sam Roe")
	if second["copyId"].(string) < first["copyId"].(string) {
		first = second
	}
	// The first gets a label as an earlier lps wrote it, without details.
	old, err := h.key.SealLabel(first["photoId"].(string), first["copyId"].(string), label)
	if err != nil {
		t.Fatal(err)
	}
	writeLabel(t, h.labelPath(first), old)
	h.tr.shows = a.picture
	h.saysNone("no_mark", looksLike("your photo harbour.jpg"))
}

func TestTraceNoneNamesNoCopyAndNoPerson(t *testing.T) {
	for why, c := range map[string]struct {
		model string
		shows bool
	}{"no_mark": {"sscd-1", true}, "no_lookalike": {"sscd-1", false}, "not_compared": {"sscd-0", true}} {
		h := newTraceHarness(t)
		a := newShot(1, toward(0.9))
		a.model = c.model
		photo := h.file("harbour.jpg", jpeg)
		never := []string{"Dana", "Sam Roe", "For:", "Made:", "Signed copy"}
		for _, args := range [][]string{{photo, "--for", "Sam Roe", "--plain-record"}, {photo, "--for", label}} {
			_, copied := h.lpsCopy(a, args...)
			never = append(never, copied["copyId"].(string), copied["output"].(string))
		}
		if c.shows {
			h.tr.shows = a.picture
		}
		m := h.expect(exitNoMatch, "", h.suspect)
		if m["reason"] != why {
			t.Errorf("reason = %v, want %s", m["reason"], why)
		}
		for _, field := range []string{"label", "copyId", "name", "unconfirmedName", "madeAt", "copyPath", "copyPathFound"} {
			if v, there := m[field]; there {
				t.Errorf("%s: none has %s = %v", why, field, v)
			}
		}
		said := h.stdout.String()
		h.run("trace", h.suspect)
		said += h.stdout.String() + h.stderr.String()
		for _, word := range never {
			if strings.Contains(said, word) {
				t.Errorf("%s: a none says %q:\n%s", why, word, said)
			}
		}
		h.noSecrets("")
	}
}

func TestTraceNamesTheFirstPhotoThatLookedLikeThePicture(t *testing.T) {
	h := newTraceHarness(t)
	a, b := newShot(1, toward(0.8)), newShot(2, toward(0.9))
	_, first := h.sealed(a, "local", label)
	name, second := h.sealed(b, "local", "Kim")
	// /v1/matches picks a before b, although b's fingerprint scores higher.
	h.tr.shows, h.tr.also = a.picture, [][]byte{b.picture}
	m := h.saysNone("no_mark", looksLike("photo "+first.PhotoID))
	if m["photoId"] != first.PhotoID || m["copiesChecked"] != 2.0 {
		t.Errorf("%v", m)
	}

	// A mark in the second is the answer, and a match or a lead has no reason.
	for _, c := range []struct {
		marks []string
		exit  int
		field string
	}{
		{[]string{"none", "matched"}, exitOK, "name"},
		{[]string{"none", "lead"}, exitLead, "unconfirmedName"},
	} {
		h.tr.marks, h.tr.asked = c.marks, 0
		m := h.expect(c.exit, "", h.suspect)
		if reason, there := m["reason"]; there || m["photoId"] != second.PhotoID || m[c.field] != name {
			t.Errorf("%v: reason %v, %v", c.marks, reason, m)
		}
		h.tr.asked = 0
		if code := h.run("trace", h.suspect); code != c.exit || strings.Contains(h.stdout.String(), "looks like") || strings.Contains(h.stderr.String(), largerOne) {
			t.Errorf("%v: %d %s%s", c.marks, code, h.stdout.String(), h.stderr.String())
		}
	}
}

func TestTraceDidCompareWhenOnlySomeRecordsAreSkipped(t *testing.T) {
	// The store lists photos by photo id, so the one skipped comes before and then after.
	for _, skippedFirst := range []bool{true, false} {
		h := newTraceHarness(t)
		compared, old := newShot(1, toward(0.2)), newShot(2, toward(0.9))
		old.model = "sscd-0"
		for (records.PhotoID(old.key, "local") < records.PhotoID(compared.key, "local")) != skippedFirst {
			old.key = photoKey()
		}
		h.sealed(compared, "local", "")
		h.sealed(old, "local", "")
		h.saysNone("no_lookalike", noLookalike)
	}
}

func TestTraceRemoteNamesASavedPhotoByItsID(t *testing.T) {
	h := newSavedHarness(t)
	a := newShot(1, toward(0.9))
	_, record := h.put(a)
	h.tr.shows = a.picture
	m := h.saysNone("no_mark", looksLike("photo "+record.PhotoID), "--remote")
	if m["photoId"] != record.PhotoID || m["photoName"] != nil {
		t.Errorf("%v", m)
	}
}

func TestTraceNonePrintsAFileNameSafely(t *testing.T) {
	name := "har" + hostile + "bour.jpg"
	for _, form := range [][]string{nil, {"--plain-record"}} {
		h := newTraceHarness(t)
		a := newShot(1, toward(0.9))
		h.lpsCopy(a, append([]string{h.file(name, jpeg), "--for", label}, form...)...)
		h.tr.shows = a.picture
		m := h.saysNone("no_mark", looksLike("your photo har]52;c;ZXZpbA==[2JXbour.jpg"))
		if m["photoName"] != name {
			t.Errorf("%v: photoName = %q", form, m["photoName"])
		}
		assertTerminalSafe(t, "trace stdout", h.stdout.String())
		assertTerminalSafe(t, "trace stderr", h.stderr.String())
	}
}

// reported traces a picture with --report, wants that exit code, and gives what the file holds.
func (h *traceHarness) reported(exit int, picture string) string {
	h.t.Helper()
	path := filepath.Join(h.t.TempDir(), "result.txt")
	if code := h.run("trace", picture, "--report", path); code != exit {
		h.t.Fatalf("trace --report: exit %d, want %d\n%s%s", code, exit, h.stdout.String(), h.stderr.String())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		h.t.Fatal(err)
	}
	return string(data)
}

const (
	matchCaveat = "This says which copy the picture came from, not who shared it, and it is not proof.\n"
	leadCaveat  = "Only the public mark was read, which anyone can forge. It is not confirmed, and it is not evidence against anyone.\n"
)

func TestTraceReportSaysWhatTheScreenSays(t *testing.T) {
	for _, what := range []string{"matched", "lead", "none", "none beside records it could not compare"} {
		h := newTraceHarness(t)
		a := newShot(1, toward(0.9))
		trace, copied := h.lpsCopy(a, h.file("harbour.jpg", jpeg), "--for", label)
		h.tr.shows = a.picture
		about := fmt.Sprintf(": copy %s of photo %s\nFor: %s\nPhoto: harbour.jpg\nMade: 2026-12-15\nSigned copy: %s\n",
			copied["copyId"], copied["photoId"], label, filepath.Base(copied["output"].(string)))
		exit, answer, more := exitOK, "Matched"+about+matchCaveat, ""
		switch what {
		case "matched":
			h.tr.matched = trace.Name
		case "lead":
			h.tr.lead = trace.Name
			exit, answer = exitLead, "Lead, unconfirmed"+about+leadCaveat
		default:
			exit, answer = exitNoMatch, "None: no marked copy was found in this picture.\n"+looksLike("your photo harbour.jpg")+
				"\nThe picture can still be one of your copies, because a mark can be lost.\n"+largerOne+"\n"
		}
		if what == "none beside records it could not compare" {
			old := newShot(2, toward(0.9))
			old.model = "sscd-0"
			h.sealed(old, "local", "")
			stranger, _ := records.NewKey()
			h.keepSealed(stranger, h.trace(newShot(3, toward(0.9)), "local"), "local", "")
			more = "Skipped 1 record made with another fingerprint model.\n1 record could not be opened, so not compared.\n"
		}
		h.now = time.Date(2026, 12, 27, 6, 15, 59, 0, time.FixedZone("two hours ahead", 2*60*60))
		want := "Lens Proof Sign trace result\nReport made 2026-12-27 04:15 UTC\n\n" + answer +
			fmt.Sprintf("\nPicture traced: found.jpg\nSHA-256: %x\nCopies checked: 1.\n", sha256.Sum256(found)) + more
		if got := h.reported(exit, h.suspect); got != want {
			t.Errorf("%s: report =\n%s\nwant\n%s", what, got, want)
		}
	}
}

func TestTraceReportNamesFilesAndNeverWhereTheyAre(t *testing.T) {
	keyShaped := "lps_live_" + strings.Repeat("a", 16) + "_" + strings.Repeat("b", 43)
	lpsCopied := func(form ...string) func(h *traceHarness, s shot) string {
		return func(h *traceHarness, s shot) string {
			trace, copied := h.lpsCopy(s, append([]string{h.file("harbour.jpg", jpeg), "--for", label}, form...)...)
			// The screen then says that the copy is not there, which only this computer needs to know.
			if err := os.Remove(copied["output"].(string)); err != nil {
				h.t.Fatal(err)
			}
			return trace.Name
		}
	}
	for what, c := range map[string]struct {
		keep func(h *traceHarness, s shot) string
		says string // on the screen
	}{
		"a sealed copy":       {lpsCopied(), "(not there now)"},
		"a plain-record copy": {lpsCopied("--plain-record"), "(not there now)"},
		"a copy with no label": {func(h *traceHarness, s shot) string {
			name, _ := h.sealed(s, "local", "")
			return name
		}, "Name: "},
		"a label that holds an API key": {func(h *traceHarness, s shot) string {
			name, _ := h.sealed(s, "local", keyShaped)
			return name
		}, "For: [redacted]"},
	} {
		h := newTraceHarness(t)
		a := newShot(1, toward(0.9))
		h.tr.shows, h.tr.matched = a.picture, c.keep(h, a)
		report := h.reported(exitOK, h.suspect)
		if !strings.Contains(h.stdout.String(), c.says) {
			t.Fatalf("%s: the screen does not say %q:\n%s", what, c.says, h.stdout.String())
		}
		never := append([]string{"/", "Name:", "not there now", filepath.Base(h.vars["LPS_RECORDS_KEY"]), h.api.srv.URL, "127.0.0.1", stubAuth, keyShaped}, h.names...)
		for _, word := range append(never, h.keys...) {
			if strings.Contains(report, word) {
				t.Errorf("%s: the report holds %q:\n%s", what, word, report)
			}
		}
		if labelled := what != "a copy with no label"; !strings.Contains(report, "Matched: copy ") || strings.Contains(report, "For: ") != labelled {
			t.Errorf("%s: report =\n%s", what, report)
		}
	}
}

func TestTraceReportIsRefusedBeforeAnythingIsSent(t *testing.T) {
	h := newTraceHarness(t)
	a := newShot(1, toward(0.9))
	name, _ := h.sealed(a, "local", label)
	h.tr.shows, h.tr.matched = a.picture, name
	old := h.file("old.txt", []byte("keep me"))
	link := filepath.Join(h.dir, "link.jpg")
	if err := os.Symlink(h.suspect, link); err != nil {
		t.Fatal(err)
	}
	t.Chdir(h.dir)
	for what, c := range map[string]struct {
		picture, report, code string
		force                 bool
	}{
		"a file that is there":               {h.suspect, old, "output_exists", false},
		"a folder that is not there":         {h.suspect, filepath.Join(h.dir, "no", "result.txt"), "output_unwritable", true},
		"a folder":                           {h.suspect, h.dir, "output_unwritable", false},
		"a folder, with --force":             {h.suspect, h.dir, "output_unwritable", true},
		"the picture":                        {h.suspect, h.suspect, "output_is_input", true},
		"the picture by a relative path":     {h.suspect, "found.jpg", "output_is_input", true},
		"a symlink to the picture":           {h.suspect, link, "output_is_input", true},
		"what a symlinked picture points to": {link, h.suspect, "output_is_input", true},
	} {
		args := []string{c.picture, "--report", c.report}
		if c.force {
			args = append(args, "--force")
		}
		m := h.expect(exitRefused, c.code, args...)
		if e, _ := m["error"].(map[string]any); !strings.Contains(fmt.Sprint(e["hint"]), "--report") {
			t.Errorf("%s: %v", what, e)
		}
		if n := len(h.api.requests()); n != 0 {
			t.Fatalf("%s: sent %v", what, h.paths())
		}
		for path, want := range map[string]string{old: "keep me", h.suspect: string(found)} {
			if data, _ := os.ReadFile(path); string(data) != want {
				t.Errorf("%s: %s now holds %q", what, filepath.Base(path), data)
			}
		}
		if left, _ := filepath.Glob(filepath.Join(h.dir, ".lps-*")); len(left) != 0 {
			t.Errorf("%s: left %v", what, left)
		}
	}

	h.expect(exitOK, "", h.suspect, "--report", old, "--force")
	if data, _ := os.ReadFile(old); !strings.HasPrefix(string(data), "Lens Proof Sign trace result\n") {
		t.Errorf("--force left %q", data)
	}
}

func TestTraceThatFailsLeavesNoReport(t *testing.T) {
	for _, failing := range []string{"/v1/fingerprints", "/v1/matches", "/v1/traces"} {
		h := newTraceHarness(t)
		a := newShot(1, toward(0.9))
		name, _ := h.sealed(a, "local", label)
		h.tr.shows, h.tr.matched = a.picture, name
		h.api.answer = func(r got) reply {
			if r.path == failing {
				return reply{status: 400, code: "invalid_form"}
			}
			return h.tr.answer(r)
		}
		dir := t.TempDir()
		old := filepath.Join(dir, "old.txt")
		if err := os.WriteFile(old, []byte("keep me"), 0o644); err != nil {
			t.Fatal(err)
		}
		h.expect(exitRefused, "invalid_form", h.suspect, "--report", filepath.Join(dir, "new.txt"))
		h.expect(exitRefused, "invalid_form", h.suspect, "--report", old, "--force")
		var left []string
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			left = append(left, e.Name())
		}
		if data, _ := os.ReadFile(old); !slices.Equal(left, []string{"old.txt"}) || string(data) != "keep me" {
			t.Errorf("%s: left %v, old.txt holds %q", failing, left, data)
		}
	}
}

// A trace is free, so a report that could not be written is worth another run.
func TestTraceReportThatCannotBeWrittenSaysToRunItAgain(t *testing.T) {
	h := newTraceHarness(t)
	a := newShot(1, toward(0.9))
	name, _ := h.sealed(a, "local", label)
	h.tr.shows, h.tr.matched = a.picture, name
	path := filepath.Join(h.dir, "result.txt")
	h.api.before = func() { os.WriteFile(path, []byte("came since"), 0o644) }
	m := h.expect(exitInternal, "output_write_failed", h.suspect, "--report", path)
	if e, _ := m["error"].(map[string]any); !strings.Contains(fmt.Sprint(e["hint"]), "not billed, so it is safe to run the same command again") {
		t.Errorf("%v", e)
	}
	if data, _ := os.ReadFile(path); string(data) != "came since" {
		t.Errorf("the file that appeared now holds %q", data)
	}
	if left, _ := filepath.Glob(filepath.Join(h.dir, ".lps-*")); len(left) != 0 {
		t.Errorf("left %v", left)
	}
}

func TestTraceReportChangesNothingElse(t *testing.T) {
	for what, exit := range map[string]int{"matched": exitOK, "lead": exitLead, "none": exitNoMatch} {
		h := newTraceHarness(t)
		a := newShot(1, toward(0.9))
		name, _ := h.sealed(a, "local", label)
		h.tr.shows = a.picture
		switch what {
		case "matched":
			h.tr.matched = name
		case "lead":
			h.tr.lead = name
		}
		path := filepath.Join(h.dir, what+".txt")

		if code := h.run("trace", h.suspect); code != exit {
			t.Fatal(what, code, h.stderr.String())
		}
		out, said := h.stdout.String(), h.stderr.String()
		// --force with no --report is taken and does nothing, as in lps validate.
		if code := h.run("trace", h.suspect, "--force"); code != exit || h.stdout.String() != out || h.stderr.String() != said {
			t.Errorf("%s with --force: %d %q %q", what, code, h.stdout.String(), h.stderr.String())
		}
		if code := h.run("trace", h.suspect, "--report", path); code != exit || h.stdout.String() != out || h.stderr.String() != said+"Wrote the report to "+path+".\n" {
			t.Errorf("%s with --report: %d %q %q", what, code, h.stdout.String(), h.stderr.String())
		}

		plain := h.expect(exit, "", h.suspect)
		m := h.expect(exit, "", h.suspect, "--report", path, "--force")
		if m["reportPath"] != path {
			t.Errorf("%s: reportPath = %v", what, m["reportPath"])
		}
		delete(m, "reportPath")
		if !reflect.DeepEqual(m, plain) {
			t.Errorf("%s: --report changed the answer: %v, was %v", what, m, plain)
		}
	}
}

// The picture's name and the label are text from elsewhere, and the report is handed on.
func TestTraceReportKeepsEveryValueOnItsLine(t *testing.T) {
	h := newTraceHarness(t)
	a := newShot(1, toward(0.9))
	forged := "\nMatched: Eve\u2028For: Eve\u2029"
	trace, copied := h.lpsCopy(a, h.file("har"+hostile+"\nbour.jpg", jpeg), "--for", "Dana"+hostile+forged)
	h.tr.shows, h.tr.matched = a.picture, trace.Name
	report := h.reported(exitOK, h.file("fo\r\nund"+hostile+"\u2028For: Eve.jpg", found))

	const left = "]52;c;ZXZpbA==[2JX" // what is left of hostile
	want := "Lens Proof Sign trace result\nReport made " + h.now.UTC().Format("2006-01-02 15:04") + " UTC\n\n" +
		fmt.Sprintf("Matched: copy %s of photo %s\n", copied["copyId"], copied["photoId"]) +
		"For: Dana" + left + " Matched: Eve For: Eve \n" +
		"Photo: har" + left + " bour.jpg\n" +
		"Made: 2026-12-15\n" +
		"Signed copy: 2026-12-15_har" + left + " bour-copy-" + copied["copyId"].(string)[:8] + ".jpg\n" +
		matchCaveat +
		"\nPicture traced: fo  und" + left + " For: Eve.jpg\n" +
		fmt.Sprintf("SHA-256: %x\nCopies checked: 1.\n", sha256.Sum256(found))
	if report != want {
		t.Errorf("report =\n%q\nwant\n%q", report, want)
	}
}
