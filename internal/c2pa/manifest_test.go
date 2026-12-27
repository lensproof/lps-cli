package c2pa

// The label of the active manifest names one signed file, so that a person can tie an answer of
// lps trace to it.
//
// Ways it can hurt a user:
//   - It is the label of an ingredient's or an earlier manifest, so the answer is tied to another
//     file.
//   - It comes from a JUMBF box that is not a C2PA manifest store, or from one of two stores.
//   - A real signed copy gives none, because its store spans several APP11 segments.
//   - A cut or damaged file gives another label, panics, or makes lps allocate what a length says.
//   - A label with a control character or a line break gets to the terminal or the report.

import (
	"bytes"
	"encoding/binary"
	hexenc "encoding/hex"
	"slices"
	"strings"
	"testing"
)

const (
	active = "urn:c2pa:6f1f0c52-6a0e-4d0b-9a53-2f8d1a7f3b10"
	parent = "urn:c2pa:11111111-2222-4333-8444-555555555555"
)

func box(kind string, body ...[]byte) []byte {
	all := bytes.Join(body, nil)
	out := binary.BigEndian.AppendUint32(nil, uint32(8+len(all)))
	return append(append(out, kind...), all...)
}

// xlBox is box with its length in the eight bytes after the type.
func xlBox(kind string, body ...[]byte) []byte {
	all := bytes.Join(body, nil)
	out := append(binary.BigEndian.AppendUint32(nil, 1), kind...)
	return append(binary.BigEndian.AppendUint64(out, uint64(16+len(all))), all...)
}

// jumd is a description box. kind is the four letters that start a C2PA type UUID.
func jumd(kind string, toggles byte, rest string) []byte {
	tail, _ := hexenc.DecodeString("00110010800000AA00389B71")
	return box("jumd", []byte(kind), tail, []byte{toggles}, []byte(rest))
}

func superbox(kind, label string, contents ...[]byte) []byte {
	return box("jumb", append([][]byte{jumd(kind, 3, label+"\x00")}, contents...)...)
}

func manifest(label string) []byte {
	return superbox("c2ma", label, superbox("c2cl", "c2pa.claim.v2", box("cbor", []byte("a claim of some length"))))
}

func storeOf(manifests ...[]byte) []byte { return superbox("c2pa", "c2pa", manifests...) }

func segment(marker byte, body ...[]byte) []byte {
	all := bytes.Join(body, nil)
	return append(binary.BigEndian.AppendUint16([]byte{0xff, marker}, uint16(2+len(all))), all...)
}

// app11 cuts a box into APP11 segments that carry at most size bytes of its contents each.
func app11(instance uint16, b []byte, size int) (segments [][]byte) {
	head := 8
	if binary.BigEndian.Uint32(b) == 1 {
		head = 16
	}
	for z, rest := uint32(1), b[head:]; len(rest) > 0; z++ {
		n := min(size, len(rest))
		segments = append(segments, packet(instance, z, b[:head], rest[:n]))
		rest = rest[n:]
	}
	return segments
}

func packet(instance uint16, z uint32, head, part []byte) []byte {
	return segment(0xeb, []byte("JP"), binary.BigEndian.AppendUint16(nil, instance), binary.BigEndian.AppendUint32(nil, z), head, part)
}

func jpegOf(segments ...[]byte) []byte {
	out := append([]byte{0xff, 0xd8}, segment(0xe0, []byte("JFIF\x00\x01\x02\x00\x00\x01\x00\x01\x00\x00"))...)
	out = append(out, bytes.Join(segments, nil)...)
	out = append(out, segment(0xda, []byte{1, 1, 0, 0, 63, 0})...)
	return append(out, "the picture itself\xff\xd9"...)
}

// signed is a JPEG with this box in APP11 segments.
func signed(b []byte, size int) []byte { return jpegOf(app11(1, b, size)...) }

func chunk(kind string, data []byte) []byte {
	out := binary.BigEndian.AppendUint32(nil, uint32(len(data)))
	return append(append(append(out, kind...), data...), "crc!"...)
}

func pngOf(stores ...[]byte) []byte {
	out := append([]byte("\x89PNG\r\n\x1a\n"), chunk("IHDR", make([]byte, 13))...)
	for _, s := range stores {
		out = append(out, chunk("caBX", s)...)
	}
	return append(append(out, chunk("IDAT", []byte("pixels"))...), chunk("IEND", nil)...)
}

