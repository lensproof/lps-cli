package cli

// What lps copy keeps in the state folder. The failures this guards: a file name or an entry lets
// someone who has the photo check a guess at who a copy is for, and the way that is prevented
// loses an Idempotency-Key, so that a copy which may be billed already is billed again unasked.

import (
	"crypto/sha256"
	hexenc "encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lensproof/lps-cli/internal/journal"
	"github.com/lensproof/lps-cli/internal/records"
)

// guess is the name that an entry had before v0.5.0. Everything in it but the label is known to
// someone who has the photo.
func (h *copyHarness) guess(who string) string {
	digest := sha256.Sum256(jpeg)
	name, _ := json.Marshal([]string{"/v1/copies", hexenc.EncodeToString(digest[:]), who, "", "", ""})
	return journal.ID(h.api.srv.URL, name)
}

func (h *copyHarness) stateFiles() map[string]string {
	h.t.Helper()
	files := map[string]string{}
	list, err := os.ReadDir(h.state)
	if err != nil {
		h.t.Fatal(err)
	}
	for _, f := range list {
		text, err := os.ReadFile(filepath.Join(h.state, f.Name()))
		if err != nil {
			h.t.Fatal(err)
		}
		files[f.Name()] = string(text)
	}
	return files
}

// useNewKey gives the harness another records key, as someone does who lost theirs.
func (h *copyHarness) useNewKey() {
	h.t.Helper()
	k, err := records.NewKey()
	if err != nil {
		h.t.Fatal(err)
	}
	h.key = k
	h.vars["LPS_RECORDS_KEY"] = filepath.Join(h.t.TempDir(), "other-key.pem")
	if err := k.WriteNew(h.vars["LPS_RECORDS_KEY"]); err != nil {
		h.t.Fatal(err)
	}
}

// photosSent is the Idempotency-Key of every photo sent.
func (h *copyHarness) photosSent() (keys []string) {
	for _, r := range h.api.requests() {
		if r.path == "/v1/copies" {
			keys = append(keys, r.header.Get("Idempotency-Key"))
		}
	}
	return keys
}

func TestTheStateFolderDoesNotSayWhoACopyIsFor(t *testing.T) {
	for what, replies := range map[string][]reply{
		"a copy that was made": {copyReply(t, copyTrace(photoKey()), nil, signedJPEG)},
		"a lost answer":        {{body: signedJPEG}},
	} {
		h := newCopyHarness(t, replies...)
		h.run("copy", h.photo, "--for", label)
		entries := 0
		for name, text := range h.stateFiles() {
			if strings.HasSuffix(name, ".json") {
				entries++
			}
			if guess := h.guess(label); strings.Contains(name+text, guess) || strings.Contains(name+text, label) {
				t.Errorf("%s: %s tells who the copy is for: %s", what, name, text)
			}
		}
		if entries != 1 {
			t.Errorf("%s: %d entries, want 1", what, entries)
		}
	}
}

