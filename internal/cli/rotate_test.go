package cli

// Ways lps records rotate, and a records folder in the middle of one, can hurt a user:
//   - A rotation runs while lps copy is waiting for its billed answer, and the copy is then
//     not written.
//   - A rotation puts back a record that lps records delete removed.
//   - In a half rotated folder lps copy cannot read who has a copy, and bills a second one.

import (
	"context"
	"crypto/sha256"
	hexenc "encoding/hex"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
		arrived, answer := make(chan struct{}), make(chan struct{})
		h.api.before = func() {
			close(arrived)
			<-answer
		}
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
		close(answer)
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
