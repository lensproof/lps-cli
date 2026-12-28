package cli

// Ways a photo's history on this computer can hurt a user of lps copy. The same photo key is
// kept under another id for each organization and for a plain record, keys files change, and
// runs are refused part way:
//   - A label that already has a copy is billed again.
//   - A copy goes out whose record does not open with the key the command was given.
//   - A photo gets a second photo key.
//   - A photo key or a copy's name reaches a log.
//   - Something that could be known before the request is found out after it was billed.

import (
	"encoding/base64"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lensproof/lps-cli/internal/records"
)

// sameKeyReplies answers n copies of one photo.
func sameKeyReplies(t *testing.T, key []byte, n int) (r []reply) {
	for range n {
		r = append(r, copyReply(t, copyTrace(key), nil, signedJPEG))
	}
	return r
}

func (h *copyHarness) otherKeyFile() (string, *records.Key) {
	k, err := records.NewKey()
	if err != nil {
		h.t.Fatal(err)
	}
	path := filepath.Join(h.dir, "other-key.pem")
	if err := k.WriteNew(path); err != nil {
		h.t.Fatal(err)
	}
	return path, k
}

func TestCopyARefusedNewCopyDoesNotForgetTheFirst(t *testing.T) {
	key := photoKey()
	h := newCopyHarness(t, append(sameKeyReplies(t, key, 1), reply{status: 402, code: "credit_limit_reached"})...)
	h.expect(exitOK, "", h.photo, "--for", label)
	h.expect(exitAccount, "credit_limit_reached", h.photo, "--for", label, "--new-copy")
	h.now = h.now.Add(20 * 24 * time.Hour)
	h.expect(exitNeedsNewKey, "copy_exists", h.photo, "--for", label)
}

func TestCopyFindsALabelAfterAPlainFirstCopy(t *testing.T) {
	key := photoKey()
	h := newCopyHarness(t, sameKeyReplies(t, key, 2)...)
	h.expect(exitOK, "", h.photo, "--for", "Dana", "--plain-record")
	h.expect(exitOK, "", h.photo, "--for", "Sam")
	os.RemoveAll(h.state)
	h.expect(exitNeedsNewKey, "copy_exists", h.photo, "--for", "Sam")
	h.expect(exitNeedsNewKey, "copy_exists", h.photo, "--for", "Dana")
}

func TestCopyFindsALabelThroughPhotoKeyFrom(t *testing.T) {
	key := photoKey()
	h := newCopyHarness(t, sameKeyReplies(t, key, 1)...)
	data, _ := json.Marshal(copyTrace(key))
	args := []string{h.photo, "--for", "Dana", "--photo-key-from", h.file("elsewhere.json", data)}
	h.expect(exitOK, "", args...)
	h.now = h.now.Add(31 * 24 * time.Hour)
	h.expect(exitNeedsNewKey, "copy_exists", args...)
	// An edited file, with the same record from elsewhere.
	edited := h.file("edited.jpg", append(append([]byte{}, jpeg...), 'x'))
	h.expect(exitNeedsNewKey, "copy_exists", edited, "--for", "Dana", "--photo-key-from", args[4])
}

func TestCopyRefusesARecordsKeyThatCannotOpenThisPhoto(t *testing.T) {
	key := photoKey()
	h := newCopyHarness(t, sameKeyReplies(t, key, 2)...)
	h.expect(exitOK, "", h.photo, "--for", "Dana", "--plain-record")
	m := h.expect(exitOK, "", h.photo, "--for", "Sam")
	other, _ := h.otherKeyFile()
	h.expect(exitRefused, "record_other_key", h.photo, "--for", "Kim", "--key-file", other)
	// The same through a plain record for an edited file.
	data, _ := json.Marshal(copyTrace(key))
	edited := h.file("edited.jpg", append(append([]byte{}, jpeg...), 'x'))
	h.expect(exitRefused, "record_other_key", edited, "--for", "Kim", "--key-file", other, "--photo-key-from", h.file("elsewhere.json", data))
	// A damaged half of the photo's record would take the new copy with it.
	path := filepath.Join(h.store.Dir, m["photoId"].(string), "photo.json")
	var r records.Record
	data, _ = os.ReadFile(path)
	json.Unmarshal(data, &r)
	raw, _ := base64.StdEncoding.DecodeString(r.Index)
	raw[len(raw)-1] ^= 1
	r.Index = base64.StdEncoding.EncodeToString(raw)
	data, _ = json.Marshal(r)
	os.WriteFile(path, data, 0o600)
	h.expect(exitRefused, "record_does_not_open", h.photo, "--for", "Kim")
	if n := len(h.api.requests()); n != 2 {
		t.Fatalf("sent %d requests", n)
	}
}

