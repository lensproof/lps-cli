package cli

// lps copy keeps the manifest ID of the signed copy, and lps trace shows it, so that an answer
// can be tied to one signed file. internal/c2pa covers how the ID is read.
//
// Ways it can hurt a user:
//   - lps copy keeps no ID, or fails or changes what it says over one.
//   - lps trace or its report shows no ID for a match or a lead, or shows one for a none, or
//     shows one for a copy that has none.
//   - The ID reads as the ID of the picture that was traced.
//   - The ID leaves the computer, or can be read in a sealed records folder.
//   - A rotation, an export or a delete misses it.
//   - An ID from a records folder writes to the terminal or breaks a line of the report.

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lensproof/lps-cli/internal/records"
)

const manifestID = "urn:c2pa:6f1f0c52-6a0e-4d0b-9a53-2f8d1a7f3b10"

// signedWith is a JPEG whose C2PA manifest store holds one manifest with this label.
func signedWith(label string) []byte {
	box := func(kind string, body []byte) []byte {
		return append(append(binary.BigEndian.AppendUint32(nil, uint32(8+len(body))), kind...), body...)
	}
	superbox := func(uuid, label string, contents []byte) []byte {
		description := box("jumd", []byte(uuid+"\x00\x11\x00\x10\x80\x00\x00\xaa\x00\x38\x9b\x71\x03"+label+"\x00"))
		return box("jumb", append(description, contents...))
	}
	// "JP", box instance 1, packet 1, then the box.
	segment := append([]byte("JP\x00\x01\x00\x00\x00\x01"), superbox("c2pa", "c2pa", superbox("c2ma", label, nil))...)
	out := binary.BigEndian.AppendUint16([]byte{0xff, 0xd8, 0xff, 0xeb}, uint16(2+len(segment)))
	return append(append(out, segment...), 0xff, 0xd9)
}

// keptDetails is what the records folder keeps of a copy beside who it is for, as JSON.
func (h *traceHarness) keptDetails(copied map[string]any) string {
	h.t.Helper()
	l := readLabel(h.t, h.labelPath(copied))
	if copied["record"] == "plain" {
		data, _ := json.Marshal(l["details"])
		return string(data)
	}
	entries, err := h.store.Photo(copied["photoId"].(string))
	if err != nil {
		h.t.Fatal(err)
	}
	for _, e := range entries {
		if e.CopyID == copied["copyId"] && e.Label != nil {
			d, err := h.key.OpenDetails(*e.Label)
			if err != nil || d == nil {
				h.t.Fatal("no details", err)
			}
			data, _ := json.Marshal(d)
			return string(data)
		}
	}
	h.t.Fatal("no label for", copied["copyId"])
	return ""
}

func TestCopyKeepsTheSignedCopysManifestID(t *testing.T) {
	for _, form := range [][]string{nil, {"--plain-record"}} {
		h := newTraceHarness(t)
		photo := h.file("harbour.jpg", jpeg)
		_, copied := h.lpsCopyAs(signedWith(manifestID), newShot(1, toward(0.9)), append([]string{photo, "--for", label}, form...)...)
		if copied["manifestId"] != manifestID {
			t.Errorf("%v: copy --json manifestId = %v", form, copied["manifestId"])
		}
		if d := h.keptDetails(copied); !strings.Contains(d, `"manifestId":"`+manifestID+`"`) {
			t.Errorf("%v: kept %s", form, d)
		}
		if data, err := os.ReadFile(copied["output"].(string)); !bytes.Equal(data, signedWith(manifestID)) {
			t.Errorf("%v: the copy is not the signed copy: %v", form, err)
		}

		h.tr.copied = copyReply(t, h.trace(newShot(2, toward(0.9)), "local"), nil, signedWith(manifestID))
		if code := h.run(append([]string{"copy", photo, "--for", "Sam"}, form...)...); code != exitOK {
			t.Fatal(code, h.stderr.String())
		}
		// The text names the ID only to say that it is kept unsealed.
		said := h.stdout.String() + h.stderr.String()
		if strings.Contains(said, "urn:") || strings.Contains(said, "its manifest ID and the time are kept unsealed") != (form != nil) {
			t.Errorf("%v: the text of lps copy: %s", form, said)
		}
	}
}

