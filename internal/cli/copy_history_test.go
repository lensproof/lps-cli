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
// photo record stays. That is found before the send, or the copy is billed and never written.
func TestCopyReadsItsRecordBackBeforeTheCopy(t *testing.T) {
	key := photoKey()
	first, second := copyTrace(key), copyTrace(key)
	h := newCopyHarness(t)
	sealed, _ := h.key.Seal("org_01TEST", first, true)
	other, k2 := h.otherKeyFile()
	again, _ := k2.Seal("org_01TEST", second, true)
	h.api.replies = []reply{copyReply(t, first, &sealed, signedJPEG), copyReply(t, second, &again, signedJPEG), copyReply(t, copyTrace(key), nil, signedJPEG), copyReply(t, second, &again, signedJPEG)}
	h.expect(exitOK, "", h.photo, "--for", "Dana")
	elsewhere := copyTrace(key)
	elsewhere.PhotoID = records.PhotoID(key, "org_another")
	data, _ := json.Marshal(elsewhere)
	edited := h.file("edited.jpg", append(append([]byte{}, jpeg...), 'x'))
	args := []string{edited, "--for", "Kim", "--key-file", other, "--photo-key-from", h.file("elsewhere.json", data)}
	// The first copy's label may be this one, and without it the record is in the way all the same.
	h.expect(exitRefused, "record_other_key", args...)
	if _, hint := failureOf(h.json()); !strings.Contains(hint, sealed.PhotoID) || !strings.Contains(hint, "lps records rotate") {
		t.Errorf("no way out: %q", hint)
	}
	labels, _ := filepath.Glob(filepath.Join(h.store.Dir, "*", "*.label"))
	for _, l := range labels {
		os.Remove(l)
	}
	h.expect(exitRefused, "record_other_key", args...)
	if n := len(h.api.requests()); n != 1 {
		t.Fatalf("%d requests, want the first copy's only", n)
	}
	// A damaged one that another run writes while the copy is on its way is found when the record is read back.
	folder := filepath.Join(h.store.Dir, sealed.PhotoID)
	if err := os.RemoveAll(folder); err != nil {
		t.Fatal(err)
	}
	h.api.before = func() {
		h.store.Add(sealed)
		os.WriteFile(filepath.Join(folder, "photo.json"), nil, 0o600)
	}
	h.expect(exitInternal, "record_write_failed", args...)
	if len(h.outputs()) != 1 {
		t.Fatal("a copy went out whose record does not open")
	}
	if err := os.RemoveAll(folder); err != nil {
		t.Fatal(err)
	}
	// A plain record lies beside what is sealed, so none of that is in its way.
	h.api.before = nil
	fresh := h.file("fresh.jpg", append(append([]byte{}, jpeg...), 'y'))
	h.expect(exitOK, "", fresh, "--for", "Lee", "--plain-record", "--photo-key-from", h.file("elsewhere.json", data))
	h.api.before = func() { h.store.Add(sealed) } // one of another key, and the new record lies beside it
	if m := h.expect(exitOK, "", append(args, "--new-copy")...); m["photoId"] != records.PhotoID(key, localOrg) {
		t.Errorf("the record is kept under %v", m["photoId"])
	}
}

