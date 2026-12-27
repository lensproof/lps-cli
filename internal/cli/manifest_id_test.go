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
	"strings"
	"testing"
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
		if said := h.stdout.String() + h.stderr.String(); strings.Contains(said, "urn:") || strings.Contains(strings.ToLower(said), "manifest id") {
			t.Errorf("%v: the text of lps copy changed: %s", form, said)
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
