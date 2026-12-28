package cli

// Ways lps records import can hurt a user:
//   - It says that it imported a file, and lps trace still cannot find the copy, or names nobody.
//   - A record comes back from an export changed, so it says something else than it did on the
//     first computer, or running the import again changes it again.
//   - It names the wrong person for a copy, or makes up a photo name, a time or a path.
//   - It writes over a record or a label that is here already.
//   - It keeps a record that does not open with the records key, or a label without its record,
//     and says that the copy can be traced.
//   - One bad file stops the rest, is not named, or ends in exit 0.
//   - It reads a .pem file, which may hold a private key.
//   - It sends something, so it needs an API key, or a record leaves the computer.
//   - It prints a photo key, the records key, a copy's name or a picture, or leaves a label or a
//     key readable in a sealed folder.
//   - It runs beside lps records rotate, and a record ends up on the old key.
//   - It keeps records under a key that rotate has replaced, and does not say that the new key
//     does not trace them.
//   - It runs beside lps records delete, and leaves a copy without its photo's part.
//   - It is stopped part way, and running it again does not finish.
//   - It keeps a copy under a second photo id, so lps copy, save or delete miss a part of it.
//   - A file name or a label sends control sequences to the terminal.
//   - A record or a label from someone else is kept in a file too large to be read back, and then
//     nothing here can be listed or traced.
//   - It keeps a record with a picture lps trace cannot send, and every trace that compares it
//     fails.
//   - It keeps a photo with no photo key under the id of another photo, or a plain record with
//     another key there, and the next copy is sent the wrong key or billed and not kept.

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hpke"
	"crypto/sha512"
	"encoding/base64"
	hexenc "encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"image"
	"image/color"
	stdjpeg "image/jpeg"
	"image/png"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lensproof/lps-cli/internal/records"
)

const consoleFile = "2026-12-26_harbour--Dana Reyes-trace.json"

// recordFile writes v as the console and lps records open do, under name in the harness folder.
func (h *traceHarness) recordFile(name string, v any) string {
	h.t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		h.t.Fatal(err)
	}
	return h.file(name, data)
}

// imports runs lps records import --json. Whatever it answers, it has sent nothing and printed
// nothing secret.
func (h *traceHarness) imports(exit int, code string, args ...string) map[string]any {
	h.t.Helper()
	sent := len(h.api.requests())
	got := h.run(append([]string{"records", "import", "--json"}, args...)...)
	m := h.json()
	if got != exit || errCode(m) != code {
		h.t.Fatalf("import %v: exit %d %q, want %d %q\n%s", args, got, errCode(m), exit, code, h.stdout.String())
	}
	if h.stderr.Len() != 0 {
		h.t.Errorf("import %v: stderr under --json: %s", args, h.stderr.String())
	}
	h.importKeptItsSecrets(sent)
	return m
}

func (h *traceHarness) importKeptItsSecrets(sent int) {
	h.t.Helper()
	if n := len(h.api.requests()) - sent; n != 0 {
		h.t.Errorf("import sent %d requests", n)
	}
	h.noSecrets("")
	// Every picture here is a JPEG, and a JPEG in base64 starts so.
	if out := h.stdout.String() + h.stderr.String(); strings.Contains(out, "/9j/") {
		h.t.Errorf("a picture was printed:\n%s", out)
	}
}

// tally is copies kept, copies here already, labels kept, and files or records skipped.
func tally(t *testing.T, m map[string]any) [4]int {
	t.Helper()
	var n [4]int
	for i, field := range []string{"copiesKept", "alreadyHere", "labelsKept"} {
		v, ok := m[field].(float64)
		if !ok {
			t.Fatalf("no %s in %v", field, m)
		}
		n[i] = int(v)
	}
	skipped, ok := m["skipped"].([]any)
	if !ok {
		t.Fatalf("no skipped in %v", m)
	}
	n[3] = len(skipped)
	return n
}

func listOf(t *testing.T, m map[string]any, field string) (rows []map[string]any) {
	t.Helper()
	list, ok := m[field].([]any)
	if !ok {
		t.Fatalf("no %s in %v", field, m)
	}
	for _, row := range list {
		rows = append(rows, row.(map[string]any))
	}
	return rows
}

func notices(m map[string]any) string {
	var all []string
	list, _ := m["notices"].([]any)
	for _, note := range list {
		all = append(all, note.(string))
	}
	return strings.Join(all, "\n")
}

func (h *traceHarness) entries() []records.Entry {
	h.t.Helper()
	entries, err := h.store.List()
	if err != nil {
		h.t.Fatal(err)
	}
	return entries
}

// labelsHere is who each kept copy is for, by copy id, "" for none.
func (h *traceHarness) labelsHere() map[string]string {
	h.t.Helper()
	labels := map[string]string{}
	for _, e := range h.entries() {
		label, _ := labelOf(e, h.key)
		labels[e.CopyID] += label
	}
	return labels
}

func copyIDOf(t records.Trace) string {
	key, _ := base64.StdEncoding.DecodeString(t.Key)
	name, _ := hexenc.DecodeString(t.Name)
	return records.CopyID(key, name)
}

// recordsFiles is every record file of the store, without the index and the locks, by its path
// under the store.
func recordsFiles(t *testing.T, store records.Store) map[string]string {
	t.Helper()
	files := map[string]string{}
	if _, err := os.Stat(store.Dir); os.IsNotExist(err) {
		return files
	}
	for path, data := range storeBytes(t, store) {
		rel, err := filepath.Rel(store.Dir, path)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(rel, "index") {
			files[rel] = data
		}
	}
	return files
}

func bytesOf(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestImportOfAConsoleRecordLetsTraceSayWhoTheCopyIsFor(t *testing.T) {
	for _, c := range []struct {
		name                  string
		flags                 []string
		noAPIKey, noRecordKey bool
	}{
		{name: "sealed"},
		{name: "sealed without an API key", noAPIKey: true},
		{name: "plain", flags: []string{"--plain-record"}},
		{name: "plain without either key", flags: []string{"--plain-record"}, noAPIKey: true, noRecordKey: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newTraceHarness(t)
			keys := maps.Clone(h.vars)
			if c.noAPIKey {
				delete(h.vars, "LENS_PROOF_SIGN_API_KEY")
			}
			if c.noRecordKey {
				delete(h.vars, "LPS_RECORDS_KEY")
			}
			a := newShot(1, toward(0.9))
			trace := h.trace(a, "org_01TEST")
			file := h.recordFile(consoleFile, trace)
			before := bytesOf(t, file)

			m := h.imports(exitOK, "", append(c.flags, file)...)
			if m["action"] != "import" || tally(t, m) != [4]int{1, 0, 1, 0} {
				t.Fatalf("%v", m)
			}
			// The organization is not in the file, and the id it claims is its sender's word, so the
			// record is kept under "local", sealed or not.
			sealed := c.flags == nil
			photoID := records.PhotoID(a.key, "local")
			row := map[string]any{"photoId": photoID, "copyId": copyIDOf(trace), "label": "Dana Reyes", "file": file}
			if rows := listOf(t, m, "copies"); len(rows) != 1 || !maps.Equal(rows[0], row) {
				t.Errorf("copies = %v, want %v", rows, row)
			}
			if said := notices(m); strings.Count(said, "unsealed") != 1 {
				t.Errorf("the person is not told once that the file holds the record unsealed: %q", said)
			}
			if bytesOf(t, file) != before {
				t.Error("the imported file changed")
			}
			if entries := h.entries(); len(entries) != 1 || entries[0].Sealed != sealed {
				t.Fatalf("%+v", entries)
			}
			// There is no source photo, so nothing is indexed.
			if _, err := os.Stat(filepath.Join(h.store.Dir, "index")); !os.IsNotExist(err) {
				t.Error("an index was written without a photo:", err)
			}
			if sealed {
				for path, data := range recordsFiles(t, h.store) {
					for what, secret := range map[string]string{"label": "Dana", "name": trace.Name, "photo key": trace.Key, "picture": trace.Picture} {
						if strings.Contains(data, secret) {
							t.Errorf("%s holds the %s", path, what)
						}
					}
				}
			}

			maps.Copy(h.vars, keys)
			if c.noRecordKey {
				delete(h.vars, "LPS_RECORDS_KEY")
			}
			h.tr.shows, h.tr.matched = a.picture, trace.Name
			traced := h.expect(exitOK, "", h.suspect)
			if traced["label"] != "Dana Reyes" || traced["copyId"] != copyIDOf(trace) || traced["photoId"] != photoID {
				t.Errorf("trace = %v", traced)
			}
			hasNone(t, c.name, traced)
			if code := h.run("trace", h.suspect); code != exitOK || !strings.Contains(h.stdout.String(), "For: Dana Reyes\n") {
				t.Fatal(code, h.stdout.String(), h.stderr.String())
			}
			for _, made := range []string{"Photo:", "Made:", "Signed copy:"} {
				if strings.Contains(h.stdout.String(), made) {
					t.Errorf("trace says %q of a copy whose photo it never saw: %s", made, h.stdout.String())
				}
			}
		})
	}
}

func TestImportSaysWhatItDidAtATerminal(t *testing.T) {
	h := newTraceHarness(t)
	a := newShot(1, toward(0.9))
	named := h.recordFile(consoleFile, h.trace(a, "org_01TEST"))
	unnamed := h.trace(a, "org_01TEST")
	other := h.recordFile("opened.json", unnamed)
	bad := h.file("notes.txt", []byte("not a record"))

	if code := h.run("records", "import", named, other, bad); code != exitRefused {
		t.Fatal(code, h.stderr.String())
	}
	h.importKeptItsSecrets(0)
	said := h.stderr.String()
	for _, want := range []string{"2 copies", "1 label", "notes.txt", "record_unreadable", copyIDOf(unnamed), "opened.json", "--for", "unsealed"} {
		if !strings.Contains(said, want) {
			t.Errorf("stderr lacks %q: %s", want, said)
		}
	}
	if h.stdout.Len() != 0 {
		t.Errorf("stdout: %s", h.stdout.String())
	}
}