// The API's own record can land in a folder this file has never used, where an older key's
// photo record stays. The copy must not go out with it.
func TestCopyReadsItsRecordBackBeforeTheCopy(t *testing.T) {
	key := photoKey()
	first, second := copyTrace(key), copyTrace(key)
	h := newCopyHarness(t)
	sealed, _ := h.key.Seal("org_01TEST", first, true)
	other, k2 := h.otherKeyFile()
	again, _ := k2.Seal("org_01TEST", second, true)
	h.api.replies = []reply{copyReply(t, first, &sealed, signedJPEG), copyReply(t, second, &again, signedJPEG)}
	h.expect(exitOK, "", h.photo, "--for", "Dana")
	elsewhere := copyTrace(key)
	elsewhere.PhotoID = records.PhotoID(key, "org_another")
	data, _ := json.Marshal(elsewhere)
	edited := h.file("edited.jpg", append(append([]byte{}, jpeg...), 'x'))
	args := []string{edited, "--for", "Kim", "--key-file", other, "--photo-key-from", h.file("elsewhere.json", data)}
	// The first copy's label may be this one, so nothing is sent while it is there.
	h.expect(exitRefused, "record_other_key", args...)
	if n := len(h.api.requests()); n != 1 {
		t.Fatalf("%d requests, want the first copy's only", n)
	}
	labels, _ := filepath.Glob(filepath.Join(h.store.Dir, "*", "*.label"))
	for _, l := range labels {
		os.Remove(l)
	}
	h.expect(exitInternal, "record_write_failed", args...)
	if len(h.outputs()) != 1 {
		t.Fatal("a copy went out whose record does not open")
	}
}

// A folder removed by hand leaves its index entry. The photo's other records still give the key.
func TestCopyKeepsThePhotoKeyWhenAFolderIsGone(t *testing.T) {
	h := newCopyHarness(t, copyReply(t, copyTrace(photoKey()), nil, signedJPEG), copyReply(t, copyTrace(photoKey()), nil, signedJPEG), copyReply(t, copyTrace(photoKey()), nil, signedJPEG))
	m := h.expect(exitOK, "", h.photo, "--for", "Dana")
	os.RemoveAll(filepath.Join(h.store.Dir, m["photoId"].(string)))
	h.expect(exitOK, "", h.photo, "--for", "Sam")
	h.expect(exitOK, "", h.photo, "--for", "Kim")
	got := h.api.requests()
	if got[2].header.Get("X-Lens-Photo-Key") == "" {
		t.Fatal("the third copy was asked for without the second's photo key")
	}
}

func TestCopyKeepsHTTPDebugLogsQuiet(t *testing.T) {
	trace := copyTrace(photoKey())
	h := newCopyHarness(t, copyReply(t, trace, nil, signedJPEG))
	// net/http writes request headers and answer bytes to package log under GODEBUG.
	h.api.before = func() { log.Printf("header x-lens-photo-key=%s body %s", trace.Key, trace.Name) }
	if code := h.run("copy", h.photo, "--for", label); code != exitOK {
		t.Fatal(code, h.stderr.String())
	}
	h.noSecrets(trace)
}

func TestCopyFindsProblemsBeforeTheBilledRequest(t *testing.T) {
	h := newCopyHarness(t, copyReply(t, copyTrace(photoKey()), nil, signedJPEG), copyReply(t, copyTrace(photoKey()), nil, signedJPEG))
	// Two labels that differ only in bytes that are not text would be taken for one.
	h.expect(exitUsage, "usage", h.photo, "--for", "Ren\xe9")
	// A long file name leaves no room for the copy's own.
	long := h.file(strings.Repeat("n", 236)+".jpg", jpeg)
	m := h.expect(exitOK, "", long, "--for", "Dana")
	if _, err := os.Stat(m["output"].(string)); err != nil {
		t.Fatal(err)
	}
}

