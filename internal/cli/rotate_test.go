package cli

// Ways lps records rotate, and a records folder in the middle of one, can hurt a user:
//   - It exits 0 while something is still on the old key, so the old key is thrown away.
//   - It prints a private key, a photo key or a copy's name, or sends something.
//   - It changes or creates something before both key files have passed their checks.
//   - It stops half way and does not say that the records are whole and what to run.
//   - What was refused or saved under the old key cannot be saved or traced afterwards.
//   - A rotation runs while lps copy is waiting for its billed answer, and the copy is then
//     not written.
//   - A rotation puts back a record that lps records delete removed.
//   - In a half rotated folder lps copy cannot read who has a copy, and bills a second one.
//   - After a rotation lps copy still takes the old key, and that copy's record stays behind on it.
//   - lps copy refuses a key that is in use, because of a rotation that did not end or was turned back.
//   - lps copy takes a key whose records have all moved on, because what another key holds is
//     still here.

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	hexenc "encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lensproof/lps-cli/internal/api"
	"github.com/lensproof/lps-cli/internal/records"
)

// storeBytes is every sealed file of a store and every other, by its path, without the locks.
func storeBytes(t *testing.T, store records.Store) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(store.Dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "locks" {
				return fs.SkipDir
			}
			return nil
		}
		data, err := os.ReadFile(path)
		files[path] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// holdStore takes the store as a running rotation does.