func TestReadsTheActiveManifest(t *testing.T) {
	two := storeOf(manifest(parent), manifest(active))
	other := superbox("json", "c2pa", manifest(parent))
	inPieces := app11(1, two, 16)
	if len(inPieces) < 4 {
		t.Fatalf("the store is in %d segments, which tests nothing", len(inPieces))
	}
	reversed := slices.Clone(inPieces)
	slices.Reverse(reversed)
	mixed := [][]byte{segment(0xeb, []byte("XT of another kind, long enough to look into"))}
	mixed = append(mixed, app11(7, other, 1000)...)
	mixed = append(mixed, inPieces[0])
	mixed = append(mixed, app11(9, other, 20)...)
	mixed = append(mixed, inPieces[1:]...)

	for what, data := range map[string][]byte{
		"a JPEG":                     signed(storeOf(manifest(active)), 60000),
		"a PNG":                      pngOf(storeOf(manifest(active))),
		"the last of two manifests":  signed(two, 60000),
		"the last of two, in a PNG":  pngOf(two),
		"the last of three":          signed(storeOf(manifest(parent), manifest(parent), manifest(active)), 60000),
		"an update manifest":         signed(storeOf(manifest(parent), superbox("c2um", active)), 60000),
		"a compressed manifest":      signed(storeOf(manifest(parent), superbox("c2cm", active)), 60000),
		"a box of another type last": signed(storeOf(manifest(active), superbox("zzzz", parent), box("free", []byte("x"))), 60000),
		"several segments":           jpegOf(inPieces...),
		"segments out of order":      jpegOf(reversed...),
		"a long length field":        signed(xlBox("jumb", jumd("c2pa", 3, "c2pa\x00"), manifest(active)), 16),
		"beside other boxes":         jpegOf(mixed...),
		"a PNG beside another box":   pngOf(other, two),
		"fill bytes before a marker": jpegOf(append([][]byte{{0xff, 0xff}}, inPieces...)...),
	} {
		if got, ok := ActiveManifest(data); got != active || !ok {
			t.Errorf("%s: %q, %v", what, got, ok)
		}
	}
}

func TestGivesNoneRatherThanGuess(t *testing.T) {
	good := storeOf(manifest(parent), manifest(active))
	pieces := app11(1, good, 16)
	// with is good with its four bytes at i replaced by n.
	with := func(i int, n uint32) []byte {
		b := slices.Clone(good)
		binary.BigEndian.PutUint32(b[i:], n)
		return b
	}
	last := len(good) - len(manifest(active))
	huge := xlBox("jumb", jumd("c2pa", 3, "c2pa\x00"), manifest(active))
	binary.BigEndian.PutUint64(huge[8:], 1<<62)
	otherHead := slices.Clone(pieces[1])
	otherHead[15]++ // the length of the box that the second segment repeats
	past := signed(good, 60000)
	binary.BigEndian.PutUint16(past[bytes.Index(past, []byte("JP"))-2:], 0xfff0)
	short := signed(good, 60000)
	binary.BigEndian.PutUint16(short[bytes.Index(short, []byte("JP"))-2:], 1)
	// One segment for each of the two manifests, which are of one size, so that the first one's in
	// place of the second's leaves every length right.
	first := last - len(manifest(parent))
	description, one := packet(1, 1, good[:8], good[8:first]), packet(1, 2, good[:8], good[first:last])
	longChunk := pngOf(good)
	binary.BigEndian.PutUint32(longChunk[bytes.Index(longChunk, []byte("caBX"))-4:], 0xfffffff0)

	for what, data := range map[string][]byte{
		"nothing":                                      nil,
		"not a picture":                                good,
		"a JPEG of no more than a start":               {0xff, 0xd8},
		"a JPEG with no store":                         jpegOf(),
		"a PNG with no store":                          pngOf(),
		"two stores in a JPEG":                         jpegOf(append(app11(1, good, 60000), app11(2, good, 60000)...)...),
		"two stores in a PNG":                          pngOf(good, good),
		"a whole store beside one that lost a segment": jpegOf(append(slices.Delete(app11(1, good, 16), 1, 2), app11(2, storeOf(manifest(parent)), 60000)...)...),
		"a whole store beside a short segment":         jpegOf(append(app11(1, storeOf(manifest(parent)), 60000), packet(2, 1, []byte{0, 0, 0, 1, 'j', 'u', 'm', 'b'}, nil))...),
		"a whole store beside one with a byte more":    pngOf(append(slices.Clone(good), 0), storeOf(manifest(parent))),
		"a whole store before one of a wrong length":   pngOf(storeOf(manifest(parent)), with(0, uint32(len(good)+1))),
		"a box that is not a C2PA store":               signed(superbox("json", "c2pa", manifest(active)), 60000),
		"a store with no manifest":                     signed(storeOf(), 60000),
		"a last manifest with no label":                signed(storeOf(manifest(parent), box("jumb", jumd("c2ma", 0, ""))), 60000),
		"a last box with no description":               signed(storeOf(manifest(parent), box("jumb", box("cbor", []byte("x")))), 60000),
		"a label with no end":                          signed(storeOf(manifest(parent), box("jumb", jumd("c2ma", 3, active))), 60000),
		"a missing segment":                            jpegOf(slices.Delete(slices.Clone(pieces), 2, 3)...),
		"no first segment":                             jpegOf(pieces[1:]...),
		"a segment twice":                              jpegOf(append(slices.Clone(pieces), pieces[1])...),
		"a segment twice for another":                  jpegOf(description, one, one),
		"a segment of another box":                     jpegOf(append([][]byte{pieces[0], otherHead}, pieces[2:]...)...),
		"a store longer than it says":                  signed(with(0, uint32(len(good)-1)), 60000),
		"a store shorter than it says":                 signed(with(0, uint32(len(good)+1)), 60000),
		"a length that ends a manifest early":          signed(with(0, uint32(last)), 60000),
		"a store of length 0":                          signed(with(0, 0), 60000),
		"a store shorter than its header":              pngOf(with(0, 7)),
		"a manifest past the store's end":              signed(with(last, 0xffffffff), 60000),
		"a manifest of length 0":                       signed(with(last, 0), 60000),
		"a length of 2^62":                             signed(huge, 60000),
		"a long length that is cut off":                pngOf([]byte{0, 0, 0, 1, 'j', 'u', 'm', 'b'}),
		"a segment past the end":                       past,
		"a segment with no length":                     short,
		"a chunk past the end":                         longChunk,
	} {
		if got, ok := ActiveManifest(data); got != "" || ok {
			t.Errorf("%s: %q, %v", what, got, ok)
		}
	}
}

