package cli

// Ways lps copy can hurt a user:
//   - A copy goes out whose record was not kept, so a leak of it can never be traced.
//   - The label, which names a person, leaves the computer.
//   - A rerun is billed again: after a lost answer, or after the copy was already made.
//   - Two copies of one photo get two photo keys, or a photo key is sent for another photo.
//   - It sends the photo and then finds it cannot keep the record or write the copy.
//   - It keeps a record unsealed without being asked, or without saying so.
//   - It prints the photo key or a copy's name, or puts the label in the copy's file name.
//   - It writes over a file, or writes something that is not the copy.
//   - It keeps a wrong photo name, time or path for a copy, such as a path the copy is not at,
//     or keeps them readable in a sealed records folder.
//   - A record from someone else lies under a photo's id with another key, or with none, and lps
//     sends that key with the photo, or bills a copy whose record it then cannot keep.

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	hexenc "encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"mime/multipart"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lensproof/lps-cli/internal/records"
)

const label = "Dana at Example Weekly"

func photoKey() []byte {
	b := make([]byte, 32)
	rand.Read(b)
	return b
}

func copyTrace(key []byte) records.Trace {
	name := photoKey()
	return records.Trace{Version: 1, PhotoID: records.PhotoID(key, "org_01TEST"), Key: base64.StdEncoding.EncodeToString(key), Name: hexenc.EncodeToString(name),
		Picture: base64.StdEncoding.EncodeToString(jpeg), FingerprintModel: "sscd-1", Fingerprint: json.RawMessage(`[0.5,0.25]`)}
}

func copyReply(t *testing.T, trace records.Trace, record *records.Record, copied []byte) reply {
	t.Helper()
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	part := func(name string, data []byte) {
		p, err := w.CreatePart(textproto.MIMEHeader{"Content-Disposition": {`form-data; name="` + name + `"; filename="` + name + `"`}})
		if err != nil {
			t.Fatal(err)
		}
		p.Write(data)
	}
	data, _ := json.Marshal(trace)
	part("trace", data)
	if record != nil {
		data, _ := json.Marshal(record)
		part("record", data)
	}
	if copied != nil {
		part("copy", copied)
	}
	w.Close()
	return reply{body: body.Bytes(), headers: map[string]string{"Content-Type": w.FormDataContentType()}}
}

type copyHarness struct {
	*harness
	api   *fakeAPI
	key   *records.Key
	photo string
	store records.Store
}

func newCopyHarness(t *testing.T, replies ...reply) *copyHarness {
	api := newAPI(t, replies...)
	h := &copyHarness{harness: newHarness(t, api), api: api}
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
	h.photo = h.file("cat.jpg", jpeg)
	return h
}

func (h *copyHarness) expect(exit int, code string, args ...string) map[string]any {
	h.t.Helper()
	got := h.run(append([]string{"copy", "--json"}, args...)...)
	m := h.json()
	if got != exit || errCode(m) != code {
		h.t.Fatalf("copy %v: exit %d %q, want %d %q\n%s", args, got, errCode(m), exit, code, h.stdout.String())
	}
	return m
}

func (h *copyHarness) entries() []records.Entry {
	h.t.Helper()
	entries, err := h.store.List()
	if err != nil {
		h.t.Fatal(err)
	}
	return entries
}

func (h *copyHarness) outputs() []string {
	found, _ := filepath.Glob(filepath.Join(h.dir, "*-copy-*"))
	return found
}

func (h *copyHarness) noSecrets(trace records.Trace, text ...string) {
	h.t.Helper()
	for _, out := range append(text, h.stdout.String(), h.stderr.String()) {
		if strings.Contains(out, trace.Key) || strings.Contains(out, trace.Name) {
			h.t.Fatalf("the photo key or the copy's name was printed:\n%s", out)
		}
	}
}

func TestCopyKeepsTheRecordAndNeverSendsTheLabel(t *testing.T) {
	key := photoKey()
	first, second := copyTrace(key), copyTrace(key)
	h := newCopyHarness(t, copyReply(t, first, nil, signedJPEG), copyReply(t, second, nil, signedJPEG))
	m := h.expect(exitOK, "", h.photo, "--for", label)
	out, _ := m["output"].(string)
	want := filepath.Join(h.dir, "2026-12-15_cat-copy-"+m["copyId"].(string)[:8]+".jpg")
	if out != want {
		t.Fatalf("output %q, want %q", out, want)
	}
	if data, _ := os.ReadFile(out); !bytes.Equal(data, signedJPEG) {
		t.Fatalf("copy = %q", data)
	}
	h.noSecrets(first)
	entries := h.entries()
	if len(entries) != 1 || !entries[0].Sealed || entries[0].Label == nil {
		t.Fatalf("entries = %+v", entries)
	}
	if got, err := h.key.OpenLabel(*entries[0].Label); err != nil || got != label {
		t.Fatal(got, err)
	}
	opened, err := h.key.OpenTrace(entries[0].Photo, entries[0].Record)
	if err != nil || opened.Name != first.Name || opened.Key != first.Key || entries[0].Photo.OrgID != "local" {
		t.Fatal(err, "the kept record is not the answer's")
	}

	h.expect(exitOK, "", h.photo, "--for", "Sam")
	got := h.api.requests()
	if len(got) != 2 || got[0].path != "/v1/copies" || got[0].header.Get("X-Lens-Photo-Key") != "" || got[1].header.Get("X-Lens-Photo-Key") != first.Key {
		t.Fatalf("photo key headers are wrong: %q, %q", got[0].header.Get("X-Lens-Photo-Key"), got[1].header.Get("X-Lens-Photo-Key"))
	}
	if got[0].header.Get("Idempotency-Key") == got[1].header.Get("Idempotency-Key") || !bytes.Equal(got[0].body, jpeg) || got[0].header.Get("Content-Type") != "image/jpeg" {
		t.Fatal("two labels are two requests, each the photo")
	}
	for _, r := range got {
		var all strings.Builder
		r.header.Write(&all)
		if strings.Contains(all.String()+string(r.body)+r.path, "Dana") || strings.Contains(all.String()+string(r.body), "Sam") {
			t.Fatal("the label was sent")
		}
	}
	entries = h.entries()
	if len(entries) != 2 || entries[0].PhotoID != entries[1].PhotoID || len(h.outputs()) != 2 {
		t.Fatalf("want two copies of one photo: %+v", entries)
	}
}