func TestImportOfAnExportGivesWhatTheFirstComputerHad(t *testing.T) {
	h := newTraceHarness(t)
	a, b, c := newShot(1, toward(0.9)), newShot(2, toward(0.2)), newShot(3, toward(0.1))
	dana, _ := h.lpsCopy(a, h.file("harbour.jpg", jpeg), "--for", "Dana Reyes")
	h.lpsCopy(a, h.file("harbour.jpg", jpeg), "--for", "Sam Roe")
	h.lpsCopy(b, h.file("ferry.jpg", append(slices.Clone(jpeg), 'f')), "--for", "Kim Poe")
	h.lpsCopy(c, h.file("pier.jpg", append(slices.Clone(jpeg), 'p')), "--for", "Lee", "--plain-record")
	// The same photo under an organization, a copy with no label.
	h.keepSealed(h.key, h.trace(b, "org_01TEST"), "org_01TEST", "")

	export := filepath.Join(h.dir, "export.json")
	if code := h.run("records", "export", "-o", export); code != exitOK {
		t.Fatal(code, h.stderr.String())
	}
	sealed := recordsFiles(t, h.store)
	maps.DeleteFunc(sealed, func(path, _ string) bool {
		return strings.Contains(path, ".plain.")
	})
	listed := func() []map[string]any {
		if code := h.run("records", "list", "--json"); code != exitOK {
			t.Fatal(code, h.stdout.String())
		}
		rows := listOf(t, h.json(), "records")
		rows = slices.DeleteFunc(rows, func(r map[string]any) bool { return r["sealed"] == false })
		for _, r := range rows {
			delete(r, "date")
		}
		return rows
	}
	h.tr.shows, h.tr.matched = a.picture, dana.Name
	traced := func() map[string]any {
		m := h.expect(exitOK, "", h.suspect)
		kept := map[string]any{}
		for _, field := range []string{"photoId", "copyId", "label", "photoName", "madeAt", "copyPath", "copyPathFound"} {
			kept[field] = m[field]
		}
		return kept
	}
	wantList, wantTrace := listed(), traced()
	if wantTrace["photoName"] != "harbour.jpg" || wantTrace["copyPath"] == nil {
		t.Fatalf("the first computer has no details to lose: %v", wantTrace)
	}

	var asWritten any
	if err := json.Unmarshal([]byte(bytesOf(t, export)), &asWritten); err != nil {
		t.Fatal(err)
	}
	// Another tool may sort the keys, so that the labels come first, and indent the file.
	sorted, err := json.MarshalIndent(asWritten, "", "  ")
	if err != nil || strings.Index(string(sorted), `"labels"`) > strings.Index(string(sorted), `"records"`) {
		t.Fatal("the keys were not sorted", err)
	}
	for what, file := range map[string]string{"as written": export, "sorted": h.file("sorted.json", sorted)} {
		h.store = records.Store{Dir: filepath.Join(t.TempDir(), "records")}
		h.vars["LPS_RECORDS_DIR"] = h.store.Dir
		m := h.imports(exitOK, "", file)
		if tally(t, m) != [4]int{4, 0, 3, 0} {
			t.Fatalf("%s: %v", what, m)
		}
		byCopy := map[string]string{}
		for _, r := range listOf(t, m, "copies") {
			byCopy[r["copyId"].(string)] = r["label"].(string)
		}
		if !maps.Equal(byCopy, h.labelsHere()) {
			t.Errorf("%s: copies = %v, want %v", what, byCopy, h.labelsHere())
		}
		if said := notices(m); strings.Contains(said, "unsealed") || !strings.Contains(said, "--for") {
			t.Errorf("%s: notices = %q", what, said)
		}
		if got := recordsFiles(t, h.store); !maps.Equal(got, sealed) {
			t.Errorf("%s: the records differ from the exported ones: %d files, want %d", what, len(got), len(sealed))
		}
		if got := listed(); !slices.EqualFunc(got, wantList, maps.Equal) {
			t.Errorf("%s: list = %v, want %v", what, got, wantList)
		}
		if got := traced(); !maps.Equal(got, wantTrace) {
			t.Errorf("%s: trace = %v, want %v", what, got, wantTrace)
		}

		again := h.imports(exitOK, "", file)
		if tally(t, again) != [4]int{0, 4, 0, 0} {
			t.Errorf("%s, again: %v", what, again)
		}
		if got := recordsFiles(t, h.store); !maps.Equal(got, sealed) {
			t.Errorf("%s: a second import changed the records", what)
		}
	}
}

func TestImportTakesTheLabelFromAConsoleFileName(t *testing.T) {
	// The console's own vectors for personInRecordName and copyFileNames. "" is a name that says
	// nobody.
	vectors := map[string]string{
		"2026-12-26_photo--Test Person Two-trace.json":      "Test Person Two",
		"2026-12-26_photo--Test Person Two-trace (1).json":  "Test Person Two",
		"2026-12-26_photo--Test Person Two-trace(1).json":   "Test Person Two",
		"2026-12-26_photo--Test Person Two-trace 2.json":    "Test Person Two",
		"2026-12-26_my-photo-Anne-Marie-trace.json":         "my-photo-Anne-Marie",
		"2026-12-26_beach.holiday--Maria Santos-trace.json": "Maria Santos",
		"2026-12-26_chart-3--Ana-trace.json":                "Ana",
		"2026-12-26_a-b--Ana -- press-trace.json":           "Ana -- press",
		"2026-12-26_copy---Ana-trace.json":                  "-Ana",
		"2026-12-26_x-trace--Ana-trace-trace.json":          "Ana-trace",
		"2026-12-26_beach--Agency (London)-trace.json":      "Agency (London)",
		"2026-12-26_beach--Ana-2-trace.json":                "Ana-2",
		"2026-12-26_beach--李-trace.json":                    "李",
		"2026-12-26_beach--Ana-TRACE.JSON":                  "Ana",
		"photo--ana-trace.json":                             "",
		"trace-reader-1.json":                               "",
		"reader-1.json":                                     "",
		"Trace-Reader.JSON":                                 "",
		"my-trace-.json":                                    "",
		"trace-.json":                                       "",
		"2026-12-26_beach-- -trace.json":                    "",
	}
	h := newTraceHarness(t)
	a := newShot(1, toward(0.9))
	var files []string
	copyIDs := map[string]string{} // by file
	for name := range vectors {
		trace := h.trace(a, "org_01TEST")
		file := h.recordFile(name, trace)
		files, copyIDs[file] = append(files, file), copyIDOf(trace)
	}
	m := h.imports(exitOK, "", files...)
	if tally(t, m)[0] != len(vectors) {
		t.Fatalf("%v", m)
	}
	here := h.labelsHere()
	said := notices(m)
	rows := listOf(t, m, "copies")
	for _, r := range rows {
		file := r["file"].(string)
		want := vectors[filepath.Base(file)]
		if r["label"] != want || here[copyIDs[file]] != want {
			t.Errorf("%s: label %q, kept %q, want %q", filepath.Base(file), r["label"], here[copyIDs[file]], want)
		}
		if told := strings.Contains(said, copyIDs[file]); told != (want == "") {
			t.Errorf("%s: told that it has no label = %v", filepath.Base(file), told)
		}
	}
	if len(rows) != len(vectors) || !strings.Contains(said, "--for") {
		t.Errorf("%d rows, notices %q", len(rows), said)
	}

	// --for then gives the label to every copy that has none, and changes no other.
	m = h.imports(exitOK, "", append(files, "--for", "Press Desk")...)
	if tally(t, m) != [4]int{0, len(vectors), 7, 0} {
		t.Fatalf("%v", m)
	}
	for file, id := range copyIDs {
		want := vectors[filepath.Base(file)]
		if want == "" {
			want = "Press Desk"
		}
		if got := h.labelsHere()[id]; got != want {
			t.Errorf("%s: kept for %q, want %q", filepath.Base(file), got, want)
		}
	}
}

func TestImportWithForNamesEveryTraceRecord(t *testing.T) {
	h := newTraceHarness(t)
	a := newShot(1, toward(0.9))
	named := h.recordFile(consoleFile, h.trace(a, "org_01TEST"))
	unnamed := h.recordFile("opened.json", h.trace(a, "org_01TEST"))
	m := h.imports(exitOK, "", "--for", "The Weekly", named, unnamed)
	for _, r := range listOf(t, m, "copies") {
		if r["label"] != "The Weekly" {
			t.Errorf("%v", r)
		}
	}
	for id, got := range h.labelsHere() {
		if got != "The Weekly" {
			t.Errorf("copy %s is kept for %q", id, got)
		}
	}

	fresh := h.recordFile("fresh.json", h.trace(newShot(2, toward(0.2)), "org_01TEST"))
	before := recordsFiles(t, h.store)
	for what, args := range map[string][]string{
		"blank":     {"--for", "  ", fresh},
		"empty":     {"--for=", fresh},
		"not UTF-8": {"--for", "Ana\xff", fresh},
		"no file":   {"--for", "Ana"},
	} {
		h.imports(exitUsage, "usage", args...)
		if !maps.Equal(recordsFiles(t, h.store), before) {
			t.Errorf("%s: something was written", what)
		}
	}
}

func TestImportDropsTerminalControlsFromNames(t *testing.T) {
	h := newTraceHarness(t)
	a := newShot(1, toward(0.9))
	fromName := h.recordFile("2026-12-26_p--Ana "+hostile+"-trace.json", h.trace(a, "org_01TEST"))
	unnamed := h.recordFile("opened "+hostile+".json", h.trace(a, "org_01TEST"))
	bad := h.file("notes "+hostile+".txt", []byte("not a record"))
	for _, args := range [][]string{{fromName, unnamed, bad}, {"--for", "Bo " + hostile, fromName, unnamed, bad}} {
		if code := h.run(append([]string{"records", "import"}, args...)...); code != exitRefused {
			t.Fatal(code, h.stderr.String())
		}
		assertTerminalSafe(t, "stdout", h.stdout.String())
		assertTerminalSafe(t, "stderr", h.stderr.String())
		m := h.imports(exitRefused, "record_unreadable", args...)
		for _, list := range []string{"copies", "skipped"} {
			for _, r := range listOf(t, m, list) {
				for field, v := range r {
					assertTerminalSafe(t, list+" "+field, v.(string))
				}
			}
		}
		assertTerminalSafe(t, "notices", notices(m))
		if message, _ := failureOf(m); message == "" {
			t.Fatal("no message")
		} else {
			assertTerminalSafe(t, "message", message)
		}
	}
}

