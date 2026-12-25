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

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	hexenc "encoding/hex"
	"encoding/json"
	"mime/multipart"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