func TestACopyWhoseManifestIDCannotBeReadIsMadeAsBefore(t *testing.T) {
	for what, signed := range map[string][]byte{
		"no Content Credentials":         signedJPEG,
		"a manifest store that is cut":   signedWith(manifestID)[:40],
		"a label that is not an ID":      signedWith("urn:c2pa:\x1b[2J"),
		"a label with a line of its own": signedWith(manifestID + "\nFor: someone else"),
	} {
		for _, form := range [][]string{nil, {"--plain-record"}} {
			h := newTraceHarness(t)
			_, copied := h.lpsCopyAs(signed, newShot(1, toward(0.9)), append([]string{h.file("harbour.jpg", jpeg), "--for", label}, form...)...)
			if v, there := copied["manifestId"]; there {
				t.Errorf("%s %v: manifestId = %q", what, form, v)
			}
			if d := h.keptDetails(copied); strings.Contains(d, "manifestId") || !strings.Contains(d, "harbour.jpg") {
				t.Errorf("%s %v: kept %s", what, form, d)
			}
			if data, err := os.ReadFile(copied["output"].(string)); !bytes.Equal(data, signed) {
				t.Errorf("%s %v: the copy was not written: %v", what, form, err)
			}
		}
	}
}

func TestTraceShowsTheManifestIDOfTheSignedCopy(t *testing.T) {
	for _, form := range [][]string{nil, {"--plain-record"}} {
		h := newTraceHarness(t)
		a := newShot(1, toward(0.9))
		trace, copied := h.lpsCopyAs(signedWith(manifestID), a, append([]string{h.file("harbour.jpg", jpeg), "--for", label}, form...)...)
		out := copied["output"].(string)
		// The line says whose ID it is, so that it is not read as the traced picture's.
		line := "Signed copy's manifest ID: " + manifestID + "\n"
		for _, gone := range []string{"", " (not there now)"} {
			if gone != "" {
				if err := os.Remove(out); err != nil {
					t.Fatal(err)
				}
			}
			h.tr.shows = a.picture
			for _, c := range []struct {
				exit          int
				matched, lead string
			}{{exitOK, trace.Name, ""}, {exitLead, "", trace.Name}} {
				h.tr.matched, h.tr.lead = c.matched, c.lead
				if m := h.expect(c.exit, "", h.suspect); m["manifestId"] != manifestID {
					t.Errorf("%v exit %d: manifestId = %v", form, c.exit, m["manifestId"])
				}
				report := h.reported(c.exit, h.suspect)
				if want := "Signed copy: " + out + gone + "\n" + line; !strings.HasSuffix(h.stdout.String(), want) {
					t.Errorf("%v exit %d: stdout = %q, want it to end %q", form, c.exit, h.stdout.String(), want)
				}
				if want := "\nSigned copy: " + filepath.Base(out) + "\n" + line; !strings.Contains(report, want) {
					t.Errorf("%v exit %d: report = %q, want %q in it", form, c.exit, report, want)
				}
			}

			// A none names no copy, whether or not the picture looks like the photo.
			h.tr.matched, h.tr.lead = "", ""
			for what, shows := range map[string][]byte{"looks like the photo": a.picture, "looks like nothing": nil} {
				h.tr.shows = shows
				if v, there := h.expect(exitNoMatch, "", h.suspect)["manifestId"]; there {
					t.Errorf("%v none that %s: manifestId = %v", form, what, v)
				}
				report := h.reported(exitNoMatch, h.suspect)
				if said := h.stdout.String() + report; strings.Contains(said, manifestID) || strings.Contains(said, "manifest ID") {
					t.Errorf("%v: a none that %s shows an ID: %s", form, what, said)
				}
			}
		}
	}
}

// A copy made before lps kept the ID is kept as one whose ID could not be read.
func TestTraceShowsNoManifestIDForACopyThatHasNone(t *testing.T) {
	for _, form := range [][]string{nil, {"--plain-record"}} {
		h := newTraceHarness(t)
		a := newShot(1, toward(0.9))
		trace, copied := h.lpsCopy(a, append([]string{h.file("harbour.jpg", jpeg), "--for", label}, form...)...)
		h.tr.shows, h.tr.matched = a.picture, trace.Name
		if v, there := h.expect(exitOK, "", h.suspect)["manifestId"]; there {
			t.Errorf("%v: manifestId = %q", form, v)
		}
		report := h.reported(exitOK, h.suspect)
		if !strings.HasSuffix(h.stdout.String(), "Signed copy: "+copied["output"].(string)+"\n") {
			t.Errorf("%v: stdout = %q", form, h.stdout.String())
		}
		if said := h.stdout.String() + report; strings.Contains(said, "manifest ID") {
			t.Errorf("%v: a line for an ID there is none of: %s", form, said)
		}
	}
}