func TestImportLeavesWhatIsHereAsItIs(t *testing.T) {
	setup := func(t *testing.T) (*traceHarness, shot, records.Trace, string) {
		h := newTraceHarness(t)
		a := newShot(1, toward(0.9))
		trace := h.trace(a, "org_01TEST")
		return h, a, trace, h.recordFile(consoleFile, trace)
	}

	t.Run("a copy without a label gets one, and keeps its organization", func(t *testing.T) {
		h, _, trace, file := setup(t)
		r := h.keepSealed(h.key, trace, "org_01TEST", "")
		before := recordsFiles(t, h.store)
		m := h.imports(exitOK, "", file)
		if tally(t, m) != [4]int{0, 1, 1, 0} || listOf(t, m, "copies")[0]["photoId"] != r.PhotoID {
			t.Fatalf("%v", m)
		}
		after := recordsFiles(t, h.store)
		for path, data := range before {
			if after[path] != data {
				t.Errorf("%s changed", path)
			}
		}
		if len(after) != len(before)+1 || h.labelsHere()[r.CopyID] != "Dana Reyes" {
			t.Errorf("%d files, labels %v", len(after), h.labelsHere())
		}

		// Another label: the one here stays, and the file is named.
		m = h.imports(exitOK, "", file, "--for", "Sam Roe")
		if tally(t, m) != [4]int{0, 1, 0, 0} || listOf(t, m, "copies")[0]["label"] != "Dana Reyes" {
			t.Errorf("%v", m)
		}
		if said := notices(m); !strings.Contains(said, filepath.Base(file)) || !strings.Contains(said, "Dana Reyes") {
			t.Errorf("notices = %q", said)
		}
		if !maps.Equal(recordsFiles(t, h.store), after) {
			t.Error("another label changed the records")
		}
	})

	t.Run("two files of one copy, the first wins", func(t *testing.T) {
		h, _, trace, _ := setup(t)
		first := h.recordFile("2026-12-26_p--Ann-trace.json", trace)
		second := h.recordFile("2026-12-26_p--Bob-trace.json", trace)
		m := h.imports(exitOK, "", first, second)
		if tally(t, m) != [4]int{1, 1, 1, 0} || h.labelsHere()[copyIDOf(trace)] != "Ann" {
			t.Fatalf("%v", m)
		}
		if said := notices(m); !strings.Contains(said, filepath.Base(second)) {
			t.Errorf("the second file is not named: %q", said)
		}
	})

	t.Run("a plain copy is not sealed beside itself", func(t *testing.T) {
		h, a, _, _ := setup(t)
		_, kept := h.plain(a, "org_01TEST", "Kim Poe")
		file := h.recordFile(consoleFile, kept)
		before := recordsFiles(t, h.store)
		if m := h.imports(exitOK, "", file); tally(t, m) != [4]int{0, 1, 0, 0} {
			t.Fatalf("%v", m)
		}
		if !maps.Equal(recordsFiles(t, h.store), before) {
			t.Error("the records changed")
		}
	})

	t.Run("a plain copy without a label gets a plain one", func(t *testing.T) {
		h, a, _, _ := setup(t)
		_, kept := h.plain(a, "org_01TEST", "")
		file := h.recordFile(consoleFile, kept)
		if m := h.imports(exitOK, "", file); tally(t, m) != [4]int{0, 1, 1, 0} {
			t.Fatalf("%v", m)
		}
		if entries := h.entries(); len(entries) != 1 || entries[0].Sealed || entries[0].PlainLabel != "Dana Reyes" || entries[0].PlainDetails != nil {
			t.Errorf("%+v", entries)
		}
	})

	t.Run("--plain-record cannot label a sealed copy", func(t *testing.T) {
		h, _, trace, file := setup(t)
		h.keepSealed(h.key, trace, "org_01TEST", "")
		before := recordsFiles(t, h.store)
		m := h.imports(exitRefused, "no_records_key", "--plain-record", file)
		if tally(t, m) != [4]int{0, 0, 0, 1} || !maps.Equal(recordsFiles(t, h.store), before) {
			t.Fatalf("%v", m)
		}
		h.imports(exitOK, "", file)
		m = h.imports(exitOK, "", "--plain-record", file)
		if tally(t, m) != [4]int{0, 1, 0, 0} || strings.Contains(notices(m), "No label") {
			t.Errorf("a sealed copy with a label: %v", m)
		}
		// Who it is for cannot be read without the key, so a label asked for is not dropped quietly.
		m = h.imports(exitOK, "", "--plain-record", "--for", "Eli", file)
		if said := notices(m); !strings.Contains(said, "Eli was not used") || !strings.Contains(said, "records key") {
			t.Errorf("notices %q", said)
		}
	})

	stranger, err := records.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	for what, c := range map[string]struct {
		code string
		keep func(t *testing.T, h *traceHarness, trace records.Trace)
	}{
		"the photo here is sealed to another key": {"record_other_key", func(t *testing.T, h *traceHarness, trace records.Trace) {
			h.keepSealed(stranger, trace, "org_01TEST", "")
		}},
		"the label here is sealed to another key": {"record_other_key", func(t *testing.T, h *traceHarness, trace records.Trace) {
			r := h.keepSealed(h.key, trace, "org_01TEST", "")
			l, err := stranger.SealLabel(r.PhotoID, r.CopyID, "Kim Poe")
			if err != nil {
				t.Fatal(err)
			}
			if err := h.store.AddLabel(l); err != nil {
				t.Fatal(err)
			}
		}},
		"the copy here was changed": {"record_does_not_open", func(t *testing.T, h *traceHarness, trace records.Trace) {
			r := h.keepSealed(h.key, trace, "org_01TEST", "")
			path := filepath.Join(h.store.Dir, r.PhotoID, r.CopyID+".json")
			r.Copy = flipped(t, r.Copy)
			data, _ := json.Marshal(records.Record{Version: r.Version, OrgID: r.OrgID, PhotoID: r.PhotoID, CopyID: r.CopyID, Copy: r.Copy})
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(what, func(t *testing.T) {
			h, _, trace, file := setup(t)
			c.keep(t, h, trace)
			before := recordsFiles(t, h.store)
			m := h.imports(exitRefused, c.code, file)
			if tally(t, m) != [4]int{0, 0, 0, 1} || !maps.Equal(recordsFiles(t, h.store), before) {
				t.Errorf("%v", m)
			}
			if said := notices(m); strings.Contains(said, "delete them") {
				t.Errorf("a file that was not imported may be deleted: %q", said)
			}
		})
	}

	for what, keep := range map[string]func(h *traceHarness, a shot) string{
		"a plain photo": func(h *traceHarness, a shot) string { _, t := h.plain(a, "org_01TEST", "Kim Poe"); return t.PhotoID },
		"a sealed photo": func(h *traceHarness, a shot) string {
			_, r := h.sealed(a, "org_01TEST", "Kim Poe")
			return r.PhotoID
		},
	} {
		t.Run("a plain record that claims the id of "+what+" of another photo key", func(t *testing.T) {
			h, a, _, _ := setup(t)
			claimed := keep(h, a)
			b := newShot(2, toward(0.2))
			other := h.trace(b, "org_01TEST")
			other.PhotoID = claimed
			before := recordsFiles(t, h.store)
			m := h.imports(exitOK, "", "--plain-record", h.recordFile(consoleFile, other))
			if tally(t, m) != [4]int{1, 0, 1, 0} || listOf(t, m, "copies")[0]["photoId"] != records.PhotoID(b.key, "local") {
				t.Errorf("%v", m)
			}
			after := recordsFiles(t, h.store)
			for path, data := range before {
				if after[path] != data {
					t.Errorf("%s changed", path)
				}
			}
			delete(h.vars, "LPS_RECORDS_KEY")
			// A plain record of the kept photo's own key goes in beside it.
			m = h.imports(exitOK, "", "--plain-record", h.recordFile(consoleFile, h.trace(a, "org_01TEST")))
			if tally(t, m) != [4]int{1, 0, 1, 0} {
				t.Errorf("%v", m)
			}
		})
	}

	t.Run("a plain copy of a photo kept unsealed here joins it under its id", func(t *testing.T) {
		h, a, _, _ := setup(t)
		_, kept := h.plain(a, "org_01TEST", "Kim Poe")
		m := h.imports(exitOK, "", "--plain-record", h.recordFile(consoleFile, h.trace(a, "org_01TEST")))
		if tally(t, m) != [4]int{1, 0, 1, 0} || listOf(t, m, "copies")[0]["photoId"] != kept.PhotoID {
			t.Errorf("%v, want photo %s", m, kept.PhotoID)
		}
	})

	t.Run("a new copy of a photo kept under an organization joins it", func(t *testing.T) {
		h, a, _, _ := setup(t)
		r := h.keepSealed(h.key, h.trace(a, "org_01TEST"), "org_01TEST", "Kim Poe")
		// A plain record of the same photo lies under the same id, and sorts before the sealed one.
		plain := h.trace(a, "org_01TEST")
		for copyIDOf(plain) > r.CopyID {
			plain = h.trace(a, "org_01TEST")
		}
		if err := h.store.AddPlain(plain); err != nil {
			t.Fatal(err)
		}
		photo := bytesOf(t, filepath.Join(h.store.Dir, r.PhotoID, "photo.json"))
		next := h.trace(a, "org_01TEST")
		m := h.imports(exitOK, "", h.recordFile(consoleFile, next))
		if rows := listOf(t, m, "copies"); tally(t, m) != [4]int{1, 0, 1, 0} || rows[0]["photoId"] != r.PhotoID {
			t.Fatalf("%v, want photo %s", m, r.PhotoID)
		}
		if bytesOf(t, filepath.Join(h.store.Dir, r.PhotoID, "photo.json")) != photo {
			t.Error("the photo's record changed")
		}
		if dirs, _ := filepath.Glob(filepath.Join(h.store.Dir, "????????????????????????????????")); len(dirs) != 1 {
			t.Errorf("the photo is kept under %d ids", len(dirs))
		}
	})
}

// unmarkedPhoto is a photo's part of an organization that makes no marked copies: a byte 0 and
// the picture, with no photo key, sealed to key as the API seals it.
func unmarkedPhoto(t *testing.T, key *records.Key, org, photoID string, picture []byte) records.Record {
	t.Helper()
	r := records.Record{Version: 1, OrgID: org, PhotoID: photoID, KeyID: key.ID(), Suite: records.Suite}
	r.Index = sealPart(t, key, r, "index", []byte(`{"fingerprintModel":"sscd-1","fingerprint":[1,0,0]}`))
	r.Photo = sealPart(t, key, r, "photo", append([]byte{0}, picture...))
	if photoKey, got, err := key.OpenPhoto(r); err != nil || photoKey != nil || !bytes.Equal(got, picture) {
		t.Fatal("the forged photo does not open as one with no key, so it proves nothing:", err)
	}
	return r
}

// sealPart seals plain as the part of r that kind names, with the public key, which anyone who
// has it can do.
func sealPart(t *testing.T, key *records.Key, r records.Record, kind string, plain []byte) string {
	t.Helper()
	block, _ := pem.Decode(key.PublicPEM())
	// The encapsulation key is the last 1,568 bytes of the public key's DER form.
	public, err := hpke.MLKEM1024().NewPublicKey(block.Bytes[len(block.Bytes)-1568:])
	if err != nil {
		t.Fatal(err)
	}
	enc, sender, err := hpke.NewSender(public, hpke.HKDFSHA384(), hpke.AES256GCM(), []byte("lens-proof-record-v1"))
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := sender.Seal([]byte(strings.Join([]string{"lens-proof-record-v1", r.OrgID, r.KeyID, r.PhotoID, kind}, "|")), plain)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(append(enc, sealed...))
}

// flipped is sealed, in base64, with one bit changed near its end.
func flipped(t *testing.T, sealed string) string {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)-1] ^= 1
	return base64.StdEncoding.EncodeToString(data)
}

