package cli

// What lps copy keeps of a copy, beside who it is for, is shown by lps trace and moved by the
// lps records actions. copy_test.go covers what is kept.
//
// Ways it can hurt a user:
//   - lps trace names a copy and does not say which photo it was, when it was made or where it
//     went, although this computer kept that. Or it says when or where when it named no copy.
//   - It says a copy is where it no longer is.
//   - A path on a mount that does not answer keeps lps trace from ever answering.
//   - The photo's file name, its folder or the copy's path leaves the computer.
//   - A file name writes to the terminal.
//   - Details that cannot be read hide who the copy is for, or stop the trace.
//   - A label kept before there were details stops tracing, listing or rotating, or a second
//     copy for it is billed unasked.
//   - A rotation drops or changes the details, or an export or a delete misses them.

import (
	"encoding/base64"
	"encoding/json"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lensproof/lps-cli/internal/records"
)

var detailFields = []string{"photoName", "madeAt", "copyPath", "copyPathFound"}

// lpsCopy runs lps copy, which the API answers with a marked copy of the shot s, and gives the
// copy's record and the answer.
func (h *traceHarness) lpsCopy(s shot, args ...string) (records.Trace, map[string]any) {
	h.t.Helper()
	return h.lpsCopyAs(signedJPEG, s, args...)
}

// lpsCopyAs is lpsCopy with these bytes as the signed copy.
func (h *traceHarness) lpsCopyAs(signed []byte, s shot, args ...string) (records.Trace, map[string]any) {
	h.t.Helper()
	trace := h.trace(s, "local")
	h.tr.copied = copyReply(h.t, trace, nil, signed)
	code := h.run(append([]string{"copy", "--json"}, args...)...)
	m := h.json()
	if code != exitOK {
		h.t.Fatalf("copy %v: exit %d\n%s", args, code, h.stdout.String())
	}
	return trace, m
}

// labelPath is the label file of the copy that lps copy answered with.
func (h *traceHarness) labelPath(copied map[string]any) string {
	suffix := ".label"
	if copied["record"] == "plain" {
		suffix = ".plain.label"
	}
	return filepath.Join(h.store.Dir, copied["photoId"].(string), copied["copyId"].(string)+suffix)
}

func readLabel(t *testing.T, path string) (l map[string]any) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &l); err != nil {
		t.Fatal(err)
	}
	return l
}