func holdStore(t *testing.T, store records.Store) (release func()) {
	t.Helper()
	release, err := store.HoldStore(context.Background(), func() {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	return release
}

// storeIsFree says whether a rotation could start now.
func storeIsFree(t *testing.T, store records.Store) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	release, err := store.HoldStore(ctx, func() {})
	if err == nil {
		release()
	}
	return err == nil
}

// failureOf is the message and hint of an error answer.
func failureOf(m map[string]any) (message, hint string) {
	e, _ := m["error"].(map[string]any)
	message, _ = e["message"].(string)
	hint, _ = e["hint"].(string)
	return message, hint
}

func waits(m map[string]any) (n int) {
	notices, _ := m["notices"].([]any)
	for _, note := range notices {
		if strings.HasPrefix(note.(string), "Waiting") {
			n++
		}
	}
	return n
}

// holdRequest keeps the next request unanswered until release is called. The test's cleanup
// releases it too, so that a failed test cannot leave the server waiting.
func holdRequest(t *testing.T, api *fakeAPI) (arrived chan struct{}, release func()) {
	arrived, answer := make(chan struct{}), make(chan struct{})
	release = sync.OnceFunc(func() { close(answer) })
	t.Cleanup(release)
	api.before = func() {
		close(arrived)
		<-answer
	}
	return arrived, release
}

func TestCopyAndDeleteChangeNothingWhileARotationHoldsTheRecords(t *testing.T) {
	key := photoKey()
	h := newCopyHarness(t, copyReply(t, copyTrace(key), nil, signedJPEG), copyReply(t, copyTrace(key), nil, signedJPEG))
	photoID := h.expect(exitOK, "", h.photo, "--for", label)["photoId"].(string)
	before := storeBytes(t, h.store)
	release := holdStore(t, h.store)

	m := h.expect(exitTryLater, "records_busy", h.photo, "--for", "Sam", "--timeout", "300ms")
	if message, _ := failureOf(m); !strings.HasSuffix(message, "Nothing was sent.") || waits(m) != 1 {
		t.Errorf("copy: %v", m)
	}
	if len(h.api.requests()) != 1 || len(h.outputs()) != 1 {
		t.Fatal("a copy was sent or written")
	}

	for _, typed := range []bool{false, true} {
		args := []string{"records", "delete", photoID, "--timeout", "300ms"}
		if typed {
			h.stdinTTY, h.stdin = true, "y\n"
		} else {
			args = append(args, "--yes", "--json")
		}
		if code := h.run(args...); code != exitTryLater {
			t.Fatalf("%v: exit %d\n%s%s", args, code, h.stdout.String(), h.stderr.String())
		}
		out := h.stdout.String() + h.stderr.String()
		if !strings.Contains(out, "Nothing was deleted.") || strings.Count(out, "Waiting") != 1 {
			t.Errorf("%v: %s", args, out)
		}
		// The question comes first: nobody is kept waiting to be asked.
		if typed && strings.Index(out, "[y/N]") > strings.Index(out, "Waiting") {
			t.Errorf("waited before asking: %s", out)
		}
		if !maps.Equal(before, storeBytes(t, h.store)) {
			t.Fatal("a record was deleted beside the rotation")
		}
	}
	// A no is answered at once, held or not.
	h.stdin = "n\n"
	if code := h.run("records", "delete", photoID, "--timeout", "300ms"); code != exitOK || strings.Contains(h.stderr.String(), "Waiting") {
		t.Fatalf("exit %d\n%s", code, h.stderr.String())
	}

	release()
	h.expect(exitOK, "", h.photo, "--for", "Sam")
	if code := h.run("records", "delete", photoID, "--yes"); code != exitOK {
		t.Fatalf("exit %d\n%s", code, h.stderr.String())
	}
}

// A later copy of a photo lets the lock of its file go before it sends, and keeps the store's.
func TestCopyHoldsTheRecordsUntilItsOwnRecordIsKept(t *testing.T) {
	key := photoKey()
	for _, later := range []bool{false, true} {
		h := newCopyHarness(t, copyReply(t, copyTrace(key), nil, signedJPEG), copyReply(t, copyTrace(key), nil, signedJPEG))
		if later {
			h.expect(exitOK, "", h.photo, "--for", "Sam")
		}
		if err := h.store.Prepare(); err != nil {
			t.Fatal(err)
		}
		arrived, release := holdRequest(t, h.api)
		done := make(chan int, 1)
		go func() { done <- h.run("copy", h.photo, "--for", label, "--json") }()
		select {
		case <-arrived:
		case <-time.After(10 * time.Second):
			t.Fatal("the request never arrived")
		}
		free := storeIsFree(t, h.store)
		digest := sha256.Sum256(jpeg)
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		unlockPhoto, err := h.store.Lock(ctx, hexenc.EncodeToString(digest[:]), func() {})
		cancel()
		if err == nil {
			unlockPhoto()
		}
		release()
		if code := <-done; code != exitOK {
			t.Fatalf("copy: exit %d\n%s", code, h.stdout.String())
		}
		if free {
			t.Errorf("later copy %v: a rotation could start while the billed request was out", later)
		}
		if later != (err == nil) {
			t.Fatalf("later copy %v: the lock of the file was %v, so this test no longer covers its early release", later, err)
		}
		if !storeIsFree(t, h.store) {
			t.Error("the store is still held after the copy")
		}
	}
}

// A rotation that was stopped leaves some files on each key. lps copy must not take a label it
// cannot read for another person's.
func TestCopyInAHalfRotatedFolderSendsNothing(t *testing.T) {
	for _, moved := range []string{"the photo", "the label"} {
		key := photoKey()
		h := newCopyHarness(t, copyReply(t, copyTrace(key), nil, signedJPEG), copyReply(t, copyTrace(key), nil, signedJPEG))
		m := h.expect(exitOK, "", h.photo, "--for", label)
		dir := filepath.Join(h.store.Dir, m["photoId"].(string))
		photoFile, labelFile := filepath.Join(dir, "photo.json"), filepath.Join(dir, m["copyId"].(string)+".label")
		old := storeBytes(t, h.store)

		next, err := records.NewKey()
		if err != nil {
			t.Fatal(err)
		}
		nextFile := filepath.Join(h.dir, "next-key.pem")
		if err := next.WriteNew(nextFile); err != nil {
			t.Fatal(err)
		}
		if _, err := h.store.Rotate(context.Background(), h.key, next); err != nil {
			t.Fatal(err)
		}
		// One that was stopped has not noted that the old key was replaced.
		if err := os.RemoveAll(filepath.Join(h.store.Dir, "replaced")); err != nil {
			t.Fatal(err)
		}
		back := labelFile
		if moved == "the label" {
			back = photoFile
		}
		if err := os.WriteFile(back, []byte(old[back]), 0o600); err != nil {
			t.Fatal(err)
		}
		// The journal would refuse on its own for a while. The records have to, for good.
		if err := os.RemoveAll(h.state); err != nil {
			t.Fatal(err)
		}

		oldFile := h.vars["LPS_RECORDS_KEY"]
		for _, keyFile := range []string{oldFile, nextFile} {
			for _, who := range []string{label, "Sam"} {
				m := h.expect(exitRefused, "record_other_key", h.photo, "--for", who, "--key-file", keyFile)
				// The key that opens the photo is stopped at the label, and told what to do.
				if readsPhoto := (keyFile == nextFile) == (moved == "the photo"); readsPhoto {
					if _, hint := failureOf(m); !strings.Contains(hint, "lps records rotate") || !strings.Contains(hint, "--new-copy") || !strings.Contains(hint, "billed") {
						t.Errorf("%s moved: hint %q", moved, hint)
					}
				}
				if n := len(h.api.requests()); n != 1 {
					t.Fatalf("%s moved, key %s, for %q: sent %d requests", moved, filepath.Base(keyFile), who, n)
				}
			}
		}
		// Asked for, a new copy is still made.
		if moved == "the photo" {
			h.expect(exitOK, "", h.photo, "--for", label, "--key-file", nextFile, "--new-copy")
		}
	}
}

// rotateHarness is a records folder with a key, and a second key to move it to.
type rotateHarness struct {
	*recordsHarness
	next     *records.Key
	nextFile string
	traces   []records.Trace
}

func newKeyFile(t *testing.T, path string) *records.Key {
	t.Helper()
	k, err := records.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	if err := k.WriteNew(path); err != nil {
		t.Fatal(err)
	}
	return k
}

func newRotateHarness(t *testing.T) *rotateHarness {
	h := &rotateHarness{recordsHarness: newRecordsHarness(t)}
	h.vars["LPS_RECORDS_KEY"] = h.keyFile
	h.nextFile = filepath.Join(h.dir, "next-key.pem")
	h.next = newKeyFile(t, h.nextFile)
	return h
}

// add keeps one more sealed photo with a labelled copy, sealed to key.
func (h *rotateHarness) add(key *records.Key, who string) records.Record {
	h.t.Helper()
	b := make([]byte, 64)
	rand.Read(b)
	trace := h.trace
	trace.Key, trace.Name = base64.StdEncoding.EncodeToString(b[:32]), hexenc.EncodeToString(b[32:])
	h.traces = append(h.traces, trace)
	r, err := key.Seal("org_01TEST", trace, true)
	if err != nil {
		h.t.Fatal(err)
	}
	l, err := key.SealLabel(r.PhotoID, r.CopyID, who)
	if err != nil {
		h.t.Fatal(err)
	}
	for _, err := range []error{h.store.Add(r), h.store.AddLabel(l)} {
		if err != nil {
			h.t.Fatal(err)
		}
	}
	return r
}

func (h *rotateHarness) labelFile(r records.Record) string {
	return filepath.Join(h.store.Dir, r.PhotoID, r.CopyID+".label")
}

func (h *rotateHarness) noSecretsPrinted() {
	h.t.Helper()
	out := h.stdout.String() + h.stderr.String()
	for what, path := range map[string]string{"old": h.keyFile, "new": h.nextFile} {
		if data, err := os.ReadFile(path); err == nil && strings.Contains(out, strings.Split(string(data), "\n")[1][:40]) {
			h.t.Errorf("the %s private key was printed:\n%s", what, out)
		}
	}
	for _, trace := range append(h.traces, h.trace) {
		if strings.Contains(out, trace.Key) || strings.Contains(out, trace.Name) {
			h.t.Errorf("a photo key or a copy's name was printed:\n%s", out)
		}
	}
}

func (h *rotateHarness) rotate(exit int, code string, args ...string) map[string]any {
	h.t.Helper()
	got := h.run(append([]string{"records", "rotate", "--to-key", h.nextFile, "--json"}, args...)...)
	m := h.json()
	if got != exit || errCode(m) != code {
		h.t.Fatalf("rotate %v: exit %d %q, want %d %q\n%s", args, got, errCode(m), exit, code, h.stdout.String())
	}
	if h.stderr.Len() != 0 {
		h.t.Errorf("rotate %v: stderr under --json: %s", args, h.stderr.String())
	}
	h.noSecretsPrinted()
	return m
}

// counts is the four counts of a rotation's answer.
func counts(t *testing.T, m map[string]any) [4]float64 {
	t.Helper()
	var n [4]float64
	for i, field := range []string{"photosSealed", "labelsSealed", "alreadySealed", "plainLeftOut"} {
		v, ok := m[field].(float64)
		if !ok {
			t.Fatalf("no %s in %v", field, m)
		}
		n[i] = v
	}
	return n
}

func TestRotateSealsEveryRecordAgainAndSaysWhatToDoNext(t *testing.T) {
	h := newRotateHarness(t)
	h.stored("Ana Reyes")
	h.add(h.key, "Ben Cruz")
	plain := h.trace
	plain.PhotoID = strings.Repeat("9a", 16)
	if err := h.store.AddPlain(plain); err != nil {
		t.Fatal(err)
	}

	m := h.rotate(exitOK, "")
	if m["action"] != "rotate" || m["folder"] != h.store.Dir || m["fromKeyId"] != h.key.ID() || m["toKeyId"] != h.next.ID() {
		t.Fatalf("%v", m)
	}
	if got := counts(t, m); got != [4]float64{2, 2, 0, 1} {
		t.Fatalf("counts %v", got)
	}
	if skipped, ok := m["skipped"].([]any); !ok || len(skipped) != 0 {
		t.Fatalf("skipped is %v, want an empty list", m["skipped"])
	}
	labels := func(keyFile string) (found []string) {
		h.run("records", "list", "--json", "--key-file", keyFile)
		for _, row := range h.json()["records"].([]any) {
			if label, ok := row.(map[string]any)["label"].(string); ok {
				found = append(found, label)
			}
		}
		slices.Sort(found)
		return found
	}
	if got := labels(h.nextFile); !slices.Equal(got, []string{"Ana Reyes", "Ben Cruz"}) {
		t.Errorf("with the new key: %q", got)
	}
	if got := labels(h.keyFile); len(got) != 0 {
		t.Errorf("with the old key: %q", got)
	}

	// Run again, and nothing is left to do.
	if got := counts(t, h.rotate(exitOK, "")); got != [4]float64{0, 0, 4, 1} {
		t.Fatalf("counts %v", got)
	}

	// For a person: no data on stdout, and on stderr what to do with the two key files.
	named := filepath.Join(h.dir, "third\x1b[31m.pem")
	newKeyFile(t, named)
	if code := h.run("records", "rotate", "--key-file", h.nextFile, "--to-key", named); code != exitOK {
		t.Fatalf("exit %d\n%s", code, h.stderr.String())
	}
	text := h.stderr.String()
	if h.stdout.Len() != 0 || strings.ContainsRune(text, 0x1b) {
		t.Errorf("stdout %q, stderr %q", h.stdout.String(), text)
	}
	for _, want := range []string{"2 photo", "2 label", "LPS_RECORDS_KEY", api.Printable(named), "Keep " + h.nextFile, "saved with Lens Proof", "exports", "backups"} {
		if !strings.Contains(text, want) {
			t.Errorf("stderr lacks %q:\n%s", want, text)
		}
	}
	h.noSecretsPrinted()
}

func TestRotateChecksItsKeysBeforeItTouchesTheFolder(t *testing.T) {
	h := newRotateHarness(t)
	h.stored("Ana")
	before := storeBytes(t, h.store)
	data := []byte(h.read(h.keyFile))
	again := h.file("copy-of-old.pem", nil)
	shared := filepath.Join(h.dir, "shared.pem")
	newKeyFile(t, shared)
	for _, err := range []error{os.WriteFile(again, data, 0o600), os.Chmod(again, 0o600), os.Chmod(shared, 0o644)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	missing := filepath.Join(h.dir, "nowhere.pem")
	cases := []struct {
		name, code, says string
		exit             int
		args             []string
		oldKey           string // LPS_RECORDS_KEY, "-" for none
	}{
		{name: "no --to-key", exit: exitUsage, code: "usage", says: "--to-key"},
		{name: "the same file", exit: exitUsage, code: "usage", says: "--key-file", args: []string{"--to-key", h.keyFile}},
		{name: "the same key", exit: exitUsage, code: "usage", says: "--key-file", args: []string{"--to-key", again}},
		{name: "no old key", exit: exitUsage, code: "no_records_key", says: "old key", args: []string{"--to-key", h.nextFile}, oldKey: "-"},
		{name: "old key missing", exit: exitRefused, code: "key_file_unreadable", says: "old key", args: []string{"--to-key", h.nextFile}, oldKey: missing},
		{name: "old key shared", exit: exitRefused, code: "key_file_shared", says: "old key", args: []string{"--to-key", h.nextFile, "--key-file", shared}},
		{name: "new key missing", exit: exitRefused, code: "key_file_unreadable", says: "new key", args: []string{"--to-key", missing}},
		{name: "new key shared", exit: exitRefused, code: "key_file_shared", says: "new key", args: []string{"--to-key", shared}},
		{name: "new key not a key", exit: exitRefused, code: "key_file_unreadable", says: "new key", args: []string{"--to-key", h.file("x.pem", nil)}},
		{name: "an argument", exit: exitUsage, code: "usage", args: []string{"x", "--to-key", h.nextFile}},
		{name: "--yes", exit: exitUsage, code: "usage", args: []string{"--to-key", h.nextFile, "--yes"}},
		{name: "--remote", exit: exitUsage, code: "usage", args: []string{"--to-key", h.nextFile, "--remote"}},
	}
	os.Chmod(filepath.Join(h.dir, "x.pem"), 0o600)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			outer := h.t
			h.t = t
			defer func() { h.t = outer }()
			h.vars["LPS_RECORDS_KEY"] = h.keyFile
			switch c.oldKey {
			case "-":
				delete(h.vars, "LPS_RECORDS_KEY")
			case "":
			default:
				h.vars["LPS_RECORDS_KEY"] = c.oldKey
			}
			m := h.expect(c.exit, c.code, append([]string{"records", "rotate"}, c.args...)...)
			if message, hint := failureOf(m); !strings.Contains(message+" "+hint, c.says) {
				t.Errorf("says %q %q, want %q", message, hint, c.says)
			}
			if !maps.Equal(before, storeBytes(t, h.store)) {
				t.Fatal("a record changed")
			}
			if _, err := os.Stat(filepath.Join(h.store.Dir, "locks")); err == nil {
				t.Fatal("the folder was touched")
			}
		})
	}
}

