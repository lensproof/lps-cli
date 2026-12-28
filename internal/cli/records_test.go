package cli

// Ways lps records can hurt a user:
//   - It prints the photo key, the records key, or a copy's name, which lets a reader forge or
//     claim a mark.
//   - It writes over a key file or a record, and copies can no longer be traced.
//   - It deletes records without being told to, or for a script that did not say --yes.
//   - It puts a plain record into an export that says it is sealed.
//   - It seals for a key other than the one the caller named.
//   - It fails a whole list because one record is sealed to another key.
//   - It sends something. Nothing in these commands does.

import (
	"crypto/rand"
	"encoding/base64"
	hexenc "encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lensproof/lps-cli/internal/records"
)

type recordsHarness struct {
	*harness
	key     *records.Key
	keyFile string
	store   records.Store
	trace   records.Trace
}

func newRecordsHarness(t *testing.T) *recordsHarness {
	api := newAPI(t)
	h := &recordsHarness{harness: newHarness(t, api)}
	t.Cleanup(func() {
		if got := api.requests(); len(got) != 0 {
			t.Errorf("lps records sent %d requests", len(got))
		}
	})
	h.vars["LPS_RECORDS_DIR"] = filepath.Join(t.TempDir(), "records")
	h.store = records.Store{Dir: h.vars["LPS_RECORDS_DIR"]}
	k, err := records.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	h.key, h.keyFile = k, filepath.Join(h.dir, "records-key.pem")
	if err := k.WriteNew(h.keyFile); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 64)
	rand.Read(b)
	h.trace = records.Trace{Version: 1, PhotoID: strings.Repeat("cd", 16), Key: base64.StdEncoding.EncodeToString(b[:32]), Name: hexenc.EncodeToString(b[32:]),
		Picture: base64.StdEncoding.EncodeToString(jpeg), FingerprintModel: "sscd-1", Fingerprint: json.RawMessage(`[0.5,0.25]`)}
	return h
}

// stored puts one sealed copy with a label into the store, as lps copy will.
func (h *recordsHarness) stored(label string) records.Record {
	h.t.Helper()
	r, err := h.key.Seal("local", h.trace, true)
	if err != nil {
		h.t.Fatal(err)
	}
	l, err := h.key.SealLabel(r.PhotoID, r.CopyID, label)
	if err != nil {
		h.t.Fatal(err)
	}
	for _, err := range []error{h.store.Add(r), h.store.AddLabel(l), h.store.SetIndex(strings.Repeat("e", 64), r.PhotoID)} {
		if err != nil {
			h.t.Fatal(err)
		}
	}
	return r
}

// nothingPrinted fails when the output holds the photo key, the copy name, or the key file.
func (h *recordsHarness) nothingPrinted() {
	h.t.Helper()
	keyBody := strings.Split(h.read(h.keyFile), "\n")[1]
	for where, out := range map[string]string{"stdout": h.stdout.String(), "stderr": h.stderr.String()} {
		for what, value := range map[string]string{"photo key": h.trace.Key, "copy name": h.trace.Name, "key file": keyBody[:40]} {
			if strings.Contains(out, value) {
				h.t.Errorf("%s holds the %s", where, what)
			}
		}
	}
}

func (h *recordsHarness) read(path string) string {
	h.t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		h.t.Fatal(err)
	}
	return string(data)
}

func (h *recordsHarness) expect(code int, wantError string, args ...string) map[string]any {
	h.t.Helper()
	got := h.run(append(args, "--json")...)
	m := h.json()
	if got != code || errCode(m) != wantError {
		h.t.Fatalf("%v: exit %d %q, want %d %q\n%s", args, got, errCode(m), code, wantError, h.stdout.String())
	}
	if h.stderr.Len() != 0 {
		h.t.Errorf("%v: stderr under --json: %s", args, h.stderr.String())
	}
	h.nothingPrinted()
	return m
}