func TestImportSkipsWhatItCannotUseAndKeepsTheRest(t *testing.T) {
	h := newTraceHarness(t)
	a := newShot(1, toward(0.9))
	good := h.recordFile(consoleFile, h.trace(a, "org_01TEST"))
	last := h.recordFile("2026-12-26_harbour--Sam Roe-trace.json", h.trace(a, "org_01TEST"))
	broken := func(name string, change func(t *records.Trace)) string {
		trace := h.trace(a, "org_01TEST")
		change(&trace)
		return h.recordFile(name, trace)
	}
	sealedOne, err := h.key.Seal("org_01TEST", h.trace(a, "org_01TEST"), true)
	if err != nil {
		t.Fatal(err)
	}
	photoHalf := records.PlainPhoto{Version: 1, PhotoID: sealedOne.PhotoID, Key: base64.StdEncoding.EncodeToString(a.key), Picture: base64.StdEncoding.EncodeToString(a.picture), FingerprintModel: "sscd-1", Fingerprint: json.RawMessage(`[0.5]`)}

	skip := map[string]string{ // each file, by what its message has to say
		h.file("notes.json", []byte("a note, not JSON")):                                                               "record",
		h.file("empty.json", nil):                                                                                      "record",
		h.file("null.json", []byte("null")):                                                                            "record",
		h.file("list.json", []byte("[1,2]")):                                                                           "record",
		h.recordFile("sealed.json", sealedOne):                                                                         "lps records open",
		h.recordFile("photo.plain.json", photoHalf):                                                                    "name",
		broken("name.json", func(t *records.Trace) { t.Name = "abcd" }):                                                "name",
		broken("id.json", func(t *records.Trace) { t.PhotoID = "../../x" }):                                            "photoId",
		broken("later.json", func(t *records.Trace) { t.Version = 2 }):                                                 "version",
		broken("text.json", func(t *records.Trace) { t.Picture = base64.StdEncoding.EncodeToString([]byte("hello")) }): "picture",
		mkdir(t, filepath.Join(h.dir, "a folder")):                                                                     "not a file",
		filepath.Join(h.dir, "no such.json"):                                                                           "no such",
		h.file("big.json", make([]byte, 5<<20)):                                                                        "too large",
		broken("key.PEM", func(*records.Trace) {}):                                                                     ".pem",
		filepath.Join(h.dir, "records-key.pem"):                                                                        ".pem",
	}
	if os.Geteuid() != 0 {
		locked := broken("locked.json", func(*records.Trace) {})
		if err := os.Chmod(locked, 0); err != nil {
			t.Fatal(err)
		}
		skip[locked] = "permission"
	}
	args := []string{good}
	before := map[string]string{}
	for file := range skip {
		args = append(args, file)
		if info, err := os.Stat(file); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o400 != 0 {
			before[file] = bytesOf(t, file)
		}
	}
	args = append(args, last)

	for run, want := range [][4]int{{2, 0, 2, len(skip)}, {0, 2, 0, len(skip)}} {
		m := h.imports(exitRefused, "record_unreadable", args...)
		if tally(t, m) != want {
			t.Fatalf("run %d: %v", run, tally(t, m))
		}
		said := map[string]string{}
		for _, r := range listOf(t, m, "skipped") {
			if r["code"] != "record_unreadable" {
				t.Errorf("%v", r)
			}
			said[r["file"].(string)] = r["message"].(string)
		}
		for file, word := range skip {
			if !strings.Contains(strings.ToLower(said[file]), strings.ToLower(word)) {
				t.Errorf("%s: message %q, want it to say %q", filepath.Base(file), said[file], word)
			}
		}
		if len(h.entries()) != 2 {
			t.Fatalf("run %d: %d copies here", run, len(h.entries()))
		}
	}
	for file, data := range before {
		if bytesOf(t, file) != data {
			t.Errorf("%s changed", file)
		}
	}
}

// exportOf is the export of a fresh store that holds one labelled copy of each shot, sealed to
// key, and the records of those copies.
func (h *traceHarness) exportOf(key *records.Key, shots ...shot) (records.Export, []records.Record) {
	h.t.Helper()
	old := h.store
	h.store = records.Store{Dir: filepath.Join(h.t.TempDir(), "records")}
	defer func() { h.store = old }()
	var kept []records.Record
	for i, s := range shots {
		kept = append(kept, h.keepSealed(key, h.trace(s, "org_01TEST"), "org_01TEST", "Reader "+string(rune('A'+i))))
	}
	export, _, err := h.store.Export()
	if err != nil {
		h.t.Fatal(err)
	}
	return export, kept
}

