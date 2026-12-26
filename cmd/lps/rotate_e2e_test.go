package main

// lps records rotate through the built binary. The failures this guards: a run is killed in the
// middle, as at a tool timeout, and a record then opens with neither key, or running the same
// command again does not finish the rest.

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/lensproof/lps-cli/internal/records"
)

const rotatedPhotos = 120

func TestKilledRotationLosesNothingAndARerunFinishes(t *testing.T) {
	bin, dir := build(t), t.TempDir()
	store := records.Store{Dir: filepath.Join(dir, "records")}
	keys := map[string]*records.Key{} // by id
	keyFile := func(name string) (*records.Key, string) {
		k, err := records.NewKey()
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, name)
		if err := k.WriteNew(path); err != nil {
			t.Fatal(err)
		}
		keys[k.ID()] = k
		return k, path
	}
	from, fromFile := keyFile("old-key")
	to, toFile := keyFile("next-key")

	var photos []string
	copies := map[string][]byte{} // each copy file as it was
	for range rotatedPhotos {
		trace := records.Trace{Version: 1, Key: base64.StdEncoding.EncodeToString(random(32)), Name: hex.EncodeToString(random(32)),
			Picture: base64.StdEncoding.EncodeToString(jpeg), FingerprintModel: "sscd-1", Fingerprint: json.RawMessage(`[0.5]`)}
		r, err := from.Seal("org_01TEST", trace, true)
		if err != nil {
			t.Fatal(err)
		}
		label, err := from.SealLabel(r.PhotoID, r.CopyID, "Dana")
		if err != nil {
			t.Fatal(err)
		}
		for _, err := range []error{store.Add(r), store.AddLabel(label)} {
			if err != nil {
				t.Fatal(err)
			}
		}
		photos = append(photos, r.PhotoID)
		path := filepath.Join(store.Dir, r.PhotoID, r.CopyID+".json")
		if copies[path], err = os.ReadFile(path); err != nil {
			t.Fatal(err)
		}
	}
	slices.Sort(photos) // the order rotate takes them in

	// onKey opens every photo part and label with the key its file names, and counts by key id.
	onKey := func() map[string]int {
		t.Helper()
		count := map[string]int{}
		entries, err := store.List()
		if err != nil {
			t.Fatal("a record cannot be read:", err)
		}
		if len(entries) != rotatedPhotos {
			t.Fatalf("%d entries, want %d", len(entries), rotatedPhotos)
		}
		for _, e := range entries {
			photoKey, label := keys[e.Photo.KeyID], keys[e.Label.KeyID]
			if photoKey == nil || label == nil {
				t.Fatalf("photo %s is sealed to another key: %q, %q", e.PhotoID, e.Photo.KeyID, e.Label.KeyID)
			}
			if _, err := photoKey.OpenTrace(e.Photo, e.Record); err != nil {
				t.Fatalf("photo %s does not open with the key it names: %v", e.PhotoID, err)
			}
			if text, err := label.OpenLabel(*e.Label); err != nil || text != "Dana" {
				t.Fatalf("the label of photo %s does not open with the key it names: %q %v", e.PhotoID, text, err)
			}
			count[e.Photo.KeyID]++
			count[e.Label.KeyID]++
		}
		for path, was := range copies {
			if now, err := os.ReadFile(path); err != nil || !bytes.Equal(now, was) {
				t.Fatalf("%s changed: %v", path, err)
			}
		}
		return count
	}

	rotate := func() *exec.Cmd {
		cmd := exec.Command(bin, "records", "rotate", "--key-file", fromFile, "--to-key", toFile, "--json")
		cmd.Env = append(envFor("http://127.0.0.1:1", filepath.Join(dir, "state")), "LPS_RECORDS_DIR="+store.Dir)
		return cmd
	}
	first := rotate()
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	defer first.Process.Kill()
	// The tenth photo is on the new key: some are done, and most are not.
	tenth := filepath.Join(store.Dir, photos[9], "photo.json")
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(200 * time.Microsecond) {
		var r records.Record
		if data, err := os.ReadFile(tenth); err == nil && json.Unmarshal(data, &r) == nil && r.KeyID == to.ID() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the rotation never reached the tenth photo")
		}
	}
	first.Process.Signal(syscall.SIGKILL)
	if err := first.Wait(); err == nil {
		t.Fatal("the run had finished before it was killed, so this proves nothing")
	}
	left := onKey()
	if left[from.ID()] == 0 || left[to.ID()] == 0 || left[from.ID()]+left[to.ID()] != 2*rotatedPhotos {
		t.Fatalf("not killed in the middle: %v", left)
	}
	t.Logf("killed with %d files on the old key and %d on the new one", left[from.ID()], left[to.ID()])

	out, err := rotate().Output()
	if err != nil {
		t.Fatalf("rerun: %v\n%s", err, out)
	}
	var answer struct {
		PhotosSealed, LabelsSealed, AlreadySealed int
	}
	if err := json.Unmarshal(out, &answer); err != nil {
		t.Fatal(err)
	}
	if answer.PhotosSealed+answer.LabelsSealed != left[from.ID()] || answer.AlreadySealed != left[to.ID()] {
		t.Fatalf("the rerun says %s, and it found %v", out, left)
	}
	if done := onKey(); done[to.ID()] != 2*rotatedPhotos {
		t.Fatalf("after the rerun: %v", done)
	}
}