func TestRecordsKeyNewAndAnswer(t *testing.T) {
	h := newRecordsHarness(t)
	path := filepath.Join(h.dir, "new.pem")
	m := h.expect(exitOK, "", "records", "key", "new", path)
	k, err := records.LoadKey(path)
	if err != nil {
		t.Fatal(err)
	}
	if m["keyId"] != k.ID() || m["publicKey"] != string(k.PublicPEM()) || m["file"] != path {
		t.Fatalf("%v", m)
	}
	before := h.read(path)
	h.expect(exitRefused, "output_exists", "records", "key", "new", path)
	if h.read(path) != before {
		t.Fatal("the key file changed")
	}
	if code := h.run("records", "key", "new", filepath.Join(h.dir, "human.pem")); code != exitOK || !strings.HasPrefix(h.stdout.String(), "-----BEGIN PUBLIC KEY-----") || !strings.Contains(h.stderr.String(), "backed up") {
		t.Fatalf("exit %d\n%s\n%s", code, h.stdout.String(), h.stderr.String())
	}

	// The console seals a random value to the public key; only the key file opens it.
	h.expect(exitRefused, "record_other_key", "records", "key", "answer", "org_1", "0000000000000000", "AAAA", "--key-file", path)
	h.expect(exitRefused, "record_does_not_open", "records", "key", "answer", "org_1", k.ID(), "AAAA", "--key-file", path)
	h.expect(exitUsage, "no_records_key", "records", "key", "answer", "org_1", k.ID(), "AAAA")
}

func TestRecordsOpenAndSealRoundTrip(t *testing.T) {
	h := newRecordsHarness(t)
	in, sealed, opened := filepath.Join(h.dir, "trace.json"), filepath.Join(h.dir, "sealed.json"), filepath.Join(h.dir, "opened.json")
	data, _ := json.Marshal(h.trace)
	os.WriteFile(in, data, 0o600)

	h.expect(exitUsage, "no_records_key", "records", "seal", in, "-o", sealed)
	h.expect(exitUsage, "usage", "records", "seal", in, "--key-file", h.keyFile)
	h.expect(exitRefused, "record_other_key", "records", "seal", in, "-o", sealed, "--key-file", h.keyFile, "--key-id", "0000000000000000")
	if _, err := os.Stat(sealed); err == nil {
		t.Fatal("a refused seal wrote a file")
	}
	h.expect(exitOK, "", "records", "seal", in, "-o", sealed, "--key-file", h.keyFile, "--key-id", h.key.ID())
	if s := h.read(sealed); !strings.Contains(s, `"orgId":"local"`) || strings.Contains(s, h.trace.Key) {
		t.Fatal(s)
	}
	h.expect(exitRefused, "output_exists", "records", "seal", in, "-o", sealed, "--key-file", h.keyFile)

	// Sealed again for the organization, with the key from the environment.
	h.vars["LPS_RECORDS_KEY"] = h.keyFile
	again := filepath.Join(h.dir, "again.json")
	h.expect(exitOK, "", "records", "seal", sealed, "-o", again, "--org", "org_9")
	h.expect(exitOK, "", "records", "open", again, "-o", opened)
	var got records.Trace
	json.Unmarshal([]byte(h.read(opened)), &got)
	if got.Key != h.trace.Key || got.Name != h.trace.Name || got.Picture != h.trace.Picture || string(got.Fingerprint) != string(h.trace.Fingerprint) {
		t.Fatalf("lost on the way: %+v", got)
	}
	info, _ := os.Stat(opened)
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("an opened record is %o", info.Mode().Perm())
	}
	h.expect(exitRefused, "output_exists", "records", "open", again, "-o", opened)
	h.expect(exitUsage, "usage", "records", "open", again)

	// People get the path on stdout and never the record.
	if code := h.run("records", "open", again, "-o", filepath.Join(h.dir, "human.json")); code != exitOK || !strings.HasSuffix(strings.TrimSpace(h.stdout.String()), "human.json") {
		t.Fatalf("exit %d %q %q", code, h.stdout.String(), h.stderr.String())
	}
	h.nothingPrinted()
}

func TestRecordsOpenAndSealTakeFilesFromTheStore(t *testing.T) {
	h := newRecordsHarness(t)
	r := h.stored("Ana")
	file := filepath.Join(h.store.Dir, r.PhotoID, r.CopyID+".json")
	opened := filepath.Join(h.dir, "opened.json")
	h.expect(exitOK, "", "records", "open", file, "-o", opened, "--key-file", h.keyFile)
	if !strings.Contains(h.read(opened), h.trace.Name) {
		t.Fatal("not the copy's trace record")
	}
	h.expect(exitOK, "", "records", "seal", file, "-o", filepath.Join(h.dir, "org.json"), "--org", "org_9", "--key-file", h.keyFile)

	if err := h.store.AddPlain(h.trace); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(h.store.Dir, h.trace.PhotoID, r.CopyID+".plain.json")
	h.expect(exitOK, "", "records", "seal", plain, "-o", filepath.Join(h.dir, "from-plain.json"), "--key-file", h.keyFile)

	// A copy that names another photo is not laid over this one.
	moved := strings.Replace(h.read(plain), h.trace.PhotoID, strings.Repeat("12", 16), 1)
	if err := os.WriteFile(plain, []byte(moved), 0o600); err != nil {
		t.Fatal(err)
	}
	h.expect(exitRefused, "record_unreadable", "records", "seal", plain, "-o", filepath.Join(h.dir, "moved.json"), "--key-file", h.keyFile)
}

