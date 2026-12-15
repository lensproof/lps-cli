package formats

// Ways this package can fail a user:
//   - It names a different type than the backend would, so the API answers 415 type_mismatch
//     or 400 unrecognized_file, and both are admitted requests that spend a signature.
//   - It lets an oversized file through, so the API answers 413, which also spends one.
//   - It refuses a file the backend would accept, so the user cannot sign at all.
// The drift test runs the server's own sniffer on the same vectors when LPS_BACKEND_FORMATS
// points at its registry.

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func ftyp(major string, compatible ...string) []byte {
	size := 16 + 4*len(compatible)
	b := make([]byte, 0, size+8)
	b = binary.BigEndian.AppendUint32(b, uint32(size))
	b = append(b, "ftyp"...)
	b = append(b, major...)
	b = append(b, 0, 0, 0, 0)
	for _, c := range compatible {
		b = append(b, c...)
	}
	return append(b, "mdat"...)
}

// vectors maps a name to bytes and the format id the backend assigns ("" means unrecognized).
func vectors() []struct {
	name string
	data []byte
	want string
} {
	return []struct {
		name string
		data []byte
		want string
	}{
		{"pdf", []byte("%PDF-1.7\n"), "pdf"},
		{"pdf with leading junk", []byte(" %PDF-1.7\n"), ""},
		{"jpeg", []byte{0xff, 0xd8, 0xff, 0xe0, 0, 0x10}, "jpeg"},
		{"png", []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0}, "png"},
		{"gif87a", []byte("GIF87a...."), "gif"},
		{"gif89a", []byte("GIF89a...."), "gif"},
		{"webp", []byte("RIFF\x00\x00\x00\x00WEBPVP8 "), "webp"},
		{"riff wav", []byte("RIFF\x00\x00\x00\x00WAVEfmt "), ""},
		{"tiff le", []byte{'I', 'I', 0x2a, 0, 8, 0, 0, 0}, "tiff"},
		{"tiff be", []byte{'M', 'M', 0, 0x2a, 0, 0, 0, 8}, "tiff"},
		{"avif major", ftyp("avif", "mif1", "miaf"), "avif"},
		{"avif in compatible wins over heif major", ftyp("heic", "mif1", "avis"), "avif"},
		{"heic", ftyp("heic", "mif1", "heic"), "heic"},
		{"heif via mif1 compatible", ftyp("abcd", "mif1"), "heic"},
		{"mov", ftyp("qt  ", "qt  "), "mov"},
		{"mp4 isom", ftyp("isom", "isom", "iso2", "avc1", "mp41"), "mp4"},
		{"mp4 M4V", ftyp("M4V ", "M4V ", "M4A "), "mp4"},
		{"m4a lists isom only as compatible", ftyp("M4A ", "M4A ", "mp42", "isom"), ""},
		{"ftyp box too small", append([]byte{0, 0, 0, 8}, "ftypisom"...), ""},
		{"empty", nil, ""},
		{"text", []byte("hello world"), ""},
	}
}

func TestSniffMatchesBackendRules(t *testing.T) {
	for _, v := range vectors() {
		t.Run(v.name, func(t *testing.T) {
			got, ok := Sniff(v.data)
			if v.want == "" {
				if ok {
					t.Fatalf("Sniff = %s, want unrecognized", got.ID)
				}
				return
			}
			if !ok || got.ID != v.want {
				t.Fatalf("Sniff = %q (ok=%v), want %q", got.ID, ok, v.want)
			}
		})
	}
}

func TestSniffCompatibleBrandScanIsBounded(t *testing.T) {
	// 100 filler brands, then avif. The backend stops after 64 compatible brands, so this
	// file is not AVIF, and with no HEIF or video major brand it is unrecognized.
	brands := make([]string, 0, 101)
	for range 100 {
		brands = append(brands, "zzzz")
	}
	brands = append(brands, "avif")
	if got, ok := Sniff(ftyp("zzzz", brands...)); ok {
		t.Fatalf("Sniff = %s, want unrecognized past the 64-brand window", got.ID)
	}
}