func TestImportSkipsWhatAnExportHoldsThatItCannotUse(t *testing.T) {
	stranger, err := records.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	a, b := newShot(1, toward(0.9)), newShot(2, toward(0.2))
	// copyOf is where the export holds the sealed name of the copy r.
	copyOf := func(e records.Export, r records.Record) int {
		return slices.IndexFunc(e.Records, func(x records.Record) bool { return x.CopyID == r.CopyID })
	}

	t.Run("sealed to another key", func(t *testing.T) {
		h := newTraceHarness(t)
		export, _ := h.exportOf(stranger, a, b)
		file := h.recordFile("export.json", export)
		good := h.recordFile(consoleFile, h.trace(newShot(3, toward(0.1)), "org_01TEST"))
		m := h.imports(exitRefused, "record_other_key", file, good)
		for _, r := range listOf(t, m, "skipped") {
			if r["code"] != "record_other_key" || r["file"] != file {
				t.Errorf("%v", r)
			}
		}
		if got := tally(t, m); got[0] != 1 || got[2] != 1 || got[3] == 0 || len(h.entries()) != 1 {
			t.Errorf("%v, %d here", got, len(h.entries()))
		}
		if _, hint := failureOf(m); !strings.Contains(hint, "--key-file") {
			t.Errorf("hint %q", hint)
		}
	})

	for what, c := range map[string]struct {
		code   string
		change func(e *records.Export, r records.Record)
	}{
		"a changed copy": {"record_does_not_open", func(e *records.Export, r records.Record) {
			i := copyOf(*e, r)
			e.Records[i].Copy = flipped(t, e.Records[i].Copy)
		}},
		"a copy of a later version": {"record_unreadable", func(e *records.Export, r records.Record) {
			e.Records[copyOf(*e, r)].Version = 2
		}},
		"a copy whose id is a path": {"record_unreadable", func(e *records.Export, r records.Record) {
			e.Records[copyOf(*e, r)].CopyID = "../../escape"
		}},
		"a copy without its photo": {"record_unreadable", func(e *records.Export, r records.Record) {
			e.Records = slices.DeleteFunc(e.Records, func(x records.Record) bool { return x.PhotoID == r.PhotoID && x.Photo != "" })
		}},
		"a changed photo": {"record_does_not_open", func(e *records.Export, r records.Record) {
			i := slices.IndexFunc(e.Records, func(x records.Record) bool { return x.PhotoID == r.PhotoID && x.Photo != "" })
			e.Records[i].Photo = flipped(t, e.Records[i].Photo)
		}},
		"a record over the size limit": {"record_unreadable", func(e *records.Export, r records.Record) {
			// Last among the records, so that everything before it is whole.
			e.Records = append(e.Records, records.Record{Version: 1, OrgID: strings.Repeat("o", 5<<20), PhotoID: r.PhotoID})
		}},
	} {
		t.Run(what, func(t *testing.T) {
			h := newTraceHarness(t)
			export, kept := h.exportOf(h.key, a, b)
			c.change(&export, kept[1])
			m := h.imports(exitRefused, c.code, h.recordFile("export.json", export))
			here := h.labelsHere()
			if here[kept[0].CopyID] != "Reader A" && what != "a record over the size limit" {
				t.Errorf("the other copy was not kept: %v, %v", here, m["skipped"])
			}
			if what == "a record over the size limit" {
				if here[kept[0].CopyID] != "" || len(here) != 2 {
					// The labels come after the records, so they were not read.
					t.Errorf("%v, %v", here, m["skipped"])
				}
				return
			}
			if _, there := here[kept[1].CopyID]; there {
				t.Errorf("the copy was kept: %v", here)
			}
			for path := range recordsFiles(t, h.store) {
				if strings.HasSuffix(path, kept[1].CopyID+".label") {
					t.Error("a label was kept without its copy")
				}
			}
			if _, err := os.Stat(filepath.Join(h.dir, "escape.json")); !os.IsNotExist(err) {
				t.Error("a file was written outside the store")
			}
		})
	}

	t.Run("a photo that has no marked copies", func(t *testing.T) {
		h := newTraceHarness(t)
		export, kept := h.exportOf(h.key, a)
		alone := unmarkedPhoto(t, h.key, "org_01TEST", strings.Repeat("ab", 16), smallJPEG)
		export.Records = append(export.Records, alone)
		m := h.imports(exitOK, "", h.recordFile("export.json", export))
		if tally(t, m) != [4]int{1, 0, 1, 0} || m["photosWithoutCopies"] != 1.0 {
			t.Errorf("%v", m)
		}
		if here := h.labelsHere(); here[kept[0].CopyID] != "Reader A" {
			t.Errorf("copies here = %v", here)
		}
		if _, err := h.store.SealedOf(alone.PhotoID, ""); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the photo was kept: %v", err)
		}
		if notices, _ := json.Marshal(m["notices"]); !strings.Contains(string(notices), "1 photo with no marked copies") {
			t.Errorf("notices = %s", notices)
		}
	})

	// A photo of an organization that makes no marked copies has no photo key, so nothing ties it
	// to its id, and it can be put under any.
	t.Run("a photo with no photo key", func(t *testing.T) {
		h := newTraceHarness(t)
		export, kept := h.exportOf(h.key, a, b)
		i := slices.IndexFunc(export.Records, func(x records.Record) bool { return x.PhotoID == kept[1].PhotoID && x.Photo != "" })
		genuine := export.Records[i]
		export.Records[i] = unmarkedPhoto(t, h.key, genuine.OrgID, genuine.PhotoID, jpeg)
		m := h.imports(exitRefused, "record_unreadable", h.recordFile("forged.json", export))
		if message, _ := failureOf(m); !strings.Contains(message, "no marked copies to trace") || !strings.Contains(message, genuine.PhotoID) {
			t.Errorf("message = %q", message)
		}
		if here := h.labelsHere(); here[kept[0].CopyID] != "Reader A" || len(here) != 1 {
			t.Errorf("copies here = %v", here)
		}
		if _, err := h.store.SealedOf(genuine.PhotoID, ""); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the photo was kept: %v", err)
		}
		// So it is not in the way of the genuine one.
		export.Records[i] = genuine
		h.imports(exitOK, "", h.recordFile("genuine.json", export))
		if here := h.labelsHere(); here[kept[1].CopyID] != "Reader B" {
			t.Errorf("copies here = %v", here)
		}
	})

	t.Run("a changed label", func(t *testing.T) {
		h := newTraceHarness(t)
		export, _ := h.exportOf(h.key, a, b)
		export.Labels[0].Label = flipped(t, export.Labels[0].Label)
		m := h.imports(exitRefused, "record_does_not_open", h.recordFile("export.json", export))
		if tally(t, m) != [4]int{2, 0, 1, 1} {
			t.Errorf("%v", m)
		}
	})

	t.Run("the label here is sealed to another key", func(t *testing.T) {
		h := newTraceHarness(t)
		export, kept := h.exportOf(h.key, a)
		file := h.recordFile("export.json", export)
		h.imports(exitOK, "", file)
		l, err := stranger.SealLabel(kept[0].PhotoID, kept[0].CopyID, "Kim Poe")
		if err != nil {
			t.Fatal(err)
		}
		writeLabel(t, filepath.Join(h.store.Dir, l.PhotoID, l.CopyID+".label"), l)
		before := recordsFiles(t, h.store)
		m := h.imports(exitRefused, "record_other_key", file)
		if tally(t, m) != [4]int{0, 1, 0, 1} || !maps.Equal(recordsFiles(t, h.store), before) || strings.Contains(notices(m), "No label") {
			t.Errorf("%v", m)
		}
	})

	t.Run("the copy here was changed", func(t *testing.T) {
		h := newTraceHarness(t)
		export, kept := h.exportOf(h.key, a)
		file := h.recordFile("export.json", export)
		h.imports(exitOK, "", file)
		path := filepath.Join(h.store.Dir, kept[0].PhotoID, kept[0].CopyID+".json")
		var r records.Record
		if err := json.Unmarshal([]byte(bytesOf(t, path)), &r); err != nil {
			t.Fatal(err)
		}
		r.Copy = flipped(t, r.Copy)
		writeLabel(t, path, r)
		before := recordsFiles(t, h.store)
		m := h.imports(exitRefused, "record_does_not_open", file)
		if tally(t, m) != [4]int{0, 0, 0, 1} || !maps.Equal(recordsFiles(t, h.store), before) {
			t.Errorf("%v", m)
		}
	})

	for name, flags := range map[string][]string{
		"the label here is in the plain form":             {"--plain-record"},
		"the label here is kept under another photo's id": nil,
	} {
		t.Run(name, func(t *testing.T) {
			h := newTraceHarness(t)
			trace := h.trace(a, "org_01TEST")
			here := h.store
			h.store = records.Store{Dir: filepath.Join(t.TempDir(), "records")}
			h.keepSealed(h.key, trace, "org_01TEST", "Reader A")
			export, _, err := h.store.Export()
			if err != nil {
				t.Fatal(err)
			}
			h.store = here
			h.imports(exitOK, "", append(flags, h.recordFile(consoleFile, trace))...)

			file := h.recordFile("export.json", export)
			for _, want := range [][4]int{{1, 0, 0, 0}, {0, 1, 0, 0}} {
				m := h.imports(exitOK, "", file)
				if tally(t, m) != want || listOf(t, m, "copies")[0]["label"] != "Dana Reyes" {
					t.Fatalf("want %v: %v", want, m)
				}
				if said := notices(m); !strings.Contains(said, "export.json") || !strings.Contains(said, "Reader A") || !strings.Contains(said, "Dana Reyes") {
					t.Errorf("notices = %q", said)
				}
			}
			if got := h.labelsHere()[copyIDOf(trace)]; got != "Dana Reyes" {
				t.Errorf("labels = %q", got)
			}
			h.tr.shows, h.tr.matched = a.picture, trace.Name
			if traced := h.expect(exitOK, "", h.suspect); traced["label"] != "Dana Reyes" {
				t.Errorf("trace = %v", traced)
			}
		})
	}

	t.Run("a copy of another organization than its photo", func(t *testing.T) {
		h := newTraceHarness(t)
		export, kept := h.exportOf(h.key, a)
		r := &export.Records[copyOf(export, kept[0])]
		name, err := records.OpenCopy(a.key, *r)
		if err != nil {
			t.Fatal(err)
		}
		// Sealed as lps seals a copy, for another organization and this photo's id.
		r.OrgID = "org_other"
		secret, err := hkdf.Key(sha512.New384, a.key, []byte(r.OrgID+"|"+r.CopyID), "lens-proof-copy-key-v1", 32)
		if err != nil {
			t.Fatal(err)
		}
		block, err := aes.NewCipher(secret)
		if err != nil {
			t.Fatal(err)
		}
		aead, err := cipher.NewGCMWithRandomNonce(block)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := hexenc.DecodeString(name)
		r.Copy = base64.StdEncoding.EncodeToString(aead.Seal(nil, nil, raw,
			[]byte("lens-proof-record-v1|"+r.OrgID+"|"+r.PhotoID+"|copy:"+r.CopyID)))
		if got, err := records.OpenCopy(a.key, *r); err != nil || got != name {
			t.Fatal("the forged copy does not open by itself, so this proves nothing:", err)
		}
		m := h.imports(exitRefused, "record_does_not_open", h.recordFile("export.json", export))
		if tally(t, m) != [4]int{0, 0, 0, 1} {
			t.Errorf("%v", m)
		}
		for _, e := range h.entries() {
			if e.CopyID != "" {
				t.Error("kept a copy that lps trace cannot open")
			}
		}
	})

	t.Run("a file of a later version, and a damaged one", func(t *testing.T) {
		h := newTraceHarness(t)
		export, _ := h.exportOf(h.key, a, b)
		later := export
		later.Version = 2
		data, _ := json.Marshal(export)
		for what, file := range map[string]string{
			"a later version": h.recordFile("later.json", later),
			"two in one":      h.file("twice.json", append(slices.Clone(data), data...)),
			"cut off":         h.file("cut.json", data[:len(data)/2]),
		} {
			m := h.imports(exitRefused, "record_unreadable", file)
			if rows := listOf(t, m, "skipped"); len(rows) == 0 || rows[0]["file"] != file {
				t.Errorf("%s: %v", what, m)
			}
			h.entries() // every file kept is whole
		}
	})

	t.Run("--for and --plain-record are for trace records", func(t *testing.T) {
		h := newTraceHarness(t)
		export, _ := h.exportOf(h.key, a)
		file := h.recordFile("export.json", export)
		for _, flags := range [][]string{{"--for", "Sam"}, {"--plain-record"}} {
			m := h.imports(exitRefused, "usage", append(flags, file)...)
			if tally(t, m) != [4]int{0, 0, 0, 1} || len(h.entries()) != 0 {
				t.Errorf("%v: %v", flags, m)
			}
		}
	})
}

// A file can hold millions of records that are wrong in form. They are dropped as they are read,
// and the answer lists at most 100 of the things skipped, and counts them all.
func TestImportListsAtMostAHundredOfWhatItSkipped(t *testing.T) {
	a := newShot(1, toward(0.9))
	t.Run("the list is short, and the count is whole", func(t *testing.T) {
		h := newTraceHarness(t)
		export, _ := h.exportOf(h.key, a)
		for range 150 {
			export.Records = append(export.Records, records.Record{})
			export.Labels = append(export.Labels, records.Label{})
		}
		args := []string{h.recordFile("export.json", export), h.file("notes.txt", []byte("not a record"))}
		m := h.imports(exitRefused, "record_unreadable", args...)
		if tally(t, m) != [4]int{1, 0, 1, 100} || m["skippedCount"] != float64(301) {
			t.Errorf("%v, skippedCount = %v", tally(t, m), m["skippedCount"])
		}
		if message, _ := failureOf(m); !strings.Contains(message, "And 300 more.") {
			t.Errorf("message = %q", message)
		}
		if code := h.run(append([]string{"records", "import"}, args...)...); code != exitRefused {
			t.Fatal(code)
		}
		said := h.stderr.String()
		if n := strings.Count(said, "Skipped "); n != 101 || !strings.Contains(said, "Skipped 201 more, not listed.") {
			t.Errorf("%d lines that say Skipped", n)
		}
	})

	for what, add := range map[string]func(e *records.Export){
		"records": func(e *records.Export) { e.Records = append(e.Records, records.Record{}) },
		"labels":  func(e *records.Export) { e.Labels = append(e.Labels, records.Label{}) },
	} {
		t.Run("wrong "+what+" are not held until the file was read", func(t *testing.T) {
			h := newTraceHarness(t)
			export, kept := h.exportOf(h.key, a)
			// A copy whose photo is missing fails only once the whole file was read.
			export.Records = slices.DeleteFunc(export.Records, func(r records.Record) bool { return r.Photo != "" })
			export.Labels = []records.Label{}
			for range 100 {
				add(&export)
			}
			m := h.imports(exitRefused, "record_unreadable", h.recordFile("export.json", export))
			for _, row := range listOf(t, m, "skipped") {
				if strings.Contains(row["message"].(string), kept[0].CopyID) {
					t.Fatalf("%v", row)
				}
			}
			if m["skippedCount"] != float64(101) {
				t.Errorf("skippedCount = %v", m["skippedCount"])
			}
		})
	}

	// A record with its ids and a wrong form is named once, and not again for its label.
	t.Run("a wrong copy is not named again for its label", func(t *testing.T) {
		h := newTraceHarness(t)
		export, kept := h.exportOf(h.key, a)
		for i := range export.Records {
			if export.Records[i].CopyID == kept[0].CopyID {
				export.Records[i].Version = 2
			}
		}
		m := h.imports(exitRefused, "record_unreadable", h.recordFile("export.json", export))
		if tally(t, m) != [4]int{0, 0, 0, 1} || m["skippedCount"] != float64(1) {
			t.Errorf("%v", m)
		}
	})
}