// An entry that an earlier lps left under the old name still holds the key of a copy that may be
// billed. It is found, used, and does not stay under that name.
func TestCopyGoesOnFromAnEntryOfAnEarlierVersion(t *testing.T) {
	for what, plain := range map[string]bool{"sealed": false, "unsealed": true} {
		h := newCopyHarness(t, reply{body: []byte(`{"status":"approved"}`)}, copyReply(t, copyTrace(photoKey()), nil, signedJPEG))
		args := []string{h.photo, "--for", label}
		if plain {
			args = append(args, "--plain-record")
		}
		old := filepath.Join(h.state, h.guess(label)+".json")
		const key = "0b9f3c1e-6f0a-4a51-9d5e-3f6f0f1f9a11"
		sent := h.now.UTC().Format("2006-01-02T15:04:05Z")
		if err := os.MkdirAll(h.state, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(old, []byte(`{"idempotencyKey":"`+key+`","exposedAt":"`+sent+`","touchedAt":"`+sent+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		h.expect(exitOK, "", args...)
		if got := h.photosSent(); len(got) != 1 || got[0] != key {
			t.Errorf("%s: sent %v, want the key that was there", what, got)
		}
		if _, err := os.Stat(old); !os.IsNotExist(err) {
			t.Errorf("%s: the old name is still there: %v", what, err)
		}
	}
}

// A copy has no --idempotency-key, so the question must not name it.
func TestCopyAsksWhenTwoOfItsKeysMayBeBilled(t *testing.T) {
	h := newCopyHarness(t, copyReply(t, copyTrace(photoKey()), nil, signedJPEG))
	at := h.now.UTC().Format("2006-01-02T15:04:05Z")
	if err := os.MkdirAll(h.state, 0o700); err != nil {
		t.Fatal(err)
	}
	sent := func(key string) string {
		return `"idempotencyKey":"` + key + `","exposedAt":"` + at + `","touchedAt":"` + at + `"`
	}
	if err := os.WriteFile(filepath.Join(h.state, h.guess(label)+".json"), []byte(`{`+sent("newer")+`,"others":[{`+sent("older")+`}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	message, hint := failureOf(h.expect(exitNeedsNewKey, "needs_new_key", h.photo, "--for", label))
	if !strings.Contains(message, "more than one Idempotency-Key") || !strings.Contains(message, "Nothing was sent") || !strings.Contains(hint, "--new-copy. That is billed") || strings.Contains(hint, "--idempotency-key") || len(h.photosSent()) != 0 {
		t.Errorf("%q %q, %d photos sent", message, hint, len(h.photosSent()))
	}
	h.expect(exitOK, "", h.photo, "--for", label, "--new-copy")
}

// With another records key, lps cannot tell who an entry is for. It must not guess.
func TestCopyAsksWhenAnEntryWasMadeWithAnotherRecordsKey(t *testing.T) {
	lost := reply{body: signedJPEG}
	made := func() reply { return copyReply(t, copyTrace(photoKey()), nil, signedJPEG) }

	t.Run("a copy that may be billed", func(t *testing.T) {
		// The rerun asks usage first, because a starter workspace bills every request.
		h := newCopyHarness(t, lost, reply{body: []byte(`{"status":"approved"}`)}, made())
		h.expect(exitTryLater, "unexpected_response", h.photo, "--for", label)
		mine := h.vars["LPS_RECORDS_KEY"]
		h.useNewKey()
		m := h.expect(exitNeedsNewKey, "needs_new_key", h.photo, "--for", label)
		message, hint := failureOf(m)
		if !strings.Contains(message, "another records key") || !strings.Contains(hint, "--new-copy") || len(h.photosSent()) != 1 {
			t.Fatalf("%q %q, %d photos sent", message, hint, len(h.photosSent()))
		}
		// With the first key it goes on as before.
		h.vars["LPS_RECORDS_KEY"] = mine
		h.expect(exitOK, "", h.photo, "--for", label)
		if sent := h.photosSent(); len(sent) != 2 || sent[0] != sent[1] {
			t.Fatalf("sent %v, want one key twice", sent)
		}
	})

	t.Run("and --new-copy is the way on", func(t *testing.T) {
		h := newCopyHarness(t, lost, made())
		h.expect(exitTryLater, "unexpected_response", h.photo, "--for", label)
		h.useNewKey()
		h.expect(exitOK, "", h.photo, "--for", label, "--new-copy")
		if sent := h.photosSent(); len(sent) != 2 || sent[0] == sent[1] {
			t.Fatalf("sent %v, want two keys", sent)
		}
	})

	t.Run("a copy that was made, and its record is gone", func(t *testing.T) {
		h := newCopyHarness(t, made())
		h.expect(exitOK, "", h.photo, "--for", label)
		h.vars["LPS_RECORDS_DIR"] = filepath.Join(t.TempDir(), "records")
		h.useNewKey()
		h.expect(exitNeedsNewKey, "needs_new_key", h.photo, "--for", label)
		if len(h.photosSent()) != 1 {
			t.Fatal("the photo was sent again")
		}
	})

	t.Run("a sealed entry and --plain-record", func(t *testing.T) {
		h := newCopyHarness(t, lost)
		h.expect(exitTryLater, "unexpected_response", h.photo, "--for", label)
		h.expect(exitNeedsNewKey, "needs_new_key", h.photo, "--for", label, "--plain-record")
		if len(h.photosSent()) != 1 {
			t.Fatal("the photo was sent again")
		}
	})
}

// Another person's copy of the same photo is not in the way, whatever became of the first.
func TestCopyForAnotherPersonIsNotHeldUp(t *testing.T) {
	h := newCopyHarness(t, reply{body: signedJPEG}, copyReply(t, copyTrace(photoKey()), nil, signedJPEG))
	h.expect(exitTryLater, "unexpected_response", h.photo, "--for", label)
	h.expect(exitOK, "", h.photo, "--for", "Sam")
	if sent := h.photosSent(); len(sent) != 2 || sent[0] == sent[1] {
		t.Fatalf("sent %v, want two keys", sent)
	}
}

// keyFile writes another records key and gives its path.
func (h *copyHarness) keyFile() string {
	h.t.Helper()
	k, err := records.NewKey()
	if err != nil {
		h.t.Fatal(err)
	}
	path := filepath.Join(h.t.TempDir(), "key.pem")
	if err := k.WriteNew(path); err != nil {
		h.t.Fatal(err)
	}
	return path
}

// copies answers each photo sent with the next reply, and usage with an approved organization.
func (h *copyHarness) copies(replies ...reply) {
	h.api.answer = func(r got) reply {
		if r.path != "/v1/copies" {
			return reply{body: []byte(`{"status":"approved"}`)}
		}
		if len(replies) == 0 {
			return reply{status: 400, code: "one_photo_too_many"}
		}
		next := replies[0]
		replies = replies[1:]
		return next
	}
}

// No order of keys and flags may send a second Idempotency-Key for a copy that may be billed.
func TestNoSwitchOfKeysBillsACopyTwice(t *testing.T) {
	refused, lost := reply{status: 402, code: "credit_limit_reached"}, reply{body: signedJPEG}
	made := func(key []byte) reply { return copyReply(t, copyTrace(key), nil, signedJPEG) }

	t.Run("refused with one key, lost with another", func(t *testing.T) {
		h := newCopyHarness(t)
		h.copies(refused, lost, made(photoKey()))
		k2 := h.keyFile()
		h.run("copy", h.photo, "--for", label)
		h.expect(exitTryLater, "unexpected_response", h.photo, "--for", label, "--key-file", k2)
		h.expect(exitNeedsNewKey, "needs_new_key", h.photo, "--for", label)
		h.expect(exitOK, "", h.photo, "--for", label, "--key-file", k2)
		if sent := h.photosSent(); len(sent) != 3 || sent[1] != sent[2] {
			t.Fatalf("sent %v", sent)
		}
	})

	t.Run("refused sealed, lost unsealed", func(t *testing.T) {
		for range 12 { // the two entries have names in a random order
			h := newCopyHarness(t)
			h.copies(refused, lost, made(photoKey()))
			h.run("copy", h.photo, "--for", label)
			h.expect(exitTryLater, "unexpected_response", h.photo, "--for", label, "--plain-record")
			h.expect(exitOK, "", h.photo, "--for", label)
			if sent := h.photosSent(); len(sent) != 3 || sent[1] != sent[2] {
				t.Fatalf("sent %v", sent)
			}
		}
	})

	t.Run("made, its record lost, and a copy for someone else since", func(t *testing.T) {
		h := newCopyHarness(t)
		h.copies(made(photoKey()), made(photoKey()))
		h.expect(exitOK, "", h.photo, "--for", label)
		h.vars["LPS_RECORDS_DIR"] = filepath.Join(t.TempDir(), "records")
		h.useNewKey()
		h.expect(exitNeedsNewKey, "needs_new_key", h.photo, "--for", "Sam")
		h.expect(exitOK, "", h.photo, "--for", "Sam", "--new-copy")
		h.expect(exitNeedsNewKey, "needs_new_key", h.photo, "--for", label)
	})

	t.Run("lost, then the records key is rotated", func(t *testing.T) {
		key := photoKey()
		h := newCopyHarness(t)
		h.copies(made(key), lost, made(key), made(key))
		h.expect(exitOK, "", h.photo, "--for", "Sam")
		h.expect(exitTryLater, "unexpected_response", h.photo, "--for", label)
		k2 := h.keyFile()
		if got := h.run("records", "rotate", "--to-key", k2); got != exitOK {
			t.Fatalf("rotate: exit %d: %s", got, h.stderr.String())
		}
		if !strings.Contains(h.stderr.String(), "2 copies in the state folder were moved") {
			t.Errorf("rotate does not say what it moved: %s", h.stderr.String())
		}
		// Someone else's copy is not held up, and the lost one goes on with its key.
		h.expect(exitOK, "", h.photo, "--for", "Kim", "--key-file", k2)
		h.expect(exitOK, "", h.photo, "--for", label, "--key-file", k2)
		if sent := h.photosSent(); len(sent) != 4 || sent[1] != sent[3] {
			t.Fatalf("sent %v", sent)
		}
		h.expect(exitNeedsNewKey, "copy_exists", h.photo, "--for", label, "--key-file", k2)
	})

	t.Run("lost, then made anew unsealed", func(t *testing.T) {
		h := newCopyHarness(t)
		h.copies(lost, made(photoKey()))
		h.expect(exitTryLater, "unexpected_response", h.photo, "--for", label)
		h.expect(exitOK, "", h.photo, "--for", label, "--plain-record", "--new-copy")
		h.expect(exitNeedsNewKey, "copy_exists", h.photo, "--for", label)
	})

	t.Run("lost, made anew with another key, then rotated", func(t *testing.T) {
		h := newCopyHarness(t)
		h.copies(lost, made(photoKey()))
		h.expect(exitTryLater, "unexpected_response", h.photo, "--for", label)
		k2 := h.keyFile()
		h.expect(exitOK, "", h.photo, "--for", label, "--key-file", k2, "--new-copy")
		if got := h.run("records", "rotate", "--to-key", k2); got != exitOK {
			t.Fatalf("rotate: exit %d: %s", got, h.stderr.String())
		}
		h.expect(exitNeedsNewKey, "copy_exists", h.photo, "--for", label, "--key-file", k2)
	})

	t.Run("the first copy ever is lost, then rotated without a record", func(t *testing.T) {
		for what, remove := range map[string]bool{"an empty folder": false, "no folder": true} {
			h := newCopyHarness(t)
			h.copies(lost, made(photoKey()))
			h.expect(exitTryLater, "unexpected_response", h.photo, "--for", label)
			if remove {
				if err := os.RemoveAll(h.store.Dir); err != nil {
					t.Fatal(err)
				}
			}
			k2 := h.keyFile()
			got := h.run("records", "rotate", "--json", "--to-key", k2)
			m := h.json()
			if message, hint := failureOf(m); got != exitRefused || m["copiesMoved"] != 1.0 || !strings.Contains(message, "1 copy") || !strings.Contains(hint, "the same command again") {
				t.Fatalf("%s: exit %d: %v", what, got, m)
			}
			h.expect(exitOK, "", h.photo, "--for", label, "--key-file", k2)
			if sent := h.photosSent(); len(sent) != 2 || sent[0] != sent[1] {
				t.Fatalf("%s: sent %v", what, sent)
			}
		}
	})

	t.Run("lost by an earlier version, after this one was refused", func(t *testing.T) {
		h := newCopyHarness(t)
		h.copies(refused, made(photoKey()))
		h.run("copy", h.photo, "--for", label)
		const key = "0b9f3c1e-6f0a-4a51-9d5e-3f6f0f1f9a11"
		sent := h.now.UTC().Format("2006-01-02T15:04:05Z")
		if err := os.WriteFile(filepath.Join(h.state, h.guess(label)+".json"), []byte(`{"idempotencyKey":"`+key+`","exposedAt":"`+sent+`","touchedAt":"`+sent+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		h.expect(exitOK, "", h.photo, "--for", label)
		if got := h.photosSent(); len(got) != 2 || got[1] != key {
			t.Fatalf("sent %v, want %s last", got, key)
		}
	})
}

// The way on has to be in the answer: which records key, and which damaged file.
func TestCopySaysWhatIsInTheWay(t *testing.T) {
	h := newCopyHarness(t, reply{body: signedJPEG})
	h.expect(exitTryLater, "unexpected_response", h.photo, "--for", label)
	first := h.key.ID()
	h.useNewKey()
	m := h.expect(exitNeedsNewKey, "needs_new_key", h.photo, "--for", label)
	if message, _ := failureOf(m); !strings.Contains(message, first) || m["recordsKeyId"] != first {
		t.Errorf("the other key %s is not named: %v", first, m)
	}
	var damaged string
	for name := range h.stateFiles() {
		if strings.HasSuffix(name, ".json") {
			damaged = filepath.Join(h.state, name)
		}
	}
	if err := os.WriteFile(damaged, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if message, _ := failureOf(h.expect(exitNeedsNewKey, "needs_new_key", h.photo, "--for", "Sam")); !strings.Contains(message, damaged) {
		t.Errorf("the damaged file is not named: %q", message)
	}
}

// A rotation that leaves an unfinished copy under the old key must not say that it is done.
func TestRotateSaysWhenItCannotReachTheStateFolder(t *testing.T) {
	h := newCopyHarness(t, copyReply(t, copyTrace(photoKey()), nil, signedJPEG))
	h.expect(exitOK, "", h.photo, "--for", label)
	h.vars["LPS_STATE_DIR"] = h.file("not-a-folder", nil)
	k2 := h.keyFile()
	for range 2 {
		if got := h.run("records", "rotate", "--json", "--to-key", k2); got != exitUsage || errCode(h.json()) != "journal_unavailable" {
			t.Fatalf("exit %d: %s", got, h.stdout.String())
		}
		if message, _ := failureOf(h.json()); !strings.Contains(message, "records here are sealed to the new key") {
			t.Fatalf("message = %q", message)
		}
	}
	dir := h.vars["LPS_RECORDS_DIR"]
	h.vars["LPS_RECORDS_DIR"] = filepath.Join(h.dir, "missing")
	h.run("records", "rotate", "--json", "--to-key", k2)
	if message, _ := failureOf(h.json()); errCode(h.json()) != "journal_unavailable" || strings.Contains(message, "records here are sealed") {
		t.Fatalf("there are no records, and the message = %q", message)
	}
	h.vars["LPS_RECORDS_DIR"] = dir
	h.vars["LPS_STATE_DIR"] = h.state
	if got := h.run("records", "rotate", "--json", "--to-key", k2); got != exitOK {
		t.Fatalf("running it again: exit %d: %s", got, h.stdout.String())
	}
	h.expect(exitNeedsNewKey, "copy_exists", h.photo, "--for", label, "--key-file", k2)
}

// recordOf writes a record with the photo key, for --photo-key-from.
func (h *copyHarness) recordOf(key []byte) string {
	h.t.Helper()
	data, err := json.Marshal(copyTrace(key))
	if err != nil {
		h.t.Fatal(err)
	}
	return h.file("record.json", data)
}

// Without its records lps does not know the photo any more. The state folder still knows that the
// copy was made, with or without --photo-key-from.
func TestCopyAsksAfterADeleteAlsoWithAnotherPhotoKeyFrom(t *testing.T) {
	for _, form := range [][]string{nil, {"--plain-record"}} {
		for _, first := range []bool{false, true} { // whether the first copy has the flag
			key := photoKey()
			h := newCopyHarness(t)
			h.copies(sameKeyReplies(t, key, 3)...)
			from := []string{"--photo-key-from", h.recordOf(key)}
			copyFor := func(who string, flag bool, more ...string) []string {
				args := append([]string{h.photo, "--for", who}, form...)
				if flag {
					args = append(args, from...)
				}
				return append(args, more...)
			}
			made := h.expect(exitOK, "", copyFor("Dana", first)...)
			if code := h.run("records", "delete", "--yes", made["photoId"].(string)); code != exitOK {
				t.Fatal(code, h.stderr.String())
			}
			h.expect(exitNeedsNewKey, "copy_exists", copyFor("Dana", !first)...)
			if n := len(h.photosSent()); n != 1 {
				t.Fatalf("%v, first with the flag %v: %d copies were sent", form, first, n)
			}
			// --new-copy is the way on, and someone else has no copy yet.
			h.expect(exitOK, "", copyFor("Dana", !first, "--new-copy")...)
			h.expect(exitOK, "", copyFor("Sam", !first)...)
		}
	}
}

// A copy that was lost can still be had without a charge, by the command that asked for it.
func TestCopySaysHowToGetALostCopyWithAnotherPhotoKeyFrom(t *testing.T) {
	for _, first := range []bool{false, true} {
		key := photoKey()
		h := newCopyHarness(t)
		h.copies(append([]reply{{status: 200, body: []byte("cut off")}}, sameKeyReplies(t, key, 1)...)...)
		without := []string{h.photo, "--for", "Dana"}
		with := []string{h.photo, "--for", "Dana", "--photo-key-from", h.recordOf(key)}
		lost, other, way := without, with, "the same command without --photo-key-from"
		if first {
			lost, other, way = with, without, "the same command with the --photo-key-from that was given then"
		}
		h.expect(exitTryLater, "unexpected_response", lost...)
		h.expect(exitNeedsNewKey, "needs_new_key", other...)
		if said := h.stdout.String(); !strings.Contains(said, way) || !strings.Contains(said, "--new-copy") || strings.Contains(said, "more than a day ago") {
			t.Errorf("first with the flag %v: %s", first, said)
		}
		// A day later the key is no way on any more, so the hint does not send anyone round in a circle.
		sent := h.now
		h.now = sent.Add(25 * time.Hour)
		h.expect(exitNeedsNewKey, "needs_new_key", other...)
		if said := h.stdout.String(); strings.Contains(said, way) || !strings.Contains(said, "lps usage") {
			t.Errorf("first with the flag %v, a day later: %s", first, said)
		}
		h.now = sent
		h.expect(exitOK, "", lost...)
		if keys := h.photosSent(); len(keys) != 2 || keys[0] != keys[1] {
			t.Errorf("first with the flag %v: sent with the keys %v", first, keys)
		}
	}
}

// The entry of a copy with --photo-key-from also says which copy it is without it, and that can be
// guessed at from the photo alone.
func TestTheStateFolderDoesNotSayWhoACopyWithPhotoKeyFromIsFor(t *testing.T) {
	key := photoKey()
	h := newCopyHarness(t, sameKeyReplies(t, key, 1)...)
	h.expect(exitOK, "", h.photo, "--for", label, "--photo-key-from", h.recordOf(key))
	for name, text := range h.stateFiles() {
		if strings.Contains(name+text, h.guess(label)) || strings.Contains(name+text, label) {
			t.Errorf("%s tells who the copy is for: %s", name, text)
		}
	}
}