// The errors page says to try this one again, not to change the request.
func TestCopyNotMarkableSaysToTryOnceMore(t *testing.T) {
	h := newCopyHarness(t, reply{status: 422, code: "photo_not_markable"})
	h.expect(exitRefused, "photo_not_markable", h.photo, "--for", label)
	// A starter workspace is refused without the flag.
	if !strings.Contains(h.stdout.String(), "once more") || !strings.Contains(h.stdout.String(), "--new-copy") {
		t.Fatal(h.stdout.String())
	}
}

// The API's record puts the photo under the organization's id, which a new file has never used.
func TestCopyFindsALabelUnderTheRecordsOwnID(t *testing.T) {
	first := copyTrace(photoKey())
	h := newCopyHarness(t)
	sealed, _ := h.key.Seal("org_01TEST", first, true)
	h.api.replies = []reply{copyReply(t, first, &sealed, signedJPEG)}
	m := h.expect(exitOK, "", h.photo, "--for", "Dana")
	from := filepath.Join(h.store.Dir, m["photoId"].(string), m["copyId"].(string)+".json")
	edited := h.file("edited.jpg", append(append([]byte{}, jpeg...), 'x'))
	h.expect(exitNeedsNewKey, "copy_exists", edited, "--for", "Dana", "--photo-key-from", from)
}

// A --new-copy refused before admission made nothing, so the flag has to stay on the rerun.
func TestCopyNewCopyRefusedBeforeAdmissionKeepsTheFlag(t *testing.T) {
	key := photoKey()
	busy := reply{status: 503, code: "server_busy", headers: map[string]string{"Retry-After": "600"}}
	h := newCopyHarness(t, append(sameKeyReplies(t, key, 1), busy)...)
	h.expect(exitOK, "", h.photo, "--for", label)
	h.expect(exitTryLater, "server_busy", h.photo, "--for", label, "--new-copy")
	if _, hint := failureOf(h.json()); !strings.Contains(hint, "This run billed nothing. Run the same command again") {
		t.Fatal("without the flag nothing would be sent, and with it there is no key to replay:", hint)
	}
}

// The key of --photo-key-from is not on disk yet, so another run of this file still has to wait.
func TestCopyPhotoKeyFromStillMakesOthersWait(t *testing.T) {
	key := photoKey()
	h := newCopyHarness(t, sameKeyReplies(t, key, 2)...)
	data, _ := json.Marshal(copyTrace(key))
	other := &harness{t: t, dir: h.dir, state: h.state, vars: h.vars, now: h.now}
	var second int
	h.api.before = func() { second = other.run("copy", h.photo, "--for", "Sam", "--timeout", "1s", "--json") }
	h.expect(exitOK, "", h.photo, "--for", "Dana", "--photo-key-from", h.file("elsewhere.json", data))
	if second != exitTryLater || !strings.Contains(other.stdout.String(), "photo_busy") {
		t.Fatal("the second run did not wait:", second, other.stdout.String())
	}
}

// A sealed record from another computer says which organization the photo belongs to.
func TestCopyTakesTheOrganizationOfPhotoKeyFrom(t *testing.T) {
	key := photoKey()
	first, second := copyTrace(key), copyTrace(key)
	h := newCopyHarness(t)
	theirs, _ := h.key.Seal("org_01TEST", first, true)
	part, _ := h.key.Seal("org_01TEST", second, false)
	h.api.replies = []reply{copyReply(t, second, &part, signedJPEG)}
	data, _ := json.Marshal(theirs)
	m := h.expect(exitOK, "", h.photo, "--for", "Sam", "--photo-key-from", h.file("theirs.json", data))
	e := h.entries()[0]
	if m["record"] != "sealed" || e.Photo.OrgID != "org_01TEST" {
		t.Fatalf("kept %v under %q", m["record"], e.Photo.OrgID)
	}
	if opened, err := h.key.OpenTrace(e.Photo, e.Record); err != nil || opened.Name != second.Name {
		t.Fatal(err)
	}
}