// A damaged record that the new copy would join is found before the send, also when only the photo key leads to it.
// One of another photo is not in the way.
func TestCopyFindsADamagedRecordBeforeTheSend(t *testing.T) {
	for name, damaged := range map[string]bool{"of this photo": true, "of another photo": false, "in a folder [x]": true, "with no copy beside it": true} {
		t.Run(name, func(t *testing.T) {
			key := photoKey()
			first, second := copyTrace(key), copyTrace(key)
			if !damaged {
				first = copyTrace(photoKey())
			}
			h := newCopyHarness(t)
			if name == "in a folder [x]" {
				h.store.Dir = filepath.Join(h.dir, name)
				h.vars["LPS_RECORDS_DIR"] = h.store.Dir
			}
			sealed, _ := h.key.Seal("org_01TEST", first, true)
			again, _ := h.key.Seal("org_01TEST", second, true)
			h.api.replies = []reply{copyReply(t, first, &sealed, signedJPEG), copyReply(t, second, &again, signedJPEG)}
			h.expect(exitOK, "", h.photo, "--for", "Dana")
			if name == "with no copy beside it" { // another photo of the organization still names it
				os.Remove(filepath.Join(h.store.Dir, sealed.PhotoID, sealed.CopyID+".json"))
				other, _ := h.key.Seal("org_01TEST", copyTrace(photoKey()), true)
				if err := h.store.Add(other); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(h.store.Dir, sealed.PhotoID, "photo.json"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			elsewhere := copyTrace(key)
			elsewhere.PhotoID = records.PhotoID(key, "org_another")
			data, _ := json.Marshal(elsewhere)
			edited := h.file("edited.jpg", append(append([]byte{}, jpeg...), 'x'))
			args := []string{edited, "--for", "Kim", "--photo-key-from", h.file("elsewhere.json", data)}
			if !damaged {
				h.expect(exitOK, "", args...)
				return
			}
			h.expect(exitRefused, "records_folder_unusable", args...)
			if n := len(h.api.requests()); n != 1 {
				t.Errorf("%d requests, and the second copy is billed and cannot be kept", n)
			}
		})
	}
}

// A record of another organization, on another key, is not in the way of a copy that goes with the photo's own
// record, or with the organization that the API names.
func TestCopyIsNotStoppedByAnotherOrganizationsRecord(t *testing.T) {
	for name, c := range map[string]struct{ named, edited bool }{
		"with the photo's own record":         {false, false},
		"with the organization that is named": {true, true},
	} {
		t.Run(name, func(t *testing.T) {
			key := photoKey()
			first, second := copyTrace(key), copyTrace(key)
			h := newCopyHarness(t)
			var sealed *records.Record
			if c.named {
				r, _ := h.key.Seal("org_01TEST", first, true)
				sealed = &r
			}
			again, _ := h.key.Seal("org_01TEST", second, true)
			h.api.replies = []reply{copyReply(t, first, sealed, signedJPEG), copyReply(t, second, &again, signedJPEG)}
			h.expect(exitOK, "", h.photo, "--for", "Dana")
			_, k2 := h.otherKeyFile()
			theirs := copyTrace(key)
			theirs.PhotoID = records.PhotoID(key, "org_another")
			foreign, _ := k2.Seal("org_another", theirs, true)
			if err := h.store.Add(foreign); err != nil {
				t.Fatal(err)
			}
			args := []string{h.photo, "--for", "Kim"}
			if c.edited {
				elsewhere := copyTrace(key)
				elsewhere.PhotoID = records.PhotoID(key, "org_elsewhere")
				data, _ := json.Marshal(elsewhere)
				args = []string{h.file("edited.jpg", append(append([]byte{}, jpeg...), 'x')), "--for", "Kim", "--photo-key-from", h.file("elsewhere.json", data)}
			}
			h.expect(exitOK, "", args...)
		})
	}
}

// Which organization the API key belongs to is known only once the copy is billed. When its records of this photo
// are on another key, the copy is still written, and its record lies beside them.
func TestCopyIsKeptBesideAnotherKeysRecords(t *testing.T) {
	key := photoKey()
	first, second := copyTrace(key), copyTrace(key)
	h := newCopyHarness(t)
	ours, _ := h.key.Seal("org_01TEST", first, true)
	second.PhotoID = records.PhotoID(key, "org_another")
	theirs, _ := h.key.Seal("org_another", second, true)
	h.api.replies = []reply{copyReply(t, first, &ours, signedJPEG), copyReply(t, second, &theirs, signedJPEG)}
	h.expect(exitOK, "", h.photo, "--for", "Dana")
	_, k2 := h.otherKeyFile()
	there := copyTrace(key)
	there.PhotoID = second.PhotoID
	foreign, _ := k2.Seal("org_another", there, true)
	if err := h.store.Add(foreign); err != nil {
		t.Fatal(err)
	}
	elsewhere := copyTrace(key)
	elsewhere.PhotoID = records.PhotoID(key, "org_elsewhere")
	data, _ := json.Marshal(elsewhere)
	m := h.expect(exitOK, "", h.file("edited.jpg", append(append([]byte{}, jpeg...), 'x')), "--for", "Kim", "--photo-key-from", h.file("elsewhere.json", data))
	if m["photoId"] != records.PhotoID(key, localOrg) {
		t.Errorf("the record is kept under %v", m["photoId"])
	}
}

// The record that lies there is of this records key, and damaged. The copy is not kept apart from it: lps says that
// the record could not be kept, and writes no copy.
func TestCopySaysThatADamagedRecordIsInTheWay(t *testing.T) {
	key := photoKey()
	first, second := copyTrace(key), copyTrace(key)
	h := newCopyHarness(t)
	ours, _ := h.key.Seal("org_01TEST", first, true)
	second.PhotoID = records.PhotoID(key, "org_another")
	theirs, _ := h.key.Seal("org_another", second, true)
	h.api.replies = []reply{copyReply(t, first, &ours, signedJPEG), copyReply(t, second, &theirs, signedJPEG)}
	h.expect(exitOK, "", h.photo, "--for", "Dana")
	there := copyTrace(key)
	there.PhotoID = second.PhotoID
	damaged, _ := h.key.Seal("org_another", there, true)
	raw := []byte(damaged.Photo)
	for i := len(raw) / 2; i < len(raw)/2+8; i++ { // still base64, and no longer what was sealed
		raw[i] = map[bool]byte{true: 'B', false: 'A'}[raw[i] == 'A']
	}
	damaged.Photo = string(raw)
	if err := h.store.Add(damaged); err != nil {
		t.Fatal(err)
	}
	elsewhere := copyTrace(key)
	elsewhere.PhotoID = records.PhotoID(key, "org_elsewhere")
	data, _ := json.Marshal(elsewhere)
	h.expect(exitInternal, "record_write_failed", h.file("edited.jpg", append(append([]byte{}, jpeg...), 'x')), "--for", "Kim", "--photo-key-from", h.file("elsewhere.json", data))
}

// The same as TestSignNewKeyLostAndThenRefusedSaysToDropTheFlag.
func TestNewCopyLostAndThenRefusedSaysToDropTheFlag(t *testing.T) {
	h := newCopyHarness(t)
	n := 0
	h.api.answer = func(r got) reply {
		if r.path == "/v1/usage" {
			return usageOf("approved")
		}
		if n++; n == 1 {
			return reply{status: 502, code: "signing_failed"}
		}
		return reply{status: 403, code: "customer_paused"}
	}
	exit := h.run("copy", h.photo, "--for", "Dana", "--new-copy", "--json")
	if _, hint := failureOf(h.json()); exit != exitAccount || !strings.Contains(hint, "without --new-copy") || strings.Contains(hint, "--new-key") {
		t.Errorf("exit %d: %q", exit, hint)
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