func TestRecordsOpenRefusesWhatIsNotARecord(t *testing.T) {
	h := newRecordsHarness(t)
	h.vars["LPS_RECORDS_KEY"] = h.keyFile
	out := filepath.Join(h.dir, "out.json")
	for name, content := range map[string]string{"text": "hello", "empty object": "{}", "another thing": `{"a":1}`, "large": strings.Repeat(" ", 5<<20)} {
		in := h.file("bad.json", []byte(content))
		if code := h.run("records", "open", in, "-o", out, "--json"); code != exitRefused || errCode(h.json()) != "record_unreadable" {
			t.Errorf("%s: %d %s", name, code, h.stdout.String())
		}
	}
	h.expect(exitRefused, "record_unreadable", "records", "open", filepath.Join(h.dir, "missing"), "-o", out)
	plain, _ := json.Marshal(h.trace)
	m := h.expect(exitRefused, "record_unreadable", "records", "open", h.file("plain.json", plain), "-o", out)
	if message := m["error"].(map[string]any)["message"].(string); !strings.Contains(message, "is not sealed") {
		t.Errorf("a plain record given to open: %s", message)
	}
	if err := os.Chmod(h.keyFile, 0o644); err != nil {
		t.Fatal(err)
	}
	h.expect(exitRefused, "key_file_shared", "records", "open", h.file("x.json", []byte("{}")), "-o", out)
}

func TestRecordsList(t *testing.T) {
	h := newRecordsHarness(t)
	if m := h.expect(exitOK, "", "records", "list"); len(m["records"].([]any)) != 0 {
		t.Fatalf("%v", m)
	}
	r := h.stored("Ana \x1b[31mReyes")
	row := func(m map[string]any) map[string]any {
		rows := m["records"].([]any)
		if len(rows) != 1 {
			t.Fatalf("%d rows", len(rows))
		}
		return rows[0].(map[string]any)
	}
	without := row(h.expect(exitOK, "", "records", "list"))
	if without["photoId"] != r.PhotoID || without["copyId"] != r.CopyID || without["sealed"] != true || without["date"] == nil {
		t.Fatalf("%v", without)
	}
	if _, ok := without["label"]; ok {
		t.Fatal("a sealed label without a key")
	}
	if with := row(h.expect(exitOK, "", "records", "list", "--key-file", h.keyFile)); with["label"] != "Ana \x1b[31mReyes" {
		t.Fatalf("%v", with)
	}
	if code := h.run("records", "list", "--key-file", h.keyFile); code != exitOK || strings.ContainsRune(h.stdout.String(), 0x1b) || !strings.Contains(h.stdout.String(), "Reyes") {
		t.Fatalf("exit %d %q", code, h.stdout.String())
	}
	h.nothingPrinted()

	// Another key still lists the records, and says what it could not read.
	other := filepath.Join(h.dir, "other.pem")
	k, _ := records.NewKey()
	k.WriteNew(other)
	m := h.expect(exitOK, "", "records", "list", "--key-file", other)
	if _, ok := row(m)["label"]; ok || m["notices"] == nil {
		t.Fatalf("%v", m)
	}
}

func TestRecordsExport(t *testing.T) {
	h := newRecordsHarness(t)
	h.stored("Ana Reyes")
	plain := h.trace
	plain.PhotoID = strings.Repeat("9a", 16)
	if err := h.store.AddPlain(plain); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(h.dir, "export.json")
	h.expect(exitUsage, "usage", "records", "export")
	m := h.expect(exitOK, "", "records", "export", "-o", out)
	if m["records"] != 2.0 || m["labels"] != 1.0 || m["plainLeftOut"] != 1.0 || m["notices"] == nil {
		t.Fatalf("%v", m)
	}
	data := h.read(out)
	if strings.Contains(data, "Ana Reyes") || strings.Contains(data, plain.Key) || strings.Contains(data, plain.PhotoID) {
		t.Fatal("something unsealed is in the export")
	}
	if info, _ := os.Stat(out); info.Mode().Perm() != 0o600 {
		t.Fatal("the export is readable by others")
	}
	h.expect(exitRefused, "output_exists", "records", "export", "-o", out)
}