// Two runs can import at once, and the store takes a label that is there already as written. What
// is reported has to be what is kept.
func TestImportReportsTheLabelThatIsKept(t *testing.T) {
	a := newShot(1, toward(0.9))
	// plant writes the label that another run writes first.
	plant := func(h *traceHarness, trace records.Trace, sealed bool) {
		var err error
		if sealed {
			var l records.Label
			if l, err = h.key.SealLabel(trace.PhotoID, copyIDOf(trace), "Kim Poe"); err == nil {
				err = h.store.AddLabel(l)
			}
		} else {
			err = h.store.AddPlainLabel(trace.PhotoID, copyIDOf(trace), "Kim Poe", nil)
		}
		if err != nil {
			h.t.Fatal(err)
		}
	}
	said := func(t *testing.T, notices string) {
		t.Helper()
		if !strings.Contains(notices, "Kim Poe") || !strings.Contains(notices, "The label Sam was not used") {
			t.Errorf("notices = %q", notices)
		}
	}

	for name, flags := range map[string][]string{"sealed": nil, "unsealed": {"--plain-record"}} {
		t.Run("beside a new copy, "+name, func(t *testing.T) {
			h := newTraceHarness(t)
			trace := h.trace(a, "local")
			plant(h, trace, flags == nil)
			m := h.imports(exitOK, "", append(flags, "--for", "Sam", h.recordFile("record.json", trace))...)
			if tally(t, m) != [4]int{1, 0, 0, 0} || listOf(t, m, "copies")[0]["label"] != "Kim Poe" {
				t.Errorf("%v", m)
			}
			said(t, notices(m))
		})

		t.Run("beside a copy that was here, "+name, func(t *testing.T) {
			h := newTraceHarness(t)
			trace := h.trace(a, "local")
			h.imports(exitOK, "", append(flags, h.recordFile("record.json", trace))...)
			before := h.entries() // what this run saw, before the other one wrote
			plant(h, trace, flags == nil)
			c := &cmd{asJSON: true}
			key := h.key
			if flags != nil {
				key = nil
			}
			im := &importer{c: c, store: h.store, key: key}
			im.alreadyHere("record.json", trace, before, "Sam")
			if im.labels != 0 || len(im.skipped) != 0 || len(im.copies) != 1 || im.copies[0].Label != "Kim Poe" {
				t.Errorf("%d labels, skipped %v, copies %v", im.labels, im.skipped, im.copies)
			}
			said(t, strings.Join(c.notices, "\n"))
		})
	}

	// A label of an export whose place is taken by something that does not read, here a link that
	// leads nowhere, is not reported as kept.
	t.Run("of an export, where nothing can be read back", func(t *testing.T) {
		h := newTraceHarness(t)
		export, kept := h.exportOf(h.key, a)
		dir := filepath.Join(h.store.Dir, kept[0].PhotoID)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(h.dir, "nowhere"), filepath.Join(dir, kept[0].CopyID+".label")); err != nil {
			t.Fatal(err)
		}
		m := h.imports(exitRefused, "record_write_failed", h.recordFile("export.json", export))
		if tally(t, m) != [4]int{1, 0, 0, 1} {
			t.Errorf("%v", m)
		}
	})
}

func TestImportSaysWhenALabelIsKeptUnsealed(t *testing.T) {
	h := newTraceHarness(t)
	trace := h.trace(newShot(1, toward(0.9)), "local")
	file := h.recordFile("record.json", trace)
	h.imports(exitOK, "", "--plain-record", file)
	m := h.imports(exitOK, "", "--for", "Sam Roe", file)
	if tally(t, m) != [4]int{0, 1, 1, 0} {
		t.Fatalf("%v", m)
	}
	if said := notices(m); !strings.Contains(said, "copy "+copyIDOf(trace)+" is kept unsealed here, so its label is unsealed too") {
		t.Errorf("notices = %q", said)
	}
	// Nothing to say when no label is written, or when the label is sealed beside a sealed copy.
	if said := notices(h.imports(exitOK, "", "--for", "Sam Roe", file)); strings.Contains(said, "unsealed too") {
		t.Errorf("notices = %q", said)
	}
	other := h.trace(newShot(2, toward(0.2)), "local")
	m = h.imports(exitOK, "", "--for", "Sam Roe", h.recordFile("other.json", other))
	if said := notices(m); strings.Contains(said, "unsealed too") {
		t.Errorf("notices = %q", said)
	}
}

// A record whose picture lps trace could not send would make every trace that compares it fail.
// cmykJPEG is a blank JPEG of four colours, which Go reads and the API does not.
func cmykJPEG(t *testing.T) []byte {
	t.Helper()
	b := []byte{0xFF, 0xD8, 0xFF, 0xEE, 0, 14, 'A', 'd', 'o', 'b', 'e', 0, 100, 0, 0, 0, 0, 0, 0xFF, 0xDB, 0, 67, 0}
	b = append(b, bytes.Repeat([]byte{1}, 64)...)
	b = append(b, 0xFF, 0xC0, 0, 20, 8, 0, 8, 1, 0, 4, 1, 0x11, 0, 2, 0x11, 0, 3, 0x11, 0, 4, 0x11, 0)
	for _, table := range []byte{0x00, 0x10} { // one code of one bit, which ends the block
		b = append(b, 0xFF, 0xC4, 0, 20, table, 1)
		b = append(b, make([]byte, 16)...)
	}
	b = append(b, 0xFF, 0xDA, 0, 14, 4, 1, 0, 2, 0, 3, 0, 4, 0, 0, 63, 0)
	b = append(b, make([]byte, 32)...)
	b = append(b, 0xFF, 0xD9)
	if m, err := stdjpeg.Decode(bytes.NewReader(b)); err != nil || m.ColorModel() != color.CMYKModel {
		t.Fatalf("the picture does not decode as CMYK, so it proves nothing: %v", err)
	}
	return b
}

func TestImportSkipsARecordWhosePictureTraceCouldNotSend(t *testing.T) {
	var pngPicture bytes.Buffer
	if err := png.Encode(&pngPicture, image.NewGray(image.Rect(0, 0, 256, 8))); err != nil {
		t.Fatal(err)
	}
	padded := func(n int) []byte { return append(bytes.Clone(smallJPEG), make([]byte, n-len(smallJPEG))...) }
	// Enough grain that cutting its end leaves the whole header and part of the picture.
	grain := image.NewGray(image.Rect(0, 0, 256, 64))
	for i := range grain.Pix {
		grain.Pix[i] = byte(i * 37)
	}
	var grainy bytes.Buffer
	if err := stdjpeg.Encode(&grainy, grain, nil); err != nil {
		t.Fatal(err)
	}
	for what, c := range map[string]struct {
		picture []byte
		taken   bool
	}{
		"a JPEG":                   {picture: smallJPEG, taken: true},
		"a PNG":                    {picture: pngPicture.Bytes()},
		"a CMYK JPEG":              {picture: cmykJPEG(t)},
		"1,000,000 bytes":          {picture: padded(1_000_000), taken: true},
		"1,000,001 bytes":          {picture: padded(1_000_001)},
		"only the start of a JPEG": {picture: jpeg},
		"a JPEG that is cut off":   {picture: grainy.Bytes()[:grainy.Len()-100]},
		"a side under 8 pixels":    {picture: jpegOf(7, 256)},
		"both sides under 256":     {picture: jpegOf(255, 255)},
		"2,048 pixels on one side": {picture: jpegOf(2048, 8), taken: true},
		"a side over 2,048 pixels": {picture: jpegOf(8, 2049)},
		// Each scan costs work over the whole picture, and a decoder cannot be stopped.
		"four scans":           {picture: scanned(t, grainy.Bytes(), 4), taken: true},
		"five scans":           {picture: scanned(t, grainy.Bytes(), 5)},
		"not a picture at all": {picture: []byte("GIF89a")},
	} {
		t.Run(what, func(t *testing.T) {
			h := newTraceHarness(t)
			a := newShot(1, toward(0.9))
			a.picture = c.picture
			export, _ := h.exportOf(h.key, a)
			for form, file := range map[string]string{
				"a trace record": h.recordFile(consoleFile, h.trace(a, "org_01TEST")),
				"an export":      h.recordFile("export.json", export),
			} {
				h.store = records.Store{Dir: filepath.Join(t.TempDir(), "records")}
				h.vars["LPS_RECORDS_DIR"] = h.store.Dir
				if c.taken {
					if m := h.imports(exitOK, "", file); tally(t, m)[0] != 1 {
						t.Errorf("%s: %v", form, m)
					}
					continue
				}
				m := h.imports(exitRefused, "record_unreadable", file)
				if message, _ := failureOf(m); !strings.Contains(message, "picture") {
					t.Errorf("%s: message = %q", form, message)
				}
				if tally(t, m)[0] != 0 || len(h.entries()) != 0 {
					t.Errorf("%s: %v", form, m)
				}
			}
		})
	}
}

// scanned is a JPEG of one scan with that scan written n times, which Go decodes all the same.
func scanned(t *testing.T, picture []byte, n int) []byte {
	t.Helper()
	start, end := bytes.Index(picture, []byte{0xFF, 0xDA}), len(picture)-2
	out := append(bytes.Clone(picture[:start]), bytes.Repeat(picture[start:end], n)...)
	out = append(out, picture[end:]...)
	if _, err := stdjpeg.Decode(bytes.NewReader(out)); err != nil {
		t.Fatalf("the picture does not decode, so it proves nothing: %v", err)
	}
	return out
}

func TestImportDecodesNoPictureOnceTheRunHasStopped(t *testing.T) {
	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	h := newTraceHarness(t)
	mine := ownShot()
	again := mine
	again.picture = sceneOf(1, 256, 64, 60)
	if same, err := sameHalf(stopped, traceHalf(h.trace(mine, "org_01TEST")), traceHalf(h.trace(again, "org_01TEST"))); same || !errors.Is(err, context.Canceled) {
		t.Errorf("sameHalf = %v, %v", same, err)
	}
	export, _ := h.exportOf(h.key, mine)
	im := &importer{store: h.store, key: h.key}
	if kept, f := im.keepPhoto(stopped, export.Records[0]); kept || f != nil || len(recordsFiles(t, h.store)) != 0 {
		t.Errorf("keepPhoto = %v, %v", kept, f)
	}
}