// A mistyped folder, or a disk that is not mounted, looks like a folder with nothing in it. Exit 0
// there would say that the records are on the new key.
func TestRotateThatFindsNoSealedRecordsIsNotDone(t *testing.T) {
	h := newRotateHarness(t)
	parent := filepath.Join(h.dir, "nowhere")
	missing := filepath.Join(parent, "records")
	h.vars["LPS_RECORDS_DIR"] = missing
	m := h.rotate(exitRefused, "record_not_found")
	if message, _ := failureOf(m); counts(t, m) != [4]float64{} || !strings.Contains(message, missing) {
		t.Fatalf("%v", m)
	}
	if _, err := os.Stat(parent); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("a folder was made")
	}

	h.vars["LPS_RECORDS_DIR"] = h.store.Dir
	if err := os.MkdirAll(h.store.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	h.rotate(exitRefused, "record_not_found")
	if err := h.store.AddPlain(h.trace); err != nil {
		t.Fatal(err)
	}
	if got := counts(t, h.rotate(exitRefused, "record_not_found")); got != [4]float64{0, 0, 0, 1} {
		t.Fatalf("counts %v", got)
	}

	// With one sealed record it is done, and it stays done when run again.
	h.add(h.key, "Ana")
	h.rotate(exitOK, "")
	h.rotate(exitOK, "")
}