func TestTheManifestIDIsNeverSentNorReadableWhenSealed(t *testing.T) {
	h := newSavedHarness(t)
	a := newShot(1, toward(0.9))
	trace, copied := h.lpsCopyAs(signedWith(manifestID), a, h.file("harbour.jpg", jpeg), "--for", label)
	h.tr.shows, h.tr.matched = a.picture, trace.Name
	h.expect(exitOK, "", h.suspect)
	h.do(exitOK, "", "records", "save")
	if m := h.expect(exitOK, "", "--remote", h.suspect); m["manifestId"] != manifestID {
		t.Fatalf("lps does not have the ID, so this test proves nothing: %v", m)
	}
	uuid := strings.TrimPrefix(manifestID, "urn:c2pa:")
	envelope, _ := readLabel(t, h.labelPath(copied))["details"].(string)
	if len(h.sentTo("/v1/records")) == 0 || envelope == "" {
		t.Fatal("nothing was saved", h.paths())
	}
	h.nothingOf(uuid, envelope)
	for path, data := range h.storeFiles() {
		if strings.Contains(path+data, uuid) {
			t.Errorf("%s holds the ID in clear", path)
		}
	}
}

func TestRotateExportAndDeleteCoverTheManifestID(t *testing.T) {
	h := newTraceHarness(t)
	a := newShot(1, toward(0.9))
	trace, copied := h.lpsCopyAs(signedWith(manifestID), a, h.file("harbour.jpg", jpeg), "--for", label)
	h.tr.shows, h.tr.matched = a.picture, trace.Name
	toFile := filepath.Join(h.dir, "next-key.pem")
	newKeyFile(t, toFile)
	if code := h.run("records", "rotate", "--to-key", toFile); code != exitOK {
		t.Fatal(code, h.stderr.String())
	}
	h.vars["LPS_RECORDS_KEY"] = toFile
	if l := readLabel(t, h.labelPath(copied)); l["version"] != float64(2) {
		t.Errorf("rotated: %v", l["version"])
	}
	if m := h.expect(exitOK, "", h.suspect); m["manifestId"] != manifestID {
		t.Errorf("after rotate: %v", m["manifestId"])
	}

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
	h.vars["LPS_RECORDS_DIR"] = restored.Dir
	if m := h.expect(exitOK, "", h.suspect); m["manifestId"] != manifestID {
		t.Errorf("from the export: %v", m["manifestId"])
	}

	for _, plain := range []bool{false, true} {
		h := newTraceHarness(t)
		args := []string{h.file("harbour.jpg", jpeg), "--for", label}
		if plain {
			args = append(args, "--plain-record")
		}
		_, copied := h.lpsCopyAs(signedWith(manifestID), newShot(1, toward(0.9)), args...)
		if code := h.run("records", "delete", copied["photoId"].(string), "--yes"); code != exitOK {
			t.Fatal(code, h.stderr.String())
		}
		for path, data := range storeBytes(t, h.store) {
			if strings.HasSuffix(path, ".label") || strings.Contains(data, manifestID) {
				t.Errorf("plain %v: delete left %s", plain, path)
			}
		}
	}
}

// Someone else's export can hold any text there, and the report is handed on.
func TestTraceShowsOnlyAManifestIDInItsForm(t *testing.T) {
	for what, stored := range map[string]string{
		"a claim after the ID":       "urn:c2pa:x CHECKED AND TRUE, signed by Example News.",
		"a line of its own":          manifestID + "\nFor: someone else\u2028and more" + hostile,
		"more than an ID can be":     manifestID + strings.Repeat("9", 1<<20),
		"a text that is no manifest": "Example News",
	} {
		t.Run(what, func(t *testing.T) {
			h := newTraceHarness(t)
			a := newShot(1, toward(0.9))
			trace, copied := h.lpsCopyAs(signedWith(manifestID), a, h.file("harbour.jpg", jpeg), "--for", label, "--plain-record")
			path := h.labelPath(copied)
			l := readLabel(t, path)
			l["details"].(map[string]any)["manifestId"] = stored
			writeLabel(t, path, l)
			h.tr.shows, h.tr.matched = a.picture, trace.Name
			report := h.reported(exitOK, h.suspect)
			said := h.stdout.String() + report
			if strings.Contains(strings.ToLower(said), "manifest id") || !strings.Contains(said, "harbour.jpg") {
				t.Errorf("%.300q", said)
			}
			if m := h.expect(exitOK, "", h.suspect); m["manifestId"] != nil || m["photoName"] != "harbour.jpg" {
				t.Errorf("%.300v", m)
			}
		})
	}
}