func TestImportQuotesOnlyTheStartOfWhatAFileSays(t *testing.T) {
	long := strings.Repeat("x", 100_000)
	short := func(t *testing.T, texts ...string) {
		t.Helper()
		for _, text := range texts {
			if len(text) > 600 {
				t.Errorf("%d bytes: %.200s", len(text), text)
			}
		}
	}

	t.Run("in what was skipped", func(t *testing.T) {
		h := newTraceHarness(t)
		export, kept := h.exportOf(h.key, newShot(1, toward(0.9)))
		photo := export.Records[0]
		suite, keyID := photo, photo
		suite.PhotoID, suite.Suite = strings.Repeat("a", 32), long
		keyID.PhotoID, keyID.KeyID = strings.Repeat("b", 32), long
		export.Records = append(export.Records, suite, keyID,
			records.Record{Version: 1, OrgID: "org_01TEST", PhotoID: long, CopyID: long, Copy: "x"},
			records.Record{PhotoID: long, Photo: "x"})
		export.Labels = append(export.Labels, records.Label{PhotoID: long, CopyID: long})
		m := h.imports(exitRefused, "record_unreadable", h.recordFile("export.json", export))
		skipped := listOf(t, m, "skipped")
		if len(skipped) != 5 || tally(t, m)[0] != len(kept) {
			t.Fatalf("%v", tally(t, m))
		}
		for _, s := range skipped {
			short(t, s["message"].(string))
		}
		message, _ := failureOf(m)
		short(t, message)
		// An id and a suite that lps writes are quoted whole.
		all := h.stdout.String()
		for _, want := range []string{suite.PhotoID, keyID.PhotoID, "xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"} {
			if !strings.Contains(all, want) {
				t.Errorf("no %s", want)
			}
		}
	})

	t.Run("in a notice about labels", func(t *testing.T) {
		h := newTraceHarness(t)
		export, kept := h.exportOf(h.key, newShot(1, toward(0.9)))
		var files []string
		for i, text := range []string{long, "other " + long} {
			sealed, err := h.key.SealLabel(kept[0].PhotoID, kept[0].CopyID, text)
			if err != nil {
				t.Fatal(err)
			}
			export.Labels = []records.Label{sealed}
			files = append(files, h.recordFile("export"+string(rune('1'+i))+".json", export))
		}
		said := notices(h.imports(exitOK, "", files...))
		if !strings.Contains(said, "was not used") {
			t.Fatalf("no notice, so this proves nothing: %.300s", said)
		}
		for _, line := range strings.Split(said, "\n") {
			short(t, line)
		}
	})

	t.Run("as many notices as skipped things", func(t *testing.T) {
		h := newTraceHarness(t)
		a := newShot(1, toward(0.9))
		export, _ := h.exportOf(h.key, a)
		export.Labels = []records.Label{}
		for range 149 {
			copied, err := h.key.Seal("org_01TEST", h.trace(a, "org_01TEST"), false)
			if err != nil {
				t.Fatal(err)
			}
			export.Records = append(export.Records, copied)
		}
		file := h.recordFile("export.json", export)
		said := notices(h.imports(exitOK, "", file))
		if n := strings.Count(said, "No label:"); n != 100 || !strings.Contains(said, "50 more notices, not listed.") {
			t.Errorf("%d notices of a copy with no label", n)
		}
		if code := h.run("records", "import", file); code != exitOK {
			t.Fatal(code)
		}
		if said := h.stderr.String(); strings.Count(said, "No label:") != 100 || !strings.Contains(said, "50 more notices, not listed.") {
			t.Errorf("%d lines of a copy with no label", strings.Count(said, "No label:"))
		}
	})
}

// A fingerprint that lps trace cannot read makes every later trace fail.
func TestImportSkipsAPhotoOfAnExportWithNoUsableFingerprint(t *testing.T) {
	for what, index := range map[string]string{
		"text":                  `{"fingerprintModel":"sscd-1","fingerprint":"no"}`,
		"an empty list":         `{"fingerprintModel":"sscd-1","fingerprint":[]}`,
		"a null in the list":    `{"fingerprintModel":"sscd-1","fingerprint":[1,null]}`,
		"a number too large":    `{"fingerprintModel":"sscd-1","fingerprint":[1e999]}`,
		"no model":              `{"fingerprint":[1,0]}`,
		"no fingerprint at all": `{"fingerprintModel":"sscd-1"}`,
	} {
		t.Run(what, func(t *testing.T) {
			h := newTraceHarness(t)
			good := newShot(1, toward(0.9))
			export, kept := h.exportOf(h.key, good, newShot(2, toward(0.95)))
			i := slices.IndexFunc(export.Records, func(r records.Record) bool { return r.Photo != "" && r.PhotoID == kept[1].PhotoID })
			export.Records[i].Index = sealPart(t, h.key, export.Records[i], "index", []byte(index))
			m := h.imports(exitRefused, "record_unreadable", h.recordFile("export.json", export))
			if message, _ := failureOf(m); !strings.Contains(message, "fingerprint") {
				t.Errorf("message = %q", message)
			}
			if tally(t, m) != [4]int{1, 0, 1, 2} || len(h.entries()) != 1 {
				t.Errorf("%v", m)
			}
			h.tr.shows, h.tr.matched = good.picture, "none of these"
			h.expect(exitNoMatch, "", h.suspect)
		})
	}
}

func TestImportReadsAnExportLargerThanOneRecord(t *testing.T) {
	h := newTraceHarness(t)
	var shots []shot
	for n := range byte(5) {
		s := newShot(n, toward(0.9))
		s.picture = append(s.picture, make([]byte, 900_000)...)
		shots = append(shots, s)
	}
	export, _ := h.exportOf(h.key, shots...)
	data, err := json.Marshal(export)
	if err != nil || len(data) <= 4<<20 {
		t.Fatal(len(data), err)
	}
	m := h.imports(exitOK, "", h.file("export.json", data))
	if tally(t, m) != [4]int{5, 0, 5, 0} {
		t.Fatalf("%v", tally(t, m))
	}
}

func TestImportNeedsARecordsKeyUnlessTheRecordStaysPlain(t *testing.T) {
	h := newTraceHarness(t)
	file := h.recordFile(consoleFile, h.trace(newShot(1, toward(0.9)), "org_01TEST"))
	keyFile := h.vars["LPS_RECORDS_KEY"]
	delete(h.vars, "LPS_RECORDS_KEY")
	m := h.imports(exitUsage, "no_records_key", file)
	if _, hint := failureOf(m); !strings.Contains(hint, "--plain-record") || !strings.Contains(hint, "--key-file") {
		t.Errorf("hint %q", hint)
	}
	h.imports(exitRefused, "key_file_unreadable", "--key-file", filepath.Join(h.dir, "no-key"), file)
	if files := recordsFiles(t, h.store); len(files) != 0 {
		t.Fatalf("%v", files)
	}
	h.imports(exitOK, "", "--key-file", keyFile, file)
}

func TestImportAndRotateDoNotInterleave(t *testing.T) {
	h := newTraceHarness(t)
	file := h.recordFile(consoleFile, h.trace(newShot(1, toward(0.9)), "org_01TEST"))
	if err := h.store.Prepare(); err != nil {
		t.Fatal(err)
	}
	release := holdStore(t, h.store)
	m := h.imports(exitTryLater, "records_busy", "--timeout", "300ms", file)
	if waits(m) != 1 || len(recordsFiles(t, h.store)) != 0 {
		t.Errorf("%v", m)
	}
	release()

	// Beside an lps copy, which shares the store, an import runs.
	unlock, err := h.store.ShareStore(context.Background(), func() {})
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	h.imports(exitOK, "", "--timeout", "2s", file)
}

// What is imported with a key that rotate has replaced stays on that key, so the new one does not
// trace it. Old exports open only with the old key, so the import goes on, and says so. This one
// waited for the rotation.
func TestImportSaysThatItsRecordsKeyWasReplaced(t *testing.T) {
	h := newTraceHarness(t)
	oldFile, nextFile := h.vars["LPS_RECORDS_KEY"], filepath.Join(h.dir, "next-key.pem")
	next := newKeyFile(t, nextFile)
	h.sealed(newShot(1, toward(0.3)), "local", "Dana")
	s := newShot(2, toward(0.95))
	trace := h.trace(s, "org_01TEST")
	file := h.recordFile(consoleFile, trace)

	release := holdStore(t, h.store)
	imported := make(chan int, 1)
	go func() { imported <- h.run("records", "import", "--json", file) }()
	select {
	case <-imported:
		t.Fatal("the import did not wait")
	case <-time.After(500 * time.Millisecond):
	}
	if _, err := h.store.Rotate(context.Background(), h.key, next); err != nil {
		t.Fatal(err)
	}
	release()
	if code := <-imported; code != exitOK || tally(t, h.json()) != [4]int{1, 0, 1, 0} {
		t.Fatalf("exit %d\n%s", code, h.stdout.String())
	}
	said := notices(h.json())
	for _, want := range []string{h.key.ID(), next.ID(), "lps records rotate", "--to-key"} {
		if !strings.Contains(said, want) {
			t.Errorf("the notices lack %q: %s", want, said)
		}
	}
	if code := h.run("records", "import", file); code != exitOK || !strings.Contains(h.stderr.String(), next.ID()) {
		t.Errorf("a person is not told: exit %d\n%s", code, h.stderr.String())
	}

	// What it says to run makes the new key trace the copy.
	if code := h.run("records", "rotate", "--key-file", oldFile, "--to-key", nextFile); code != exitOK {
		t.Fatalf("rotate: exit %d\n%s", code, h.stderr.String())
	}
	h.vars["LPS_RECORDS_KEY"] = nextFile
	h.tr.shows, h.tr.matched = s.picture, trace.Name
	if m := h.expect(exitOK, "", h.suspect); m["label"] != "Dana Reyes" {
		t.Errorf("%v", m)
	}
	// The key in use is not called replaced.
	if said := notices(h.imports(exitOK, "", file)); strings.Contains(said, "lps records rotate") {
		t.Errorf("notices %q", said)
	}
}

// An import writes a photo's part and then its copies, so a delete between the two would leave
// copies that nothing can read.
func TestImportAndDeleteDoNotInterleave(t *testing.T) {
	h := newTraceHarness(t)
	trace := h.trace(newShot(1, toward(0.9)), "local")
	file := h.recordFile(consoleFile, trace)
	h.imports(exitOK, "", file)
	before := recordsFiles(t, h.store)

	// Delete waits for a run that shares the records, as an import and a copy do.
	unlock, err := h.store.ShareStore(context.Background(), func() {})
	if err != nil {
		t.Fatal(err)
	}
	if code := h.run("records", "delete", trace.PhotoID, "--yes", "--json", "--timeout", "300ms"); code != exitTryLater {
		t.Fatalf("delete: exit %d\n%s", code, h.stdout.String())
	}
	if m := h.json(); errCode(m) != "records_busy" || waits(m) != 1 || !maps.Equal(recordsFiles(t, h.store), before) {
		t.Errorf("%v", m)
	}
	unlock()

	// And an import waits for a delete, and says which commands it may be waiting for.
	release := holdStore(t, h.store)
	m := h.imports(exitTryLater, "records_busy", "--timeout", "300ms", file)
	if message, _ := failureOf(m); !strings.Contains(message, "delete") || !strings.Contains(message, "rotate") || !strings.Contains(notices(m), "delete") {
		t.Errorf("message %q, notices %q", message, notices(m))
	}
	release()
	if code := h.run("records", "delete", trace.PhotoID, "--yes"); code != exitOK || len(recordsFiles(t, h.store)) != 0 {
		t.Errorf("delete: exit %d %s", code, h.stderr.String())
	}
}