// A records folder that is a link to a disk that is not there is not an empty one: saying so
// would let the old key be thrown away.
func TestRotateOfAFolderItCannotReachIsNotDone(t *testing.T) {
	h := newRotateHarness(t)
	away, link := filepath.Join(h.dir, "unmounted", "records"), filepath.Join(h.dir, "records-link")
	if err := os.Symlink(away, link); err != nil {
		t.Fatal(err)
	}
	h.vars["LPS_RECORDS_DIR"] = link
	h.rotate(exitRefused, "records_folder_unusable")
	if _, err := os.Lstat(filepath.Dir(away)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("a folder was made")
	}

	// A link to a folder that is there is that folder.
	h.vars["LPS_RECORDS_DIR"] = h.store.Dir
	h.add(h.key, "Ana")
	there := filepath.Join(h.dir, "records-there")
	if err := os.Symlink(h.store.Dir, there); err != nil {
		t.Fatal(err)
	}
	h.vars["LPS_RECORDS_DIR"] = there
	if got := counts(t, h.rotate(exitOK, "")); got != [4]float64{1, 1, 0, 0} {
		t.Fatalf("counts %v", got)
	}
}

// skippedParts is each row of "skipped" as "photo copy keyId code".
func skippedParts(t *testing.T, m map[string]any) (parts []string) {
	t.Helper()
	list, ok := m["skipped"].([]any)
	if !ok {
		t.Fatalf("no skipped in %v", m)
	}
	for _, row := range list {
		r := row.(map[string]any)
		copyID, has := r["copyId"]
		if !has {
			copyID = "-"
		}
		parts = append(parts, fmt.Sprint(r["photoId"], " ", copyID, " ", r["keyId"], " ", r["code"]))
	}
	slices.Sort(parts)
	return parts
}