func TestACutFileNeverGivesAnotherLabel(t *testing.T) {
	store := storeOf(manifest(parent), manifest(active))
	for what, data := range map[string][]byte{"a JPEG": signed(store, 16), "a PNG": pngOf(store)} {
		read := 0
		for n := range len(data) + 1 {
			got, ok := ActiveManifest(data[:n:n])
			if ok {
				read++
			}
			if got != "" && got != active || ok != (got != "") {
				t.Fatalf("%s cut to %d of %d bytes: %q, %v", what, n, len(data), got, ok)
			}
		}
		if read == 0 || read == len(data)+1 {
			t.Errorf("%s: %d of %d cuts gave a label", what, read, len(data)+1)
		}
	}
}

func TestTakesOnlyWhatAManifestLabelCanBe(t *testing.T) {
	for _, label := range []string{
		active,
		"urn:c2pa:F9168C5E-CEB2-4FAA-B6BF-329BF39FA1E4",
		active + ":acme",
		active + ":acme:2_1",
		active + "::2_1",
		active + ":" + strings.Repeat("a", 32),
	} {
		if got, ok := ActiveManifest(pngOf(storeOf(manifest(label)))); got != label || !ok {
			t.Errorf("%q: %q, %v", label, got, ok)
		}
	}
	for _, label := range []string{
		"",
		"urn:c2pa:",
		"c2pa",
		"urn:uuid:6f1f0c52-6a0e-4d0b-9a53-2f8d1a7f3b10",
		"urn:c2pa:6f1f0c52-6a0e-4d0b-9a53-2f8d1a7f3b1",
		"urn:c2pa:6f1f0c52-6a0e-4d0b-9a53-2f8d1a7f3b1g",
		"x" + active,
		active + "0",
		active + " ",
		active + "\n",
		active + "\r\nFor: someone else",
		active + ":\x1b[2J",
		active + ":\u202egpj",
		active + ":é",
		active + ":two words",
		active + ":" + strings.Repeat("a", 33),
		active + ":acme:2",
		active + ":acme:1_" + strings.Repeat("1", 100),
	} {
		if got, ok := ActiveManifest(pngOf(storeOf(manifest(parent), manifest(label)))); got != "" || ok {
			t.Errorf("%q: %q, %v", label, got, ok)
		}
	}
}

func FuzzActiveManifest(f *testing.F) {
	store := storeOf(manifest(parent), manifest(active))
	for _, seed := range [][]byte{
		nil, signed(store, 60000), signed(store, 16), pngOf(store), jpegOf(), pngOf(store, store),
		signed(xlBox("jumb", jumd("c2pa", 3, "c2pa\x00"), manifest(active)), 16),
		pngOf([]byte{0, 0, 0, 1, 'j', 'u', 'm', 'b'}), []byte("\xff\xd8\xff"),
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		got, ok := ActiveManifest(data)
		if ok != (got != "") {
			t.Fatalf("%q, %v", got, ok)
		}
		if len(got) > 128 || ok && !strings.HasPrefix(got, "urn:c2pa:") || strings.IndexFunc(got, func(r rune) bool { return r < '!' || r > '~' }) >= 0 {
			t.Fatalf("not a manifest label: %q", got)
		}
	})
}