func TestImportStoppedPartWayFinishesWhenRunAgain(t *testing.T) {
	h := newTraceHarness(t)
	a := newShot(1, toward(0.9))
	first := h.recordFile(consoleFile, h.trace(a, "org_01TEST"))
	secondTrace := h.trace(a, "org_01TEST")
	second := h.recordFile("2026-12-26_harbour--Sam Roe-trace.json", secondTrace)
	export, _ := h.exportOf(h.key, newShot(2, toward(0.2)))
	third := h.recordFile("export.json", export)

	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	h.ctx = stopped
	m := h.imports(exitTryLater, "interrupted", first, second, third)
	if _, hint := failureOf(m); !strings.Contains(hint, "again") {
		t.Errorf("hint %q", hint)
	}
	h.ctx = nil
	h.imports(exitOK, "", first, second, third)
	want := recordsFiles(t, h.store)

	// A crash leaves whole files: a photo without its copy, or a copy without its label.
	for what, gone := range map[string][]string{
		"the last label":              {".label"},
		"the last copy and its label": {".label", ".json"},
	} {
		for path := range want {
			if strings.HasPrefix(filepath.Base(path), copyIDOf(secondTrace)) && slices.ContainsFunc(gone, func(end string) bool { return strings.HasSuffix(path, end) }) {
				if err := os.Remove(filepath.Join(h.store.Dir, path)); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
			}
		}
		h.imports(exitOK, "", first, second, third)
		got := recordsFiles(t, h.store)
		// Sealing again gives other bytes, so the files are compared by name.
		if !slices.Equal(slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want))) || h.labelsHere()[copyIDOf(secondTrace)] != "Sam Roe" {
			t.Errorf("%s: %v", what, slices.Sorted(maps.Keys(got)))
		}
	}
}

func TestImportedRecordsWorkWithTheOtherCommands(t *testing.T) {
	h := newSavedHarness(t)
	a := newShot(1, toward(0.9))
	trace := h.trace(a, "org_01TEST")
	file := h.recordFile(consoleFile, trace)
	h.imports(exitOK, "", file)
	photoID := records.PhotoID(a.key, "local")

	// lps copy with the same file adds to the same photo.
	next := h.trace(a, "org_01TEST")
	h.tr.copied = copyReply(t, next, nil, signedJPEG)
	copied := h.do(exitOK, "", "copy", h.file("harbour.jpg", jpeg), "--for", "Sam Roe", "--photo-key-from", file)
	if copied["photoId"] != photoID {
		t.Errorf("the copy is of photo %v, want %s", copied["photoId"], photoID)
	}
	if sent := h.sentTo("/v1/copies"); len(sent) != 1 || sent[0].header.Get("X-Lens-Photo-Key") != trace.Key {
		t.Error("lps copy did not send the imported photo key")
	}

	h.do(exitOK, "", "records", "save", "--org", "org_01TEST")
	names := sorted(trace.Name, next.Name)
	if got := h.opened(records.PhotoID(a.key, "org_01TEST")); !slices.Equal(got, names) {
		t.Errorf("saved %d copies, want %d", len(got), len(names))
	}

	nextKey := filepath.Join(h.dir, "next-key.pem")
	newKeyFile(t, nextKey)
	h.do(exitOK, "", "records", "rotate", "--to-key", nextKey)
	h.vars["LPS_RECORDS_KEY"] = nextKey
	labels := []string{}
	for _, r := range listOf(t, h.do(exitOK, "", "records", "list"), "records") {
		label, _ := r["label"].(string)
		labels = append(labels, label)
	}
	if !slices.Equal(sorted(labels...), []string{"Dana Reyes", "Sam Roe"}) {
		t.Errorf("after a rotation, list shows %q", labels)
	}

	out := filepath.Join(h.dir, "export.json")
	if m := h.do(exitOK, "", "records", "export", "-o", out); m["records"] != float64(3) || m["labels"] != float64(2) {
		t.Errorf("%v", m)
	}
	h.do(exitOK, "", "records", "delete", photoID, "--yes")
	if entries := h.entries(); len(entries) != 0 {
		t.Errorf("%d entries after delete", len(entries))
	}
}

func TestImportOfASavedExportBringsTheRecordsIn(t *testing.T) {
	h := newSavedHarness(t)
	a := newShot(1, toward(0.9))
	one, _ := h.put(a)
	two, _ := h.put(a)
	out := filepath.Join(h.dir, "saved.json")
	h.do(exitOK, "", "records", "export", "--remote", "-o", out)

	if m := h.imports(exitOK, "", out); tally(t, m) != [4]int{2, 0, 0, 0} {
		t.Fatalf("%v", m)
	}
	for _, name := range []string{one, two} {
		h.tr.shows, h.tr.matched = a.picture, name
		copied := records.Trace{Key: base64.StdEncoding.EncodeToString(a.key), Name: name}
		if traced := h.expect(exitOK, "", h.suspect); traced["copyId"] != copyIDOf(copied) {
			t.Errorf("trace = %v", traced)
		}
	}
	if m := h.imports(exitOK, "", out); tally(t, m) != [4]int{0, 2, 0, 0} {
		t.Errorf("again: %v", m)
	}
}

// unescaped is v as JSON with "<" as the one byte that it is, as a browser writes it.
func unescaped(t *testing.T, v any) []byte {
	t.Helper()
	var data bytes.Buffer
	enc := json.NewEncoder(&data)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

// readable fails unless everything here can still be listed, and the copy of s traced.
func (h *traceHarness) readable(s shot, copied records.Trace) {
	h.t.Helper()
	if code := h.run("records", "list", "--json"); code != exitOK {
		h.t.Fatalf("records list: exit %d %s", code, h.stdout.String())
	}
	h.tr.shows, h.tr.matched = s.picture, copied.Name
	if traced := h.expect(exitOK, "", h.suspect); traced["copyId"] != copyIDOf(copied) {
		h.t.Errorf("trace = %v", traced)
	}
}

func TestImportKeepsNothingItCouldNotReadBack(t *testing.T) {
	good, bad := newShot(1, toward(0.9)), newShot(2, toward(0.2))
	// long fits in a record file, and sealed and in base64 it does not. angles is one byte a
	// character in the file that is read, and six as lps writes it.
	long, angles := strings.Repeat("m", 3_500_000), strings.Repeat("<", 3_900_000)
	model := func(text string) func(*traceHarness) string {
		return func(h *traceHarness) string {
			trace := h.trace(bad, "org_01TEST")
			trace.FingerprintModel = text
			return h.file("large.json", unescaped(h.t, trace))
		}
	}
	export := func(h *traceHarness) string {
		r, err := h.key.Seal(strings.Repeat("<", 1_000_000), h.trace(bad, "org_01TEST"), true)
		if err != nil {
			h.t.Fatal(err)
		}
		label, err := h.key.SealLabel(r.PhotoID, r.CopyID, "Kim Poe")
		if err != nil {
			h.t.Fatal(err)
		}
		photo, copied := r, r
		photo.CopyID, photo.Copy = "", ""
		copied.KeyID, copied.Suite, copied.Index, copied.Photo = "", "", "", ""
		return h.file("export.json", unescaped(h.t, records.Export{Version: 1,
			Records: []records.Record{photo, copied}, Labels: []records.Label{label}}))
	}
	for _, c := range []struct {
		name  string
		flags []string
		file  func(*traceHarness) string
		skips int
	}{
		{"a model that sealing makes too long", nil, model(long), 1},
		{"a model of characters that take six bytes, sealed", nil, model(angles), 1},
		{"a model of characters that take six bytes, unsealed", []string{"--plain-record"}, model(angles), 1},
		// The photo and the copy are each named.
		{"an export whose organization id takes six bytes a character", nil, export, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newTraceHarness(t)
			copied := h.trace(good, "org_01TEST")
			args := append(c.flags, c.file(h), h.recordFile(consoleFile, copied))
			for _, want := range [][4]int{{1, 0, 1, c.skips}, {0, 1, 0, c.skips}} {
				m := h.imports(exitRefused, "record_write_failed", args...)
				if tally(t, m) != want {
					t.Fatalf("want %v: %v", want, tally(t, m))
				}
				photos, err := filepath.Glob(filepath.Join(h.store.Dir, strings.Repeat("?", 32)))
				if err != nil || len(photos) != 1 {
					t.Errorf("%d photo folders, want the good one only", len(photos))
				}
				h.readable(good, copied)
			}
		})
	}

	for _, c := range []struct {
		name  string
		flags []string
		label string
	}{
		{"a label that sealing makes too long", nil, long},
		{"a label of characters that take six bytes, unsealed", []string{"--plain-record"}, strings.Repeat("<", 1_000_000)},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newTraceHarness(t)
			copied := h.trace(good, "org_01TEST")
			file := h.recordFile(consoleFile, copied)
			for _, want := range [][4]int{{1, 0, 0, 1}, {0, 1, 0, 1}} {
				m := h.imports(exitRefused, "record_write_failed", append(c.flags, "--for", c.label, file)...)
				if tally(t, m) != want {
					t.Fatalf("want %v: %v", want, tally(t, m))
				}
				if why := listOf(t, m, "skipped")[0]["message"].(string); !strings.Contains(why, "label could not be kept") {
					t.Errorf("message = %q", why)
				}
				h.readable(good, copied)
			}
			if m := h.imports(exitOK, "", append(c.flags, "--for", "Sam Roe", file)...); tally(t, m) != [4]int{0, 1, 1, 0} {
				t.Errorf("a label that fits: %v", m)
			}
		})
	}

	for name, flags := range map[string][]string{"sealed": nil, "unsealed": {"--plain-record"}} {
		t.Run("a picture of a million bytes is kept, "+name, func(t *testing.T) {
			h := newTraceHarness(t)
			large := good
			large.picture = append(bytes.Clone(smallJPEG), make([]byte, 1_000_000-len(smallJPEG))...)
			copied := h.trace(large, "org_01TEST")
			m := h.imports(exitOK, "", append(flags, h.recordFile(consoleFile, copied))...)
			if tally(t, m) != [4]int{1, 0, 1, 0} {
				t.Fatalf("%v", m)
			}
			h.readable(large, copied)
		})
	}

	// lps copy refuses a longer label before it sends, so this one has to be kept once it is billed.
	t.Run("the longest label that lps copy takes is kept", func(t *testing.T) {
		h := newTraceHarness(t)
		h.tr.copied = copyReply(t, h.trace(good, "org_01TEST"), nil, signedJPEG)
		if code := h.run("copy", h.file("harbour.jpg", jpeg), "--for", strings.Repeat("<", maxLabel), "--plain-record", "--json"); code != exitOK {
			t.Fatalf("exit %d %.300s", code, h.stdout.String())
		}
		if code := h.run("records", "list", "--json"); code != exitOK {
			t.Fatalf("records list: exit %d %.300s", code, h.stdout.String())
		}
	})
}