func TestRotateNeverExitsDoneWhileAPartStaysBehind(t *testing.T) {
	h := newRotateHarness(t)
	h.add(h.key, "Ana")
	third := newKeyFile(t, filepath.Join(h.dir, "third.pem"))
	b := h.add(third, "Ben")

	m := h.rotate(exitRefused, "record_other_key")
	if got := counts(t, m); got != [4]float64{1, 1, 0, 0} {
		t.Fatalf("counts %v", got)
	}
	want := []string{b.PhotoID + " - " + third.ID() + " record_other_key", b.PhotoID + " " + b.CopyID + " " + third.ID() + " record_other_key"}
	slices.Sort(want)
	if got := skippedParts(t, m); !slices.Equal(got, want) {
		t.Fatalf("skipped %q", got)
	}
	message, hint := failureOf(m)
	if !strings.Contains(message, "2 records") || !strings.Contains(hint, "--key-file") {
		t.Errorf("%q %q", message, hint)
	}
	if m["action"] != "rotate" || m["folder"] != h.store.Dir || m["toKeyId"] != h.next.ID() {
		t.Errorf("the answer lacks what was done: %v", m)
	}
	// What the hint says to do finishes it.
	if got := counts(t, h.rotate(exitOK, "", "--key-file", filepath.Join(h.dir, "third.pem"))); got != [4]float64{1, 1, 2, 0} {
		t.Fatalf("counts %v", got)
	}

	// Every reason has its own code, and a person is told each part.
	c := h.add(h.key, "Cyn")
	d := h.add(h.key, "Dee")
	var forged records.Label
	json.Unmarshal([]byte(h.read(h.labelFile(c))), &forged)
	forged.KeyID = "\x1b[31mbad"
	data, _ := json.Marshal(forged)
	os.WriteFile(h.labelFile(c), data, 0o600)
	os.WriteFile(h.labelFile(d), []byte("x"), 0o600)
	if code := h.run("records", "rotate", "--to-key", h.nextFile); code != exitRefused {
		t.Fatalf("exit %d\n%s", code, h.stderr.String())
	}
	text := h.stderr.String()
	if h.stdout.Len() != 0 || strings.ContainsRune(text, 0x1b) {
		t.Errorf("stdout %q, stderr %q", h.stdout.String(), text)
	}
	for _, want := range []string{c.CopyID, "record_other_key", "31mbad", d.CopyID, "record_unreadable", "2 records"} {
		if !strings.Contains(text, want) {
			t.Errorf("stderr lacks %q:\n%s", want, text)
		}
	}
	h.noSecretsPrinted()
}