func TestCopyNeverMakesASecondBilledCopyUnasked(t *testing.T) {
	key := photoKey()
	h := newCopyHarness(t, copyReply(t, copyTrace(key), nil, signedJPEG), copyReply(t, copyTrace(key), nil, signedJPEG), copyReply(t, copyTrace(key), nil, signedJPEG))
	h.expect(exitOK, "", h.photo, "--for", label)
	h.expect(exitNeedsNewKey, "copy_exists", h.photo, "--for", label)
	os.RemoveAll(h.state)
	h.now = h.now.Add(40 * 24 * 3600e9)
	h.expect(exitNeedsNewKey, "copy_exists", h.photo, "--for", label)
	h.expect(exitNeedsNewKey, "copy_exists", h.photo, "--for", label, "--ai-source", "trained_algorithmic_media")
	if n := len(h.api.requests()); n != 1 {
		t.Fatalf("sent %d requests", n)
	}
	h.expect(exitOK, "", h.photo, "--for", label, "--new-copy")
	os.RemoveAll(h.store.Dir)
	h.expect(exitNeedsNewKey, "copy_exists", h.photo, "--for", label)
	h.expect(exitOK, "", h.photo, "--for", label, "--new-copy")
	got := h.api.requests()
	if len(got) != 3 || got[1].header.Get("Idempotency-Key") == got[2].header.Get("Idempotency-Key") {
		t.Fatal("--new-copy makes a new copy each time")
	}
}

// The copy that a label names can be one that was billed and never written. Its owner has no file
// to use, and needs to know where it was to go and how to get it.
func TestCopyExistsSaysWhatToDoWhenTheFileWasNeverWritten(t *testing.T) {
	// A replayed key gets the same answer again.
	made := copyReply(t, copyTrace(photoKey()), nil, signedJPEG)
	h := newCopyHarness(t, made, answered(map[string]string{"status": "approved"}), made)
	out := filepath.Join(h.dir, "for-dana.jpg")
	// The name is taken while the answer is on its way.
	h.api.before = func() { os.WriteFile(out, nil, 0o600) }
	h.expect(exitInternal, "output_write_failed", h.photo, "--for", label, "-o", out)
	os.Remove(out)
	// Another command for the same person, so not a rerun of the one that was billed.
	other := []string{h.photo, "--for", label, "--ai-source", "trained_algorithmic_media"}
	_, hint := failureOf(h.expect(exitNeedsNewKey, "copy_exists", other...))
	for _, want := range []string{out, "never written", "again, without --new-copy", "add --new-copy", "billed"} {
		if !strings.Contains(hint, want) {
			t.Errorf("the hint lacks %q: %s", want, hint)
		}
	}
	// What it says works: the command that made the copy writes it, with the same key.
	m := h.expect(exitOK, "", h.photo, "--for", label, "-o", out)
	if got := h.api.requests(); got[0].header.Get("Idempotency-Key") != got[2].header.Get("Idempotency-Key") {
		t.Error("the rerun was a new, billed request")
	}
	// A label without a path, as an import or an earlier lps keeps it, names none.
	old, err := h.key.SealLabel(m["photoId"].(string), m["copyId"].(string), label)
	if err != nil {
		t.Fatal(err)
	}
	writeLabel(t, filepath.Join(h.store.Dir, m["photoId"].(string), m["copyId"].(string)+".label"), old)
	_, hint = failureOf(h.expect(exitNeedsNewKey, "copy_exists", other...))
	if strings.Contains(hint, "write") || !strings.Contains(hint, "--new-copy") || !strings.Contains(hint, "billed") {
		t.Errorf("hint %q", hint)
	}
}