func writeLabel(t *testing.T, path string, l any) {
	t.Helper()
	data, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// hasNone fails when m says anything about how a copy was made.
func hasNone(t *testing.T, what string, m map[string]any) {
	t.Helper()
	for _, field := range detailFields {
		if v, there := m[field]; there {
			t.Errorf("%s: %s = %v, want none", what, field, v)
		}
	}
}

func TestTraceShowsWhichPhotoACopyWasMadeFromWhenAndWhereItWent(t *testing.T) {
	for _, form := range [][]string{nil, {"--plain-record"}} {
		h := newTraceHarness(t)
		// Half past midnight: the day shown is this computer's, as in the copy's file name.
		h.now = time.Date(2026, 12, 15, 0, 30, 0, 0, time.Local)
		a := newShot(1, toward(0.9))
		trace, copied := h.lpsCopy(a, append([]string{h.file("harbour.jpg", jpeg), "--for", label}, form...)...)
		out := copied["output"].(string)
		h.tr.shows = a.picture

		for _, c := range []struct {
			exit          int
			matched, lead string
		}{{exitOK, trace.Name, ""}, {exitLead, "", trace.Name}} {
			h.tr.matched, h.tr.lead = c.matched, c.lead
			m := h.expect(c.exit, "", h.suspect)
			for field, want := range map[string]any{"photoName": "harbour.jpg", "madeAt": h.now.UTC().Format(time.RFC3339), "copyPath": out, "copyPathFound": true} {
				if m[field] != want {
					t.Errorf("%v exit %d: %s = %v, want %v", form, c.exit, field, m[field], want)
				}
			}
			if code := h.run("trace", h.suspect); code != c.exit {
				t.Fatal(code, h.stderr.String())
			}
			if want := "For: " + label + "\nPhoto: harbour.jpg\nMade: 2026-12-15\nSigned copy: " + out + "\n"; !strings.HasSuffix(h.stdout.String(), want) {
				t.Errorf("%v exit %d: stdout = %q, want it to end %q", form, c.exit, h.stdout.String(), want)
			}
		}

		h.tr.matched, h.tr.lead = "", ""
		m := h.expect(exitNoMatch, "", h.suspect)
		// A none may name the photo that looks like the picture, and nothing about a copy of it.
		delete(m, "photoName")
		hasNone(t, "none", m)
		h.run("trace", h.suspect)
		if said := h.stdout.String(); strings.Contains(said, out) || strings.Contains(said, "Made:") || strings.Contains(said, "Signed copy") {
			t.Errorf("%v: none says where a copy went: %s", form, said)
		}
	}
}

func TestTheFileNameAndPathsOfACopyAreNeverSent(t *testing.T) {
	h := newSavedHarness(t)
	sources, press := mkdir(t, filepath.Join(h.dir, "Confidential Sources")), mkdir(t, filepath.Join(h.dir, "Press Desk"))
	photo, other := filepath.Join(sources, "harbour mole.jpg"), filepath.Join(sources, "night ferry.jpg")
	for path, data := range map[string][]byte{photo: jpeg, other: append(append([]byte{}, jpeg...), 'x')} {
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	a, b := newShot(1, toward(0.9)), newShot(2, toward(0.6))
	out := filepath.Join(press, "for dana.jpg")
	trace, copied := h.lpsCopy(a, photo, "--for", label, "-o", out)
	h.lpsCopy(b, other, "--for", "Sam", "-o", filepath.Join(press, "for sam.jpg"), "--plain-record")
	h.tr.shows, h.tr.matched = a.picture, trace.Name

	local := h.expect(exitOK, "", h.suspect)
	h.do(exitOK, "", "records", "save")
	remote := h.expect(exitOK, "", "--remote", h.suspect)
	for what, m := range map[string]map[string]any{"trace": local, "trace --remote": remote} {
		if m["photoName"] != "harbour mole.jpg" || m["copyPath"] != out {
			t.Errorf("%s does not show them, so this test proves nothing: %v", what, m)
		}
	}
	if len(h.sentTo("/v1/records")) == 0 || len(h.sentTo("/v1/records/read")) == 0 {
		t.Fatalf("nothing was saved or read back: %v", h.paths())
	}
	h.nothingOf("harbour mole", "night ferry", "Confidential Sources", "Press Desk", "for dana", "for sam")
	// Not sealed either.
	envelope, _ := readLabel(t, h.labelPath(copied))["details"].(string)
	if envelope == "" {
		t.Fatal("the label holds no sealed details")
	}
	h.nothingOf(envelope)
}

func TestTraceSaysWhenTheSignedCopyIsNotThere(t *testing.T) {
	h := newTraceHarness(t)
	a := newShot(1, toward(0.9))
	trace, copied := h.lpsCopy(a, h.file("harbour.jpg", jpeg), "--for", label)
	out := copied["output"].(string)
	if err := os.Rename(out, out+".moved"); err != nil {
		t.Fatal(err)
	}
	h.tr.shows = a.picture
	for _, c := range []struct {
		exit          int
		matched, lead string
	}{{exitOK, trace.Name, ""}, {exitLead, "", trace.Name}} {
		h.tr.matched, h.tr.lead = c.matched, c.lead
		if m := h.expect(c.exit, "", h.suspect); m["copyPathFound"] != false || m["copyPath"] != out {
			t.Errorf("exit %d: %v %v", c.exit, m["copyPath"], m["copyPathFound"])
		}
		if code := h.run("trace", h.suspect); code != c.exit || !strings.HasSuffix(h.stdout.String(), "Signed copy: "+out+" (not there now)\n") {
			t.Errorf("exit %d: %d %q", c.exit, code, h.stdout.String())
		}
	}
}

func TestTraceShowsWhoACopyIsForWhenItsDetailsDoNotOpen(t *testing.T) {
	for what, spoil := range map[string]func(l, other map[string]any){
		"changed":           func(l, _ map[string]any) { l["details"] = base64.StdEncoding.EncodeToString(make([]byte, 2000)) },
		"of another copy":   func(l, other map[string]any) { l["details"] = other["details"] },
		"no version for it": func(l, _ map[string]any) { l["version"] = 1 },
	} {
		h := newTraceHarness(t)
		a := newShot(1, toward(0.9))
		photo := h.file("harbour.jpg", jpeg)
		trace, copied := h.lpsCopy(a, photo, "--for", label)
		_, second := h.lpsCopy(a, photo, "--for", "Sam")
		h.tr.shows, h.tr.matched = a.picture, trace.Name
		if m := h.expect(exitOK, "", h.suspect); m["photoName"] != "harbour.jpg" {
			t.Fatalf("%s: no details to spoil: %v", what, m)
		}
		path := h.labelPath(copied)
		l := readLabel(t, path)
		spoil(l, readLabel(t, h.labelPath(second)))
		writeLabel(t, path, l)

		m := h.expect(exitOK, "", h.suspect)
		if m["label"] != label {
			t.Errorf("%s: label = %v", what, m["label"])
		}
		hasNone(t, what, m)
		if code := h.run("trace", h.suspect); code != exitOK || !strings.HasSuffix(h.stdout.String(), "For: "+label+"\n") {
			t.Errorf("%s: %d %q", what, code, h.stdout.String())
		}
	}
}

// lps v0.2.2 and earlier wrote a version 1 label with nothing beside it.
func TestACopyMadeBeforeThereWereDetailsStillWorks(t *testing.T) {
	for _, plain := range []bool{false, true} {
		h := newTraceHarness(t)
		a := newShot(1, toward(0.9))
		args := []string{h.file("harbour.jpg", jpeg), "--for", label}
		if plain {
			args = append(args, "--plain-record")
		}
		trace, copied := h.lpsCopy(a, args...)
		photoID, copyID := copied["photoId"].(string), copied["copyId"].(string)
		path := h.labelPath(copied)
		if plain {
			writeLabel(t, path, map[string]any{"version": 1, "photoId": photoID, "copyId": copyID, "label": label})
		} else {
			old, err := h.key.SealLabel(photoID, copyID, label)
			if err != nil {
				t.Fatal(err)
			}
			writeLabel(t, path, old)
		}
		h.tr.shows, h.tr.matched = a.picture, trace.Name
		m := h.expect(exitOK, "", h.suspect)
		if m["label"] != label {
			t.Errorf("plain %v: %v", plain, m)
		}
		hasNone(t, "a version 1 label", m)
		if code := h.run("records", "list"); code != exitOK || !strings.Contains(h.stdout.String(), label) {
			t.Errorf("plain %v: list: %d %s", plain, code, h.stdout.String())
		}
		// With the journal gone, only the label stands between this and a second bill.
		if err := os.RemoveAll(h.state); err != nil {
			t.Fatal(err)
		}
		sent := len(h.sentTo("/v1/copies"))
		if code := h.run(append([]string{"copy", "--json"}, args...)...); code != exitNeedsNewKey || errCode(h.json()) != "copy_exists" {
			t.Errorf("plain %v: exit %d %s", plain, code, h.stdout.String())
		}
		if len(h.sentTo("/v1/copies")) != sent {
			t.Errorf("plain %v: the photo was sent again", plain)
		}
		if plain {
			continue
		}
		toFile := filepath.Join(h.dir, "next-key.pem")
		to := newKeyFile(t, toFile)
		if code := h.run("records", "rotate", "--to-key", toFile); code != exitOK {
			t.Fatalf("rotate: %d %s", code, h.stderr.String())
		}
		if l := readLabel(t, path); l["version"] != float64(1) || l["details"] != nil || l["keyId"] != to.ID() {
			t.Errorf("rotated: %v", l)
		}
		h.vars["LPS_RECORDS_KEY"] = toFile
		if m := h.expect(exitOK, "", h.suspect); m["label"] != label {
			t.Errorf("after rotate: %v", m)
		}
	}
}

func detailsOf(m map[string]any) map[string]any {
	out := map[string]any{}
	for _, field := range detailFields {
		out[field] = m[field]
	}
	return out
}

func TestRotateExportAndDeleteCoverWhatACopyKeeps(t *testing.T) {
	h := newTraceHarness(t)
	a := newShot(1, toward(0.9))
	photo := h.file("harbour.jpg", jpeg)
	trace, copied := h.lpsCopy(a, photo, "--for", label)
	_, second := h.lpsCopy(a, photo, "--for", "Sam")
	h.tr.shows, h.tr.matched = a.picture, trace.Name
	before := detailsOf(h.expect(exitOK, "", h.suspect))
	if before["photoName"] != "harbour.jpg" {
		t.Fatalf("no details to move: %v", before)
	}

	toFile, third := filepath.Join(h.dir, "next-key.pem"), filepath.Join(h.dir, "third-key.pem")
	to := newKeyFile(t, toFile)
	newKeyFile(t, third)
	if code := h.run("records", "rotate", "--to-key", toFile, "--json"); code != exitOK || h.json()["labelsSealed"] != float64(2) {
		t.Fatalf("rotate: %d %s", code, h.stdout.String())
	}
	h.vars["LPS_RECORDS_KEY"] = toFile
	path := h.labelPath(copied)
	if l := readLabel(t, path); l["version"] != float64(2) || l["keyId"] != to.ID() {
		t.Fatalf("rotated: %v", l)
	}
	if after := detailsOf(h.expect(exitOK, "", h.suspect)); !maps.Equal(before, after) {
		t.Fatalf("details after rotate: %v, want %v", after, before)
	}
	once := storeBytes(t, h.store)
	if code := h.run("records", "rotate", "--key-file", filepath.Join(h.dir, "records-key.pem"), "--to-key", toFile); code != exitOK || !maps.Equal(once, storeBytes(t, h.store)) {
		t.Fatalf("a second rotate changed a file: %d %s", code, h.stderr.String())
	}

	// The export is all another folder needs to show them.
	exported := filepath.Join(h.dir, "export.json")
	if code := h.run("records", "export", "-o", exported); code != exitOK {
		t.Fatal(code, h.stderr.String())
	}
	var export records.Export
	data, err := os.ReadFile(exported)
	if err != nil || json.Unmarshal(data, &export) != nil {
		t.Fatal("the export cannot be read", err)
	}
	restored := records.Store{Dir: filepath.Join(t.TempDir(), "restored")}
	for _, r := range export.Records {
		if err := restored.Add(r); err != nil {
			t.Fatal(err)
		}
	}
	for _, l := range export.Labels {
		if err := restored.AddLabel(l); err != nil {
			t.Fatal(err)
		}
	}
	original := h.store.Dir
	h.vars["LPS_RECORDS_DIR"] = restored.Dir
	if after := detailsOf(h.expect(exitOK, "", h.suspect)); !maps.Equal(before, after) {
		t.Fatalf("details from the export: %v, want %v", after, before)
	}
	h.vars["LPS_RECORDS_DIR"] = original

	// Details that do not open keep their label where it is.
	l := readLabel(t, path)
	l["details"] = readLabel(t, h.labelPath(second))["details"]
	writeLabel(t, path, l)
	spoiled, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	code := h.run("records", "rotate", "--to-key", third, "--json")
	m := h.json()
	skipped, _ := m["skipped"].([]any)
	if code != exitRefused || len(skipped) != 1 {
		t.Fatalf("rotate: %d %v", code, m)
	}
	if s := skipped[0].(map[string]any); s["copyId"] != copied["copyId"] || s["code"] != "record_does_not_open" {
		t.Errorf("skipped = %v", s)
	}
	if now, err := os.ReadFile(path); err != nil || string(now) != string(spoiled) {
		t.Error("the label with details that do not open changed", err)
	}

	for _, plain := range []bool{false, true} {
		h := newTraceHarness(t)
		args := []string{h.file("harbour.jpg", jpeg), "--for", label}
		if plain {
			args = append(args, "--plain-record")
		}
		_, copied := h.lpsCopy(newShot(1, toward(0.9)), args...)
		if code := h.run("records", "delete", copied["photoId"].(string), "--yes"); code != exitOK {
			t.Fatal(code, h.stderr.String())
		}
		for path, data := range storeBytes(t, h.store) {
			if strings.HasSuffix(path, ".label") || strings.Contains(data, "harbour.jpg") {
				t.Errorf("plain %v: delete left %s", plain, path)
			}
		}
	}
}

func TestTraceDropsTerminalControlsInAFileName(t *testing.T) {
	name := "har" + hostile + "bour.jpg"
	for _, form := range [][]string{nil, {"--plain-record"}} {
		h := newTraceHarness(t)
		a := newShot(1, toward(0.9))
		trace, _ := h.lpsCopy(a, append([]string{h.file(name, jpeg), "--for", label}, form...)...)
		h.tr.shows, h.tr.matched = a.picture, trace.Name
		if m := h.expect(exitOK, "", h.suspect); m["photoName"] != name {
			t.Errorf("%v: photoName = %q", form, m["photoName"])
		}
		if code := h.run("trace", h.suspect); code != exitOK {
			t.Fatal(code, h.stderr.String())
		}
		assertTerminalSafe(t, "trace stdout", h.stdout.String())
		assertTerminalSafe(t, "trace stderr", h.stderr.String())
		if want := "Photo: har]52;c;ZXZpbA==[2JXbour.jpg\n"; !strings.Contains(h.stdout.String(), want) {
			t.Errorf("%v: stdout = %q, want %q in it", form, h.stdout.String(), want)
		}
	}
}

func TestTraceDoesNotWaitForAPathThatDoesNotAnswer(t *testing.T) {
	h := newTraceHarness(t)
	a := newShot(1, toward(0.9))
	trace, copied := h.lpsCopy(a, h.file("harbour.jpg", jpeg), "--for", label)
	h.tr.shows, h.tr.matched = a.picture, trace.Name

	release, real := make(chan struct{}), statCopy
	t.Cleanup(func() { close(release); statCopy = real })
	// It answers long after lps has to, and says that the file is there.
	statCopy = func(string) (fs.FileInfo, error) {
		select {
		case <-release:
		case <-time.After(10 * time.Second):
		}
		return nil, nil
	}
	if m := h.expect(exitOK, "", h.suspect); m["copyPathFound"] != false || m["copyPath"] != copied["output"] {
		t.Errorf("%v %v", m["copyPath"], m["copyPathFound"])
	}
}