func TestRotateCodeIsThatOfTheFirstPartLeft(t *testing.T) {
	for code, spoil := range map[string]func(path string){
		"record_unreadable": func(path string) { os.WriteFile(path, []byte("x"), 0o600) },
		"record_does_not_open": func(path string) {
			var l records.Label
			data, _ := os.ReadFile(path)
			json.Unmarshal(data, &l)
			l.Label = base64.StdEncoding.EncodeToString(make([]byte, 2000))
			data, _ = json.Marshal(l)
			os.WriteFile(path, data, 0o600)
		},
	} {
		h := newRotateHarness(t)
		spoil(h.labelFile(h.add(h.key, "Ana")))
		m := h.rotate(exitRefused, code)
		if message, hint := failureOf(m); !strings.Contains(message, "1 record was") || !strings.Contains(hint, "old key") {
			t.Errorf("%s: %q %q", code, message, hint)
		}
	}
}

func TestRotateThatIsStoppedSaysToRunItAgain(t *testing.T) {
	h := newRotateHarness(t)
	h.add(h.key, "Ana")
	before := storeBytes(t, h.store)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for code, stop := range map[string]func() []string{
		"deadline_exceeded": func() []string { return []string{"--timeout", "1ns"} },
		"interrupted":       func() []string { h.ctx = cancelled; return nil },
	} {
		m := h.rotate(exitTryLater, code, stop()...)
		h.ctx = nil
		if _, hint := failureOf(m); hint != "Run the same command again. It goes on from there." {
			t.Errorf("%s: hint %q", code, hint)
		}
		if got := counts(t, m); got != [4]float64{} || m["action"] != "rotate" {
			t.Errorf("%s: %v", code, m)
		}
		if !maps.Equal(before, storeBytes(t, h.store)) {
			t.Fatalf("%s: a record changed", code)
		}
	}
	h.rotate(exitOK, "")
}

func TestRotateThatCannotWriteSaysTheRecordsAreWhole(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes to a read-only folder")
	}
	h := newRotateHarness(t)
	r := h.add(h.key, "Ana")
	dir := filepath.Join(h.store.Dir, r.PhotoID)
	before := storeBytes(t, h.store)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	m := h.rotate(exitRefused, "records_folder_unusable")
	message, hint := failureOf(m)
	if !strings.Contains(message, "still whole") || !strings.Contains(message, "same command") || strings.Contains(hint, "LPS_RECORDS_DIR") {
		t.Errorf("%q %q", message, hint)
	}
	if got := counts(t, m); got != [4]float64{} {
		t.Errorf("counts %v", got)
	}
	if !maps.Equal(before, storeBytes(t, h.store)) {
		t.Fatal("a record changed")
	}
}

func TestRotateWaitsForTheCopyThatIsBeingMade(t *testing.T) {
	h := newCopyHarness(t, copyReply(t, copyTrace(photoKey()), nil, signedJPEG))
	nextFile := filepath.Join(h.dir, "next-key.pem")
	next := newKeyFile(t, nextFile)
	if err := h.store.Prepare(); err != nil {
		t.Fatal(err)
	}
	arrived, release := holdRequest(t, h.api)
	copied := make(chan int, 1)
	go func() { copied <- h.run("copy", h.photo, "--for", label, "--json") }()
	select {
	case <-arrived:
	case <-time.After(10 * time.Second):
		t.Fatal("the request never arrived")
	}
	other := func() *harness { return &harness{t: t, dir: h.dir, state: h.state, vars: h.vars, now: h.now} }
	args := []string{"records", "rotate", "--to-key", nextFile, "--json"}
	impatient := other()
	code := impatient.run(append(args, "--timeout", "300ms")...)
	m := impatient.json()
	if message, _ := failureOf(m); code != exitTryLater || errCode(m) != "records_busy" || !strings.HasSuffix(message, "Nothing was changed.") || waits(m) != 1 {
		t.Fatalf("exit %d, %v", code, m)
	}

	patient := other()
	rotated := make(chan int, 1)
	go func() { rotated <- patient.run(args...) }()
	select {
	case <-rotated:
		t.Fatal("the rotation did not wait")
	case <-time.After(500 * time.Millisecond):
	}
	release()
	if code := <-copied; code != exitOK {
		t.Fatalf("the copy that was being made: exit %d\n%s", code, h.stdout.String())
	}
	code = <-rotated
	m = patient.json()
	// It ran after the copy had kept its record, so it moved that one too.
	if code != exitOK || waits(m) != 1 || counts(t, m) != [4]float64{1, 1, 0, 0} {
		t.Fatalf("exit %d, %v", code, m)
	}
	entries := h.entries()
	if _, err := next.OpenTrace(entries[0].Photo, entries[0].Record); err != nil || len(h.outputs()) != 1 {
		t.Fatal("the copy's record is not on the new key", err)
	}
}