func TestCopyRerunAfterALostAnswerSendsTheSameKeys(t *testing.T) {
	key := photoKey()
	trace := copyTrace(key)
	h := newCopyHarness(t, append(lostAnswer(), copyReply(t, trace, nil, signedJPEG))...)
	m := h.expect(exitTryLater, "network_error", h.photo, "--for", label)
	if strings.Contains(h.stdout.String(), "--new-copy") || len(h.outputs()) != 0 || len(h.entries()) != 0 {
		t.Fatalf("a lost answer left something: %v", m)
	}
	before := h.api.requests()
	h.vars["LPS_API_ORIGIN"] = h.api.srv.URL
	h.expect(exitOK, "", h.photo, "--for", label)
	after := h.api.requests()
	if after[len(after)-1].header.Get("Idempotency-Key") != before[0].header.Get("Idempotency-Key") {
		t.Fatal("the rerun minted a new key")
	}
}

func TestCopyCountsAnUnusableAnswerAsBilled(t *testing.T) {
	h := newCopyHarness(t, reply{body: signedJPEG}, reply{body: []byte(`{"status":"trial"}`)})
	h.expect(exitTryLater, "unexpected_response", h.photo, "--for", label)
	h.expect(exitNeedsNewKey, "needs_new_key", h.photo, "--for", label)
	if got := h.api.requests(); len(got) != 2 || got[1].path != "/v1/usage" {
		t.Fatalf("the photo was sent again: %d requests", len(got))
	}
	if !strings.Contains(h.stdout.String(), "--new-copy") {
		t.Fatal("the way on is --new-copy:", h.stdout.String())
	}
}

// The docs refuse a bad photo key before admission, so the next run has nothing to ask about.
func TestCopyRefusedForItsPhotoKeyIsNotASend(t *testing.T) {
	h := newCopyHarness(t, reply{status: 400, code: "invalid_photo_key"}, copyReply(t, copyTrace(photoKey()), nil, signedJPEG))
	h.expect(exitRefused, "invalid_photo_key", h.photo, "--for", label)
	h.pass(25 * time.Hour)
	h.expect(exitOK, "", h.photo, "--for", label)
}

// A 503 on /v1/copies counts when the photo is what broke the service, and lps cannot tell.
func TestCopyUnavailableServiceMayHaveBeenBilled(t *testing.T) {
	for name, tc := range map[string]struct {
		exit int
		args []string
	}{
		"a starter is not retried": {exitNeedsNewKey, nil},
		"no time is left to retry": {exitTryLater, []string{"--timeout", "1900ms"}}, // the wait is 2s
	} {
		t.Run(name, func(t *testing.T) {
			h := newCopyHarness(t)
			answers := []reply{{status: 503, code: "service_unavailable"}, copyReply(t, copyTrace(photoKey()), nil, signedJPEG)}
			h.api.answer = func(r got) reply {
				if r.path == "/v1/usage" {
					return reply{body: []byte(`{"status":"trial"}`)}
				}
				next := answers[0]
				answers = answers[1:]
				return next
			}
			h.expect(tc.exit, "service_unavailable", append([]string{h.photo, "--for", label}, tc.args...)...)
			h.pass(25 * time.Hour)
			h.expect(exitNeedsNewKey, "needs_new_key", h.photo, "--for", label)
			if n := sends(h.api, 0); n != 1 {
				t.Fatalf("sent the photo %d times", n)
			}
		})
	}
}

func TestCopyIsNamedFromAnyFolder(t *testing.T) {
	h := newCopyHarness(t, copyReply(t, copyTrace(photoKey()), nil, signedJPEG))
	t.Chdir(h.dir)
	made := h.expect(exitOK, "", filepath.Base(h.photo), "--for", label)
	os.RemoveAll(h.store.Dir) // without the record, the journal is what names the copy
	t.Chdir(t.TempDir())
	again := h.expect(exitNeedsNewKey, "copy_exists", h.photo, "--for", label)
	want := filepath.Join(h.dir, filepath.Base(made["output"].(string)))
	if message, _ := failureOf(again); !strings.Contains(message, want) {
		t.Fatalf("message = %q, want it to name %q", message, want)
	}
}

func TestCopyNewCopyAfterALostAnswerSaysToDropTheFlag(t *testing.T) {
	h := newCopyHarness(t, lostAnswer()...)
	h.expect(exitTryLater, "network_error", h.photo, "--for", label, "--new-copy")
	if !strings.Contains(h.stdout.String(), "without --new-copy") {
		t.Fatal("running it unchanged would bill again:", h.stdout.String())
	}
}

func TestCopyRefusesATamperedCopyPart(t *testing.T) {
	key := photoKey()
	first, second, third := copyTrace(key), copyTrace(key), copyTrace(key)
	h := newCopyHarness(t)
	sealedFirst, _ := h.key.Seal("org_01TEST", first, true)
	tampered, _ := h.key.Seal("org_01TEST", second, false)
	stray, _ := h.key.Seal("org_01TEST", third, false)
	tampered.Copy = stray.Copy
	h.api.replies = []reply{copyReply(t, first, &sealedFirst, signedJPEG), copyReply(t, second, &tampered, signedJPEG)}
	h.expect(exitOK, "", h.photo, "--for", label)
	h.expect(exitOK, "", h.photo, "--for", "Sam")
	for _, e := range h.entries() {
		if _, err := h.key.OpenTrace(e.Photo, e.Record); err != nil {
			t.Fatal("a copy part that names no copy was kept:", err)
		}
	}
}