func TestCaps(t *testing.T) {
	cases := map[string][2]int64{
		"pdf":  {10_000_000, 10_000_000},
		"jpeg": {10_000_000, 10_000_000},
		"mp4":  {30_000_000, 32_000_000},
		"mov":  {30_000_000, 32_000_000},
	}
	for id, want := range cases {
		f, ok := ByID(id)
		if !ok {
			t.Fatalf("ByID(%q) missing", id)
		}
		if f.Cap(Sign) != want[0] || f.Cap(Validate) != want[1] {
			t.Errorf("%s caps = %d/%d, want %d/%d", id, f.Cap(Sign), f.Cap(Validate), want[0], want[1])
		}
	}
	if len(All) != 10 {
		t.Errorf("len(All) = %d, want 10", len(All))
	}
}

// backendFormats is the path to the server's format registry, the source of truth, from
// LPS_BACKEND_FORMATS. The test is skipped when it is unset or node is missing, and
// LPS_REQUIRE_DRIFT=1 turns the skip into a failure.
func backendFormats(t *testing.T) string {
	t.Helper()
	path := os.Getenv("LPS_BACKEND_FORMATS")
	if path == "" {
		path = "LPS_BACKEND_FORMATS (unset)"
	}
	abs, _ := filepath.Abs(path)
	_, statErr := os.Stat(abs)
	_, nodeErr := exec.LookPath("node")
	if statErr != nil || nodeErr != nil {
		if os.Getenv("LPS_REQUIRE_DRIFT") == "1" {
			t.Fatalf("drift check required, but backend registry %s or node is missing", abs)
		}
		t.Skipf("backend registry %s or node not available", abs)
	}
	return abs
}

func TestRegistryAndSnifferMatchBackend(t *testing.T) {
	registry := backendFormats(t)
	type vec struct {
		Name string `json:"name"`
		Hex  []byte `json:"hex"`
	}
	var in []vec
	for _, v := range vectors() {
		in = append(in, vec{v.name, v.data})
	}
	payload, _ := json.Marshal(in)
	script := `
import { MEDIA_FORMATS, sniffMediaFormat } from ` + jsString("file://"+registry) + `;
const input = JSON.parse(process.argv[1]);
const sniffed = Object.fromEntries(input.map((v) => [v.name, sniffMediaFormat(Buffer.from(v.hex ?? "", "base64"))?.id ?? ""]));
const table = MEDIA_FORMATS.map(({ id, mime, maxBytes, validateMaxBytes }) => ({ id, mime, maxBytes, validateMaxBytes }));
process.stdout.write(JSON.stringify({ table, sniffed }));
`
	cmd := exec.Command("node", "--input-type=module", "-e", script, string(payload))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, stderr.String())
	}
	var got struct {
		Table []struct {
			ID               string `json:"id"`
			MIME             string `json:"mime"`
			MaxBytes         int64  `json:"maxBytes"`
			ValidateMaxBytes int64  `json:"validateMaxBytes"`
		} `json:"table"`
		Sniffed map[string]string `json:"sniffed"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("parse node output: %v", err)
	}
	if len(got.Table) != len(All) {
		t.Fatalf("backend has %d formats, CLI has %d", len(got.Table), len(All))
	}
	for i, b := range got.Table {
		c := All[i]
		if b.ID != c.ID || b.MIME != c.MIME || b.MaxBytes != c.MaxBytes || b.ValidateMaxBytes != c.ValidateMaxBytes {
			t.Errorf("row %d: backend %+v, CLI {%s %s %d %d}", i, b, c.ID, c.MIME, c.MaxBytes, c.ValidateMaxBytes)
		}
	}
	for _, v := range vectors() {
		if got.Sniffed[v.name] != v.want {
			t.Errorf("vector %q: backend sniffs %q, test expects %q", v.name, got.Sniffed[v.name], v.want)
		}
	}
}

func jsString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
