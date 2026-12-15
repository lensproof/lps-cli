// Package formats is the CLI's copy of the file types Lens Proof Sign accepts and the rules
// the API uses to tell them apart (https://sign.lensproof.app/docs/media-types). The server's
// registry is the source of truth; TestRegistryAndSnifferMatchBackend fails when the two
// disagree.
//
// The bytes decide the type, never the file name, exactly as the API does. Checking here
// first matters because the API counts a request that ends in 413, 415 type_mismatch, or
// 400 unrecognized_file, so a wrong guess spends a signature.
package formats

import (
	"bytes"
	"encoding/binary"
)

type Purpose int

const (
	Sign Purpose = iota
	Validate
)

type Format struct {
	ID               string
	Kind             string
	MIME             string
	Ext              string
	Label            string
	MaxBytes         int64
	ValidateMaxBytes int64
}

func (f Format) Cap(p Purpose) int64 {
	if p == Validate {
		return f.ValidateMaxBytes
	}
	return f.MaxBytes
}

const (
	standardBytes      = 10_000_000
	videoBytes         = 30_000_000
	videoValidateBytes = 32_000_000
)

// All is in the backend's order, so the drift test compares row by row.
var All = []Format{
	{"pdf", "document", "application/pdf", "pdf", "PDF", standardBytes, standardBytes},
	{"jpeg", "image", "image/jpeg", "jpg", "JPEG", standardBytes, standardBytes},
	{"png", "image", "image/png", "png", "PNG", standardBytes, standardBytes},
	{"webp", "image", "image/webp", "webp", "WebP", standardBytes, standardBytes},
	{"gif", "image", "image/gif", "gif", "GIF", standardBytes, standardBytes},
	{"tiff", "image", "image/tiff", "tiff", "TIFF", standardBytes, standardBytes},
	{"heic", "image", "image/heic", "heic", "HEIC", standardBytes, standardBytes},
	{"avif", "image", "image/avif", "avif", "AVIF", standardBytes, standardBytes},
	{"mp4", "video", "video/mp4", "mp4", "MP4", videoBytes, videoValidateBytes},
	{"mov", "video", "video/quicktime", "mov", "MOV", videoBytes, videoValidateBytes},
}

func ByID(id string) (Format, bool) {
	for _, f := range All {
		if f.ID == id {
			return f, true
		}
	}
	return Format{}, false
}

// HeaderBytes is the most of a file Sniff ever reads.
const HeaderBytes = 16 + 4*maxCompatibleBrands

const maxCompatibleBrands = 64

var (
	pngSignature = []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}
	tiffLE       = []byte{'I', 'I', 0x2a, 0}
	tiffBE       = []byte{'M', 'M', 0, 0x2a}
	avifBrands   = set("avif", "avis")
	heifBrands   = set("heic", "heix", "heim", "heis", "hevc", "hevx", "mif1", "msf1", "heif")
	// Major brand only: M4A and 3GPP files list isom or mp42 as a compatible brand.
	mp4Brands = set("isom", "iso2", "iso3", "iso4", "iso5", "iso6", "iso7", "iso8", "iso9",
		"mp41", "mp42", "avc1", "M4V ", "mmp4", "dash", "MSNV", "f4v ")
)

func set(items ...string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, s := range items {
		m[s] = true
	}
	return m
}

func Sniff(b []byte) (Format, bool) {
	return ByID(sniffID(b))
}

func sniffID(b []byte) string {
	switch {
	case bytes.HasPrefix(b, []byte("%PDF-")):
		return "pdf"
	case bytes.HasPrefix(b, []byte{0xff, 0xd8, 0xff}):
		return "jpeg"
	case bytes.HasPrefix(b, pngSignature):
		return "png"
	case bytes.HasPrefix(b, []byte("GIF87a")), bytes.HasPrefix(b, []byte("GIF89a")):
		return "gif"
	case len(b) >= 12 && bytes.HasPrefix(b, []byte("RIFF")) && string(b[8:12]) == "WEBP":
		return "webp"
	case bytes.HasPrefix(b, tiffLE), bytes.HasPrefix(b, tiffBE):
		return "tiff"
	}
	return sniffISOBMFF(b)
}

func sniffISOBMFF(b []byte) string {
	if len(b) < 12 || string(b[4:8]) != "ftyp" {
		return ""
	}
	declared := int(binary.BigEndian.Uint32(b[0:4]))
	if declared < 16 {
		return ""
	}
	major := string(b[8:12])
	if avifBrands[major] {
		return "avif"
	}
	sawHEIF := heifBrands[major]
	end := min(declared, len(b), HeaderBytes)
	for off := 16; off+4 <= end; off += 4 {
		if avifBrands[string(b[off:off+4])] {
			return "avif"
		}
		if heifBrands[string(b[off:off+4])] {
			sawHEIF = true
		}
	}
	switch {
	case sawHEIF:
		return "heic"
	case major == "qt  ":
		return "mov"
	case mp4Brands[major]:
		return "mp4"
	}
	return ""
}