func TestCopyWritesNoCopyWithoutItsRecord(t *testing.T) {
	trace := copyTrace(photoKey())
	approved := reply{body: []byte(`{"status":"approved"}`)}
	h := newCopyHarness(t, copyReply(t, trace, nil, signedJPEG), approved, copyReply(t, trace, nil, signedJPEG))
	blocked := filepath.Join(h.store.Dir, records.PhotoID(mustKey(t, trace), "local"))
	os.MkdirAll(h.store.Dir, 0o700)
	os.WriteFile(blocked, nil, 0o600)
	h.expect(exitInternal, "record_write_failed", h.photo, "--for", label)
	if len(h.outputs()) != 0 {
		t.Fatal("a copy was written without its record")
	}
	h.noSecrets(trace)
	os.Remove(blocked)
	h.expect(exitOK, "", h.photo, "--for", label)
	got := h.api.requests()
	if got[0].header.Get("Idempotency-Key") != got[2].header.Get("Idempotency-Key") {
		t.Fatal("the rerun minted a new key")
	}
}

func mustKey(t *testing.T, trace records.Trace) []byte {
	b, err := base64.StdEncoding.DecodeString(trace.Key)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestCopyKeepsAPlainRecordOnlyWhenAsked(t *testing.T) {
	key := photoKey()
	first, second := copyTrace(key), copyTrace(key)
	h := newCopyHarness(t, copyReply(t, first, nil, signedJPEG), copyReply(t, second, nil, signedJPEG))
	delete(h.vars, "LPS_RECORDS_KEY")
	h.expect(exitUsage, "no_records_key", h.photo, "--for", label)
	if len(h.api.requests()) != 0 {
		t.Fatal("sent before it could keep the record")
	}
	m := h.expect(exitOK, "", h.photo, "--for", label, "--plain-record")
	if !strings.Contains(h.stdout.String(), "unsealed") || m["record"] != "plain" {
		t.Fatalf("it did not say the record is unsealed: %s", h.stdout.String())
	}
	for _, kept := range []string{"record", "label", "file name", "path", "time"} {
		if !strings.Contains(h.stdout.String(), kept) {
			t.Errorf("it did not say that the %s is unsealed", kept)
		}
	}
	h.noSecrets(first)
	entries := h.entries()
	if len(entries) != 1 || entries[0].Sealed || entries[0].PlainLabel != label {
		t.Fatalf("entries = %+v", entries)
	}
	h.expect(exitNeedsNewKey, "copy_exists", h.photo, "--for", label, "--plain-record")
	h.expect(exitOK, "", h.photo, "--for", "Sam", "--plain-record")
	if got := h.api.requests(); got[1].header.Get("X-Lens-Photo-Key") != first.Key {
		t.Fatal("the second copy did not take the photo's key")
	}
}

func TestCopyKeepsTheAPIsRecordWhenItIsForThisKey(t *testing.T) {
	key := photoKey()
	first, second := copyTrace(key), copyTrace(key)
	h := newCopyHarness(t)
	sealedFirst, err := h.key.Seal("org_01TEST", first, true)
	if err != nil {
		t.Fatal(err)
	}
	sealedSecond, err := h.key.Seal("org_01TEST", second, false)
	if err != nil {
		t.Fatal(err)
	}
	h.api.replies = []reply{copyReply(t, first, &sealedFirst, signedJPEG), copyReply(t, second, &sealedSecond, signedJPEG)}
	m := h.expect(exitOK, "", h.photo, "--for", label)
	if m["record"] != "sealed" || h.entries()[0].Photo.Index != sealedFirst.Index {
		t.Fatalf("the API's record was not kept: %v", m)
	}
	h.expect(exitOK, "", h.photo, "--for", "Sam")
	for _, e := range h.entries() {
		if e.PhotoID != sealedFirst.PhotoID || e.Record.CopyID == sealedSecond.CopyID && e.Record.Copy != sealedSecond.Copy {
			t.Fatalf("the later copy is not the API's: %+v", e.Record)
		}
		if _, err := h.key.OpenTrace(e.Photo, e.Record); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCopySealsItselfWhenTheAPIsRecordIsNotUsable(t *testing.T) {
	trace, other := copyTrace(photoKey()), copyTrace(photoKey())
	stranger, _ := records.NewKey()
	for name, record := range map[string]func(k *records.Key) records.Record{
		"another key": func(*records.Key) records.Record { r, _ := stranger.Seal("org_01TEST", trace, true); return r },
		"another picture": func(k *records.Key) records.Record {
			changed := trace
			changed.Picture = base64.StdEncoding.EncodeToString(signedJPEG)
			r, _ := k.Seal("org_01TEST", changed, true)
			return r
		},
		"another fingerprint": func(k *records.Key) records.Record {
			changed := trace
			changed.Fingerprint = json.RawMessage(`[0.75,0.25]`)
			r, _ := k.Seal("org_01TEST", changed, true)
			return r
		},
		"another record": func(k *records.Key) records.Record { r, _ := k.Seal("org_01TEST", other, true); return r },
	} {
		h := newCopyHarness(t)
		r := record(h.key)
		h.api.replies = []reply{copyReply(t, trace, &r, signedJPEG)}
		m := h.expect(exitOK, "", h.photo, "--for", label)
		e := h.entries()[0]
		opened, err := h.key.OpenTrace(e.Photo, e.Record)
		if err != nil || opened.Name != trace.Name || m["record"] != "local" {
			t.Fatalf("%s: %v %v", name, err, m)
		}
	}
}

func TestCopyPhotoKeyFrom(t *testing.T) {
	key := photoKey()
	h := newCopyHarness(t, copyReply(t, copyTrace(key), nil, signedJPEG), copyReply(t, copyTrace(key), nil, signedJPEG))
	m := h.expect(exitOK, "", h.photo, "--for", label)
	from := filepath.Join(h.store.Dir, m["photoId"].(string), m["copyId"].(string)+".json")
	edited := h.file("edited.jpg", append(append([]byte{}, jpeg...), 'x'))
	h.expect(exitOK, "", edited, "--for", "Sam", "--photo-key-from", from)
	got := h.api.requests()
	if got[1].header.Get("X-Lens-Photo-Key") != base64.StdEncoding.EncodeToString(key) {
		t.Fatal("the named record's photo key was not sent")
	}
	if e := h.entries(); len(e) != 2 || e[0].PhotoID != e[1].PhotoID {
		t.Fatalf("one photo became two: %+v", e)
	}
	wrong, _ := json.Marshal(copyTrace(photoKey()))
	h.expect(exitRefused, "photo_key_conflict", h.photo, "--for", "Kim", "--photo-key-from", h.file("other.json", wrong))
	if len(h.api.requests()) != 2 {
		t.Fatal("sent")
	}
}

// traceFile writes a trace record for --photo-key-from.
func traceFile(h *harness, name string, trace records.Trace) string {
	data, err := json.Marshal(trace)
	if err != nil {
		h.t.Fatal(err)
	}
	return h.file(name, data)
}

// refusedForItsKeys runs lps copy and wants it to send nothing, and to say which photo's records
// are in the way and how to remove them.
func (h *copyHarness) refusedForItsKeys(photoID string, args ...string) {
	h.t.Helper()
	sent := len(h.api.requests())
	m := h.expect(exitRefused, "photo_key_conflict", args...)
	if n := len(h.api.requests()) - sent; n != 0 {
		h.t.Errorf("sent %d requests", n)
	}
	message, hint := failureOf(m)
	if !strings.Contains(message, photoID) || !strings.Contains(hint, "lps records delete") || !strings.Contains(hint, "every record") || !strings.Contains(hint, "lps records export") {
		h.t.Errorf("message %q, hint %q", message, hint)
	}
}

// otherKeyUnder is a plain record with another photo key under photoID, whose copy sorts before
// the copy copyID or after it.
func (h *copyHarness) otherKeyUnder(photoID, copyID string, before bool) records.Trace {
	h.t.Helper()
	key := photoKey()
	for {
		trace := copyTrace(key)
		trace.PhotoID = photoID
		if (copyIDOf(trace) < copyID) != before {
			continue
		}
		if err := h.store.AddPlain(trace); err != nil {
			h.t.Fatal(err)
		}
		return trace
	}
}

func TestCopySendsNothingWhenTheRecordsKeptForAPhotoHoldTwoKeys(t *testing.T) {
	for name, before := range map[string]bool{"the other copy sorts first": true, "the other copy sorts last": false} {
		t.Run(name, func(t *testing.T) {
			first := copyTrace(photoKey())
			h := newCopyHarness(t, copyReply(t, first, nil, signedJPEG))
			m := h.expect(exitOK, "", h.photo, "--for", label)
			photoID := m["photoId"].(string)
			h.otherKeyUnder(photoID, m["copyId"].(string), before)
			h.refusedForItsKeys(photoID, h.photo, "--for", "Sam")
		})
	}

	t.Run("two ids kept for one file", func(t *testing.T) {
		h := newCopyHarness(t, copyReply(t, copyTrace(photoKey()), nil, signedJPEG))
		first := h.expect(exitOK, "", h.photo, "--for", label)["photoId"].(string)
		other, err := h.key.Seal("org_01TEST", copyTrace(photoKey()), true)
		if err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256(jpeg)
		for _, err := range []error{h.store.Add(other), h.store.SetIndex(hexenc.EncodeToString(digest[:]), other.PhotoID)} {
			if err != nil {
				t.Fatal(err)
			}
		}
		h.refusedForItsKeys(other.PhotoID, h.photo, "--for", "Sam")
		if message, _ := failureOf(h.json()); !strings.Contains(message, first) {
			t.Errorf("both ids are in the way, and the message is %q", message)
		}
	})

	// Two forms of one photo with the same key are an ordinary store.
	t.Run("one key in both forms", func(t *testing.T) {
		key := photoKey()
		h := newCopyHarness(t, copyReply(t, copyTrace(key), nil, signedJPEG), copyReply(t, copyTrace(key), nil, signedJPEG))
		photoID := h.expect(exitOK, "", h.photo, "--for", label)["photoId"].(string)
		plain := copyTrace(key)
		plain.PhotoID = photoID
		if err := h.store.AddPlain(plain); err != nil {
			t.Fatal(err)
		}
		h.expect(exitOK, "", h.photo, "--for", "Sam")
		if got := h.api.requests(); got[1].header.Get("X-Lens-Photo-Key") != plain.Key {
			t.Error("the photo's key was not sent")
		}
	})
}

// A plain record under the photo's real id, from a computer that does not have the photo.
func TestCopySendsNothingWhenAKeptRecordHasAnotherKeyOrNone(t *testing.T) {
	for name, flags := range map[string][]string{"a plain copy": {"--plain-record"}, "a sealed copy": nil} {
		t.Run("another key, "+name, func(t *testing.T) {
			real := copyTrace(photoKey())
			h := newCopyHarness(t, copyReply(t, copyTrace(photoKey()), nil, signedJPEG))
			other := copyTrace(photoKey())
			other.PhotoID = real.PhotoID
			if err := h.store.AddPlain(other); err != nil {
				t.Fatal(err)
			}
			from := traceFile(h.harness, "real.json", real)
			h.refusedForItsKeys(real.PhotoID, append(flags, h.photo, "--for", label, "--photo-key-from", from)...)
		})
	}

	t.Run("no key", func(t *testing.T) {
		real := copyTrace(photoKey())
		h := newCopyHarness(t, copyReply(t, copyTrace(photoKey()), nil, signedJPEG))
		if err := h.store.Add(unmarkedPhoto(t, h.key, "org_01TEST", real.PhotoID, jpeg)); err != nil {
			t.Fatal(err)
		}
		h.refusedForItsKeys(real.PhotoID, h.photo, "--for", label, "--photo-key-from", traceFile(h.harness, "real.json", real))
		// Kept for this file, so no record file is needed to come upon it.
		digest := sha256.Sum256(jpeg)
		if err := h.store.SetIndex(hexenc.EncodeToString(digest[:]), real.PhotoID); err != nil {
			t.Fatal(err)
		}
		h.refusedForItsKeys(real.PhotoID, h.photo, "--for", label)
	})
}

// A plain record is not kept under the id of a sealed photo of another key.
func TestCopyKeepsNoPlainRecordUnderASealedPhotoOfAnotherKey(t *testing.T) {
	second := copyTrace(photoKey())
	h := newCopyHarness(t)
	r, err := h.key.Seal("org_01TEST", copyTrace(photoKey()), true)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.Add(r); err != nil {
		t.Fatal(err)
	}
	second.PhotoID = r.PhotoID

	// Where lps can know of the photo before it sends, it sends nothing.
	h.expect(exitUsage, "no_records_key", h.photo, "--for", label, "--plain-record", "--photo-key-from", traceFile(h.harness, "second.json", second))
	if n := len(h.api.requests()); n != 0 {
		t.Fatalf("sent %d requests", n)
	}
	// Only the answer names the id here.
	h.api.replies = []reply{copyReply(t, second, nil, signedJPEG)}
	h.expect(exitInternal, "record_write_failed", h.photo, "--for", label, "--plain-record")
	if _, err := h.store.PlainPhotoOf(r.PhotoID); !errors.Is(err, fs.ErrNotExist) || len(h.outputs()) != 0 {
		t.Errorf("a plain record was kept beside it: %v, %v", err, h.outputs())
	}
}

func TestCopyChecksEverythingBeforeItSends(t *testing.T) {
	h := newCopyHarness(t)
	stranger, _ := records.NewKey()
	strangerFile := filepath.Join(h.dir, "stranger.pem")
	stranger.WriteNew(strangerFile)
	taken := h.file("taken.jpg", jpeg)
	blocker := h.file("not-a-folder", nil)
	for _, c := range []struct {
		exit int
		code string
		args []string
	}{
		{exitUsage, "usage", []string{h.photo}},
		{exitUsage, "usage", []string{h.photo, "--for", " "}},
		// It would be billed, and its label then found too large to keep.
		{exitUsage, "usage", []string{h.photo, "--for", strings.Repeat("<", 1<<20)}},
		{exitRefused, "unsupported_photo_type", []string{h.file("a.gif", []byte("GIF89a......")), "--for", label}},
		{exitRefused, "output_exists", []string{h.photo, "--for", label, "-o", taken}},
		{exitRefused, "output_unwritable", []string{h.photo, "--for", label, "-o", filepath.Join(h.dir, "missing", "c.jpg")}},
		{exitRefused, "key_file_shared", []string{h.photo, "--for", label, "--key-file", h.photo}},
	} {
		h.expect(c.exit, c.code, c.args...)
	}
	h.vars["LPS_RECORDS_DIR"] = filepath.Join(blocker, "records")
	h.expect(exitRefused, "records_folder_unusable", h.photo, "--for", label)
	h.vars["LPS_RECORDS_DIR"] = h.store.Dir
	if n := len(h.api.requests()); n != 0 {
		t.Fatalf("sent %d requests", n)
	}

	h.api.replies = []reply{copyReply(t, copyTrace(photoKey()), nil, signedJPEG)}
	h.expect(exitOK, "", h.photo, "--for", label)
	h.expect(exitRefused, "record_other_key", h.photo, "--for", "Sam", "--key-file", strangerFile)
	h.expect(exitUsage, "no_records_key", h.photo, "--for", "Sam", "--plain-record")
	if n := len(h.api.requests()); n != 1 {
		t.Fatalf("sent %d requests", n)
	}
}

func TestCopyWritesNothingFromAnAnswerItCannotUse(t *testing.T) {
	trace := copyTrace(photoKey())
	noName := trace
	noName.Name = ""
	for name, r := range map[string]reply{
		"not a form":  {body: signedJPEG},
		"no copy":     copyReply(t, trace, nil, nil),
		"not a photo": copyReply(t, trace, nil, []byte("<html>")),
		"bad trace":   copyReply(t, noName, nil, signedJPEG),
	} {
		h := newCopyHarness(t, r)
		h.expect(exitTryLater, "unexpected_response", h.photo, "--for", label)
		if len(h.outputs()) != 0 || len(h.entries()) != 0 {
			t.Errorf("%s: something was written", name)
		}
		h.noSecrets(trace)
	}
}

func TestCopyInPlainText(t *testing.T) {
	trace := copyTrace(photoKey())
	h := newCopyHarness(t, copyReply(t, trace, nil, signedJPEG))
	if code := h.run("copy", h.photo, "--for", label, "-o", filepath.Join(h.dir, "c.jpg")); code != exitOK || h.stdout.String() != filepath.Join(h.dir, "c.jpg")+"\n" {
		t.Fatal(code, h.stdout.String(), h.stderr.String())
	}
	if !strings.Contains(h.stderr.String(), "local") || !strings.Contains(h.stderr.String(), "lps records save --org") {
		t.Fatal("it did not say how the record can be saved:", h.stderr.String())
	}
	h.noSecrets(trace)
}

func TestCopyThatCannotBeWrittenCountsAsBilled(t *testing.T) {
	h := newCopyHarness(t, copyReply(t, copyTrace(photoKey()), nil, signedJPEG), reply{body: []byte(`{"status":"trial"}`)})
	out := filepath.Join(h.dir, "c.jpg")
	h.api.before = func() { os.WriteFile(out, []byte("mine"), 0o644) }
	h.expect(exitInternal, "output_write_failed", h.photo, "--for", label, "-o", out)
	h.expect(exitNeedsNewKey, "needs_new_key", h.photo, "--for", label, "-o", filepath.Join(h.dir, "d.jpg"))
	if data, _ := os.ReadFile(out); string(data) != "mine" || len(h.api.requests()) != 2 {
		t.Fatal("a file was replaced, or the photo was sent again")
	}
}

// A record can come from another computer, so its photo has no folder here yet.
func TestCopyPhotoKeyFromARecordThatIsNotKeptHere(t *testing.T) {
	key := photoKey()
	for name, extra := range map[string][]string{"first": nil, "new copy": {"--new-copy"}} {
		h := newCopyHarness(t, copyReply(t, copyTrace(key), nil, signedJPEG))
		data, _ := json.Marshal(copyTrace(key))
		h.expect(exitOK, "", append([]string{h.photo, "--for", label, "--photo-key-from", h.file("elsewhere.json", data)}, extra...)...)
		if len(h.entries()) != 1 || len(h.outputs()) != 1 {
			t.Errorf("%s: no copy", name)
		}
	}
}

// With --new-copy, running the same command again is a new, billed copy.
func TestCopyNewCopyThatFailsLocallySaysToDropTheFlag(t *testing.T) {
	trace := copyTrace(photoKey())
	for _, code := range []string{"record_write_failed", "output_write_failed", "unexpected_response"} {
		h := newCopyHarness(t, copyReply(t, trace, nil, signedJPEG))
		out := filepath.Join(h.dir, "c.jpg")
		exit := exitInternal
		switch code {
		case "record_write_failed":
			os.MkdirAll(h.store.Dir, 0o700)
			os.WriteFile(filepath.Join(h.store.Dir, records.PhotoID(mustKey(t, trace), "local")), nil, 0o600)
		case "output_write_failed":
			h.api.before = func() { os.WriteFile(out, []byte("mine"), 0o644) }
		case "unexpected_response":
			h.api.replies = []reply{{body: signedJPEG}}
			exit = exitTryLater
		}
		h.expect(exit, code, h.photo, "--for", label, "--new-copy", "-o", out)
		if !strings.Contains(h.stdout.String(), "without --new-copy") {
			t.Errorf("%s: running it unchanged would bill again: %s", code, h.stdout.String())
		}
	}
}

// A label that cannot be read may be this one, so nothing is sent.
func TestCopyRefusesWhenALabelCannotBeRead(t *testing.T) {
	h := newCopyHarness(t, copyReply(t, copyTrace(photoKey()), nil, signedJPEG))
	m := h.expect(exitOK, "", h.photo, "--for", label)
	path := filepath.Join(h.store.Dir, m["photoId"].(string), m["copyId"].(string)+".label")
	var l records.Label
	data, _ := os.ReadFile(path)
	json.Unmarshal(data, &l)
	l.Label = base64.StdEncoding.EncodeToString(make([]byte, 2000))
	data, _ = json.Marshal(l)
	os.WriteFile(path, data, 0o600)
	os.RemoveAll(h.state)
	h.expect(exitRefused, "record_does_not_open", h.photo, "--for", label)
	if len(h.api.requests()) != 1 {
		t.Fatal("sent again")
	}
}

// The answer to a later copy should use the photo's key. If it does not, the copy is still
// billed, so its record has to open all the same.
func TestCopyKeepsAWholeRecordWhenTheAnswerHasAnotherPhotoKey(t *testing.T) {
	for _, plain := range []bool{false, true} {
		first, second := copyTrace(photoKey()), copyTrace(photoKey())
		h := newCopyHarness(t, copyReply(t, first, nil, signedJPEG), copyReply(t, second, nil, signedJPEG))
		var extra []string
		if plain {
			second.PhotoID = first.PhotoID
			h.api.replies[1] = copyReply(t, second, nil, signedJPEG)
			extra = []string{"--plain-record"}
		}
		h.expect(exitOK, "", append([]string{h.photo, "--for", label}, extra...)...)
		if plain {
			h.expect(exitInternal, "record_write_failed", append([]string{h.photo, "--for", "Sam"}, extra...)...)
			if len(h.outputs()) != 1 {
				t.Fatal("a copy was written whose record names another key")
			}
			continue
		}
		h.expect(exitOK, "", h.photo, "--for", "Sam")
		for _, e := range h.entries() {
			if _, err := h.key.OpenTrace(e.Photo, e.Record); err != nil {
				t.Fatal("a copy went out whose record does not open:", err)
			}
		}
	}
}

// kept is what the store keeps of the copy that lps copy answered with, beside its label.
func (h *copyHarness) kept(copied map[string]any) records.Details {
	h.t.Helper()
	for _, e := range h.entries() {
		if e.CopyID != copied["copyId"] {
			continue
		}
		if !e.Sealed && e.PlainDetails != nil {
			return *e.PlainDetails
		}
		if e.Sealed && e.Label != nil {
			if d, err := h.key.OpenDetails(*e.Label); err == nil && d != nil {
				return *d
			}
		}
	}
	h.t.Fatalf("no details are kept for copy %v", copied["copyId"])
	return records.Details{}
}

func mkdir(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCopyKeepsThePhotoNameTheTimeAndWhereTheCopyWent(t *testing.T) {
	for _, form := range [][]string{nil, {"--plain-record"}} {
		key := photoKey()
		h := newCopyHarness(t)
		t.Chdir(h.dir)
		out, env := mkdir(t, filepath.Join(h.dir, "out")), mkdir(t, filepath.Join(h.dir, "env"))
		for _, c := range []struct {
			what, outputDir string
			args            []string
			// want is the copy's path, or its folder when it takes the default name.
			want   string
			folder bool
		}{
			{what: "next to the photo", args: []string{h.photo}, want: h.dir, folder: true},
			{what: "a photo named from here", args: []string{"cat.jpg"}, want: h.dir, folder: true},
			{what: "LPS_OUTPUT_DIR", outputDir: "env", args: []string{h.photo}, want: env, folder: true},
			{what: "-o a folder", args: []string{h.photo, "-o", "out"}, want: out, folder: true},
			{what: "-o a file", args: []string{h.photo, "-o", filepath.Join(out, "full.jpg")}, want: filepath.Join(out, "full.jpg")},
			{what: "-o a relative file", args: []string{h.photo, "-o", "out/relative.jpg"}, want: filepath.Join(out, "relative.jpg")},
		} {
			trace := copyTrace(key)
			if form != nil {
				trace.PhotoID = strings.Repeat("ab", 16)
			}
			h.api.replies = []reply{copyReply(t, trace, nil, signedJPEG)}
			h.vars["LPS_OUTPUT_DIR"] = c.outputDir
			m := h.expect(exitOK, "", append(append(c.args, "--for", c.what), form...)...)
			want := c.want
			if c.folder {
				want = filepath.Join(want, "2026-12-15_cat-copy-"+m["copyId"].(string)[:8]+".jpg")
			}
			d := h.kept(m)
			if d.PhotoName != "cat.jpg" || d.CopyPath != want || !d.Made.Equal(h.now) || d.Made.Location() != time.UTC {
				t.Errorf("%v %s: %+v, want %s at %v", form, c.what, d, want, h.now.UTC())
			}
			if data, err := os.ReadFile(d.CopyPath); !bytes.Equal(data, signedJPEG) {
				t.Errorf("%v %s: the copy is not at the path kept for it: %v", form, c.what, err)
			}
		}
	}
}

func TestASealedRecordsFolderNamesNoPhotoOrPath(t *testing.T) {
	h := newCopyHarness(t, copyReply(t, copyTrace(photoKey()), nil, signedJPEG))
	photo := filepath.Join(mkdir(t, filepath.Join(h.dir, "Confidential Sources")), "harbour mole.jpg")
	if err := os.WriteFile(photo, jpeg, 0o644); err != nil {
		t.Fatal(err)
	}
	m := h.expect(exitOK, "", photo, "--for", label)
	if d := h.kept(m); d.PhotoName != "harbour mole.jpg" {
		t.Fatalf("nothing was kept, so this test proves nothing: %+v", d)
	}
	err := filepath.WalkDir(h.store.Dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		for _, secret := range []string{"harbour mole", "Confidential Sources", h.dir, "2026-12-15"} {
			if strings.Contains(path+string(data), secret) {
				t.Errorf("%s holds %q in clear", path, secret)
			}
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