func TestRecordsDelete(t *testing.T) {
	h := newRecordsHarness(t)
	r := h.stored("Ana")
	left := func() int {
		entries, err := h.store.List()
		if err != nil {
			t.Fatal(err)
		}
		return len(entries)
	}
	h.expect(exitUsage, "confirmation_needed", "records", "delete", r.PhotoID)
	h.stdin = "y\n" // piped, not typed
	if code := h.run("records", "delete", r.PhotoID); code != exitUsage || left() != 1 {
		t.Fatalf("a script deleted without --yes: %d", code)
	}
	h.stdinTTY = true
	h.expect(exitUsage, "confirmation_needed", "records", "delete", r.PhotoID) // no prompt under --json
	for _, answer := range []string{"\n", "n\n", "no\n", ""} {
		h.stdin = answer
		if code := h.run("records", "delete", r.PhotoID); code != exitOK || left() != 1 || !strings.Contains(h.stderr.String(), "Nothing was deleted") {
			t.Fatalf("answer %q: exit %d, %d left, %s", answer, code, left(), h.stderr.String())
		}
	}
	h.stdin = "y\n"
	if code := h.run("records", "delete", r.PhotoID); code != exitOK || left() != 0 {
		t.Fatalf("exit %d, %d left, %s", code, left(), h.stderr.String())
	}
	h.stdinTTY = false
	h.expect(exitRefused, "record_not_found", "records", "delete", r.PhotoID, "--yes")
	h.expect(exitUsage, "usage", "records", "delete", "../..", "--yes")
	h.stored("Ana")
	h.expect(exitOK, "", "records", "delete", r.PhotoID, "--yes")
	if left() != 0 {
		t.Fatal("still there")
	}
}

// One damaged file stops the commands that read the folder. Another folder is not the way out:
// the records are in this one.
func TestRecordsSaysWhatToDoWithADamagedFile(t *testing.T) {
	h := newRecordsHarness(t)
	r := h.stored("Dana")
	label := filepath.Join(h.store.Dir, r.PhotoID, r.CopyID+".label")
	if err := os.WriteFile(label, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	message, hint := failureOf(h.expect(exitRefused, "records_folder_unusable", "records", "list", "--key-file", h.keyFile))
	if !strings.Contains(message, label) || !strings.Contains(hint, "move") || !strings.Contains(hint, "backup") || strings.Contains(hint, "LPS_RECORDS_DIR") {
		t.Errorf("message %q, hint %q", message, hint)
	}
}

func TestRecordsUsageAndFolder(t *testing.T) {
	h := newRecordsHarness(t)
	for _, args := range [][]string{
		{"records"}, {"records", "nothing"}, {"records", "key"}, {"records", "key", "new"}, {"records", "list", "extra"},
		{"records", "list", "--yes"}, {"records", "export", "-o", "x", "--org", "a"}, {"records", "open", "f", "-o", "x", "--key-id", "a"},
	} {
		h.expect(exitUsage, "usage", args...)
	}
	if code := h.run("records", "--help"); code != exitOK || !strings.Contains(h.stdout.String(), "lps records key new") {
		t.Fatal("no help")
	}
	h.vars["LPS_RECORDS_DIR"] = "relative"
	h.expect(exitRefused, "records_folder_unusable", "records", "list")

	for _, c := range []struct {
		goos, want string
		vars       map[string]string
	}{
		{"darwin", "/h/Library/Application Support/lps/records", map[string]string{"HOME": "/h", "XDG_DATA_HOME": "/x"}},
		{"linux", "/x/lps/records", map[string]string{"HOME": "/h", "XDG_DATA_HOME": "/x"}},
		{"linux", "/h/.local/share/lps/records", map[string]string{"HOME": "/h", "XDG_DATA_HOME": "relative"}},
		{"linux", "/d", map[string]string{"HOME": "/h", "LPS_RECORDS_DIR": "/d"}},
		{"linux", "", map[string]string{}},
	} {
		got, err := recordsDir(c.goos, func(k string) string { return c.vars[k] })
		if got != c.want || (c.want == "") != (err != nil) {
			t.Errorf("%s %v: %q %v", c.goos, c.vars, got, err)
		}
	}
}