func TestSaveAfterARotationIsAcceptedWhereItWasRefused(t *testing.T) {
	h := newSavedHarness(t)
	h.sealed(newShot(1, toward(0.9)), h.cab.org, "Ana")
	nextFile := filepath.Join(h.dir, "next-key.pem")
	next := newKeyFile(t, nextFile)
	h.cab.keyID = next.ID() // an admin replaced the public key in the console

	h.do(exitRefused, "sealing_key_changed", "records", "save")
	h.do(exitOK, "", "records", "rotate", "--to-key", nextFile)
	h.vars["LPS_RECORDS_KEY"] = nextFile
	h.do(exitOK, "", "records", "save")
	if len(h.cab.photos) != 1 || h.cab.photos[0].photo.KeyID != next.ID() {
		t.Fatalf("saved %+v", h.cab.photos)
	}
}

// The saved record stays on the old key, and the new one still traces it: it is matched with
// what is here by the photo's key.
func TestTraceRemoteAfterARotationFindsACopyMadeElsewhere(t *testing.T) {
	h := newSavedHarness(t)
	a := newShot(1, toward(0.9))
	here := h.trace(a, h.cab.org)
	h.keepSealed(h.key, here, h.cab.org, "Ana")
	h.saveCopy(here)
	name, record := h.put(a) // made on another computer, and saved

	nextFile := filepath.Join(h.dir, "next-key.pem")
	newKeyFile(t, nextFile)
	h.do(exitOK, "", "records", "rotate", "--to-key", nextFile)
	h.vars["LPS_RECORDS_KEY"] = nextFile
	h.tr.shows, h.tr.matched = a.picture, name

	m := h.expect(exitOK, "", h.suspect, "--remote")
	if m["name"] != name || m["copyId"] != record.CopyID || m["copiesChecked"] != 2.0 || m["recordsNotOpened"] != 0.0 {
		t.Fatalf("%v", m)
	}
}

// refusesReplaced copies the photo at path with keyFile, and wants no request and no file from it.
func refusesReplaced(t *testing.T, h *copyHarness, path, keyFile string) {
	t.Helper()
	sent, written := len(h.api.requests()), len(h.outputs())
	m := h.expect(exitRefused, "records_key_replaced", path, "--for", "Sam", "--key-file", keyFile)
	message, hint := failureOf(m)
	if !strings.HasSuffix(message, "Nothing was sent.") || !strings.Contains(hint, "LPS_RECORDS_KEY") {
		t.Errorf("message %q, hint %q", message, hint)
	}
	if len(h.api.requests()) != sent || len(h.outputs()) != written {
		t.Error("a copy was sent or written")
	}
	if made, _ := filepath.Glob(filepath.Join(h.state, "*.json")); len(made) != sent {
		t.Errorf("%d journal entries, want %d", len(made), sent)
	}
}

func TestCopyRefusesAKeyThatARotationReplaced(t *testing.T) {
	first, second, third := photoKey(), photoKey(), photoKey()
	h := newCopyHarness(t, copyReply(t, copyTrace(first), nil, signedJPEG), copyReply(t, copyTrace(second), nil, signedJPEG), copyReply(t, copyTrace(third), nil, signedJPEG))
	oldFile, nextFile := h.vars["LPS_RECORDS_KEY"], filepath.Join(h.dir, "next-key.pem")
	next := newKeyFile(t, nextFile)
	h.expect(exitOK, "", h.photo, "--for", label)
	// Another photo, as nothing kept of it could give the old key away.
	other := h.file("dog.jpg", append(append([]byte(nil), jpeg...), 'd'))
	rotate := func(from, to string) {
		t.Helper()
		if code := h.run("records", "rotate", "--key-file", from, "--to-key", to, "--json"); code != exitOK {
			t.Fatalf("rotate: exit %d\n%s", code, h.stdout.String())
		}
	}

	rotate(oldFile, nextFile)
	refusesReplaced(t, h, other, oldFile)
	if message, _ := failureOf(h.json()); !strings.Contains(message, h.key.ID()) || !strings.Contains(message, next.ID()) {
		t.Errorf("the message does not name both keys: %q", message)
	}
	h.expect(exitOK, "", other, "--for", "Sam", "--key-file", nextFile)

	// Moved on once more, the first key's refusal names the key in use now.
	lastFile := filepath.Join(h.dir, "last-key.pem")
	last := newKeyFile(t, lastFile)
	rotate(nextFile, lastFile)
	refusesReplaced(t, h, other, oldFile)
	if message, _ := failureOf(h.json()); !strings.Contains(message, last.ID()) || strings.Contains(message, next.ID()) {
		t.Errorf("the message does not name the key in use now: %q", message)
	}
	rotate(lastFile, nextFile)

	// Turned back, the first key is the one in use again.
	rotate(nextFile, oldFile)
	refusesReplaced(t, h, h.file("cow.jpg", append(append([]byte(nil), jpeg...), 'c')), nextFile)
	h.expect(exitOK, "", h.file("cow.jpg", append(append([]byte(nil), jpeg...), 'c')), "--for", "Sam", "--key-file", oldFile)
}

