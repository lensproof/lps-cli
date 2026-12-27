package main

// lps records import through the built binary. The failures this guards: a run is killed in the
// middle, as at a tool timeout or Ctrl-C, and a file is left half written or a label without its
// record, or running the same command again does not finish the rest.

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"image"
	stdjpeg "image/jpeg"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/lensproof/lps-cli/internal/records"
)

const importedPhotos = 120

func TestKilledImportLeavesWholeRecordsAndARerunFinishes(t *testing.T) {
	bin, dir := build(t), t.TempDir()
	key, err := records.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(dir, "records-key")
	if err := key.WriteNew(keyFile); err != nil {
		t.Fatal(err)
	}
	// Import takes only a picture that the API could have written.
	var picture bytes.Buffer
	if err := stdjpeg.Encode(&picture, image.NewGray(image.Rect(0, 0, 256, 8)), nil); err != nil {
		t.Fatal(err)
	}
	// The records as another computer exports them.
	first := records.Store{Dir: filepath.Join(dir, "first")}
	for range importedPhotos {
		trace := records.Trace{Version: 1, Key: base64.StdEncoding.EncodeToString(random(32)), Name: hex.EncodeToString(random(32)),
			Picture: base64.StdEncoding.EncodeToString(picture.Bytes()), FingerprintModel: "sscd-1", Fingerprint: json.RawMessage(`[0.5]`)}
		r, err := key.Seal("org_01TEST", trace, true)
		if err != nil {
			t.Fatal(err)
		}
		label, err := key.SealLabel(r.PhotoID, r.CopyID, "Dana")
		if err != nil {
			t.Fatal(err)
		}
		for _, err := range []error{first.Add(r), first.AddLabel(label)} {
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	export, _, err := first.Export()
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(export)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "export.json")
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}

	store := records.Store{Dir: filepath.Join(dir, "records")}
	run := func() *exec.Cmd {
		cmd := exec.Command(bin, "records", "import", file, "--json")
		cmd.Env = append(envFor("http://127.0.0.1:1", filepath.Join(dir, "state")), "HOME="+dir, "LPS_RECORDS_DIR="+store.Dir, "LPS_RECORDS_KEY="+keyFile)
		return cmd
	}
	// here opens every record in the store, and counts its copies and labels.
	here := func() (copies, labels int) {
		t.Helper()
		entries, err := store.List()
		if err != nil {
			t.Fatal("a record cannot be read:", err)
		}
		for _, e := range entries {
			if e.CopyID == "" {
				if _, _, err := key.OpenPhoto(e.Photo); err != nil {
					t.Fatalf("photo %s does not open: %v", e.PhotoID, err)
				}
				continue
			}
			copies++
			if _, err := key.OpenTrace(e.Photo, e.Record); err != nil {
				t.Fatalf("copy %s does not open: %v", e.CopyID, err)
			}
			if e.Label != nil {
				labels++
				if text, err := key.OpenLabel(*e.Label); err != nil || text != "Dana" {
					t.Fatalf("the label of copy %s: %q %v", e.CopyID, text, err)
				}
			}
		}
		return copies, labels
	}

	cut := run()
	if err := cut.Start(); err != nil {
		t.Fatal(err)
	}
	defer cut.Process.Kill()
	// The export is in the order of the photo ids: the thirtieth copy is written part way.
	var photos []string
	for _, r := range export.Records {
		if r.CopyID != "" {
			photos = append(photos, filepath.Join(r.PhotoID, r.CopyID+".json"))
		}
	}
	slices.Sort(photos)
	thirtieth := filepath.Join(store.Dir, photos[29])
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(200 * time.Microsecond) {
		if _, err := os.Stat(thirtieth); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the import never reached the thirtieth copy")
		}
	}
	cut.Process.Signal(syscall.SIGKILL)
	if err := cut.Wait(); err == nil {
		t.Fatal("the run had finished before it was killed, so this proves nothing")
	}
	copies, labels := here()
	if copies == 0 || labels == importedPhotos {
		t.Fatalf("not killed in the middle: %d copies, %d labels", copies, labels)
	}
	t.Logf("killed with %d copies and %d labels written", copies, labels)

	for _, want := range [][3]int{{importedPhotos - copies, copies, importedPhotos - labels}, {0, importedPhotos, 0}} {
		out, err := run().Output()
		if err != nil {
			t.Fatalf("rerun: %v\n%s", err, out)
		}
		var answer struct{ CopiesKept, AlreadyHere, LabelsKept int }
		if err := json.Unmarshal(out, &answer); err != nil {
			t.Fatal(err)
		}
		if got := [3]int{answer.CopiesKept, answer.AlreadyHere, answer.LabelsKept}; got != want {
			t.Fatalf("rerun says %v, want %v", got, want)
		}
		if copies, labels := here(); copies != importedPhotos || labels != importedPhotos {
			t.Fatalf("after the rerun: %d copies, %d labels", copies, labels)
		}
	}
}
