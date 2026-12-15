package formats

import (
	"encoding/binary"
	"testing"
)

func FuzzSniff(f *testing.F) {
	ftyp := func(declared uint32, major string, brands ...string) []byte {
		b := binary.BigEndian.AppendUint32(nil, declared)
		b = append(b, "ftyp"...)
		b = append(b, major...)
		b = append(b, 0, 0, 0, 0)
		for _, x := range brands {
			b = append(b, x...)
		}
		return b
	}
	for _, s := range [][]byte{
		nil, {}, []byte("%PDF-1.7"), {0xff, 0xd8, 0xff}, pngSignature, []byte("GIF89a"),
		[]byte("RIFF\x00\x00\x00\x00WEBP"), []byte("RIFF"), tiffLE, tiffBE,
		ftyp(24, "avif", "mif1", "heic"), ftyp(24, "isom", "avis", "mif1"), ftyp(0, "isom"),
		ftyp(0xffffffff, "qt  ", "qt  "), ftyp(15, "isom"), ftyp(16, "mp42"), ftyp(1<<31, "heic"),
		ftyp(12, "isom"), []byte("\x00\x00\x00\x18ftyp"), []byte("\xff\xff\xff\xffftypisom"),
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		got, ok := Sniff(b)
		if !ok {
			if got != (Format{}) {
				t.Fatalf("no match but returned %+v", got)
			}
			return
		}
		want, found := ByID(got.ID)
		if !found || want != got {
			t.Fatalf("Sniff returned %+v, which is not a row of the formats table", got)
		}
		// Sniff only ever reads HeaderBytes, so the rest of a file cannot change the answer.
		if len(b) > HeaderBytes {
			if again, ok := Sniff(b[:HeaderBytes]); !ok || again != got {
				t.Fatalf("answer depends on bytes past HeaderBytes: %+v vs %+v", got, again)
			}
		}
	})
}