func TestCopyThatWaitedForARotationRefusesTheOldKey(t *testing.T) {
	h := newCopyHarness(t, copyReply(t, copyTrace(photoKey()), nil, signedJPEG), copyReply(t, copyTrace(photoKey()), nil, signedJPEG))
	h.expect(exitOK, "", h.photo, "--for", label)
	next := newKeyFile(t, filepath.Join(h.dir, "next-key.pem"))
	release := holdStore(t, h.store)
	copied := make(chan int, 1)
	go func() {
		copied <- h.run("copy", h.file("dog.jpg", append(append([]byte(nil), jpeg...), 'd')), "--for", "Sam", "--json")
	}()
	select {
	case <-copied:
		t.Fatal("the copy did not wait")
	case <-time.After(500 * time.Millisecond):
	}
	if _, err := h.store.Rotate(context.Background(), h.key, next); err != nil {
		t.Fatal(err)
	}
	release()
	if code := <-copied; code != exitRefused || errCode(h.json()) != "records_key_replaced" || len(h.api.requests()) != 1 {
		t.Fatalf("exit %d, %d requests\n%s", code, len(h.api.requests()), h.stdout.String())
	}
}

// dies is a context that ends once Rotate has asked about it that many times, which it does before
// each file.
type dies struct {
	context.Context
	files int
}

func (d *dies) Err() error {
	if d.files--; d.files < 0 {
		return context.Canceled
	}
	return nil
}

// A rotation that stopped can be finished by way of a third key, as rotate's own hint leads. The
// first key is replaced once none of its records is left, and a copy with it would not trace.
func TestCopyRefusesTheFirstKeyOnceAStoppedRotationWentOnToAThirdKey(t *testing.T) {
	// Two photos with a label each are four files.
	for stopped, files := range map[string]int{"half way": 2, "before it noted the first key": 4} {
		t.Run(stopped, func(t *testing.T) {
			h := newCopyHarness(t)
			for range 3 {
				h.api.replies = append(h.api.replies, copyReply(t, copyTrace(photoKey()), nil, signedJPEG))
			}
			firstFile := h.vars["LPS_RECORDS_KEY"]
			secondFile, thirdFile := filepath.Join(h.dir, "second.pem"), filepath.Join(h.dir, "third.pem")
			second, third := newKeyFile(t, secondFile), newKeyFile(t, thirdFile)
			h.expect(exitOK, "", h.photo, "--for", label)
			h.expect(exitOK, "", h.file("dog.jpg", append(bytes.Clone(jpeg), 'd')), "--for", "Sam")

			h.store.Rotate(&dies{context.Background(), files}, h.key, second)
			// One that was stopped has not noted that the first key was replaced.
			if err := os.RemoveAll(filepath.Join(h.store.Dir, "replaced")); err != nil {
				t.Fatal(err)
			}
			rotate := func(from, to string, exit int, code string) {
				t.Helper()
				if got := h.run("records", "rotate", "--key-file", from, "--to-key", to, "--json"); got != exit || errCode(h.json()) != code {
					t.Fatalf("rotate: exit %d\n%s", got, h.stdout.String())
				}
			}
			late := h.file("cow.jpg", append(bytes.Clone(jpeg), 'c'))

			rotate(firstFile, thirdFile, exitRefused, "record_other_key")
			refusesReplaced(t, h, late, firstFile)
			rotate(secondFile, thirdFile, exitOK, "")
			refusesReplaced(t, h, late, firstFile)
			if message, _ := failureOf(h.json()); !strings.Contains(message, third.ID()) {
				t.Errorf("the message does not name the key in use: %q", message)
			}
			for _, e := range h.entries() {
				if _, err := third.OpenTrace(e.Photo, e.Record); err != nil {
					t.Error("a record does not open with the key in use:", err)
				}
			}
		})
	}
}

// While a part is left on the old key, the rotation did not end, and either key can be the one in use.
func TestCopyTakesBothKeysWhenARotationLeftAPart(t *testing.T) {
	h := newCopyHarness(t, copyReply(t, copyTrace(photoKey()), nil, signedJPEG), copyReply(t, copyTrace(photoKey()), nil, signedJPEG), copyReply(t, copyTrace(photoKey()), nil, signedJPEG))
	oldFile, nextFile := h.vars["LPS_RECORDS_KEY"], filepath.Join(h.dir, "next-key.pem")
	newKeyFile(t, nextFile)
	m := h.expect(exitOK, "", h.photo, "--for", label)
	if code := h.run("records", "rotate", "--to-key", nextFile, "--json"); code != exitOK {
		t.Fatalf("rotate: exit %d\n%s", code, h.stdout.String())
	}
	// Turned back, with a label that does not open.
	if err := os.WriteFile(filepath.Join(h.store.Dir, m["photoId"].(string), m["copyId"].(string)+".label"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := h.run("records", "rotate", "--key-file", nextFile, "--to-key", oldFile, "--json"); code != exitRefused {
		t.Fatalf("rotate back: exit %d\n%s", code, h.stdout.String())
	}
	for i, keyFile := range []string{oldFile, nextFile} {
		h.expect(exitOK, "", h.file("dog.jpg", append(append([]byte(nil), jpeg...), byte(i))), "--for", "Sam", "--key-file", keyFile)
	}
}
