// Package c2pa reads the label of the active manifest of the Content Credentials in a picture.
// It is an identifier and nothing more: no signature or hash is checked here.
package c2pa

// The rules are those of the C2PA specification 2.3. The manifest store is a JUMBF superbox in
// the APP11 segments of a JPEG (A.3.1, ISO 19566-5 D.2) or in the caBX chunk of a PNG (A.3.2).
// The last manifest in it is the active one, and it may hold boxes of other types (11.1.4.2). A
// manifest's label is a urn:c2pa (8.1). An asset with two stores counts as one with none
// (15.5.2.1).

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"regexp"
	"slices"
)

// uuidTail ends the type UUID of each C2PA box, after its four letters.
const uuidTail = "\x00\x11\x00\x10\x80\x00\x00\xaa\x00\x38\x9b\x71"

// A colon parts the fields, so the claim generator of printable ASCII has none.
var manifestLabel = regexp.MustCompile(`^urn:c2pa:[0-9A-Fa-f]{8}(-[0-9A-Fa-f]{4}){3}-[0-9A-Fa-f]{12}(:[!-9;-~]{0,32}(:[0-9]+_[0-9]+)?)?$`)

// maxLabel is well above the length of a label with a claim generator and a version.
const maxLabel = 128

// ActiveManifest gives the label of the active manifest in a JPEG or a PNG, and false when
// none can be read.
func ActiveManifest(data []byte) (string, bool) {
	var store []byte
	stores := 0
	for _, b := range embedded(data) {
		kind, body, rest, ok := nextBox(b)
		if !ok || kind != "jumb" || len(rest) != 0 {
			continue
		}
		if uuid, _, contents, ok := description(body); ok && uuid == "c2pa" {
			store = contents
			stores++
		}
	}
	if stores != 1 {
		return "", false
	}
	active := ""
	for len(store) > 0 {
		kind, body, rest, ok := nextBox(store)
		if !ok {
			return "", false
		}
		store = rest
		if kind != "jumb" {
			continue
		}
		uuid, label, _, ok := description(body)
		if !ok {
			return "", false // it may be the active manifest
		}
		// A standard, an update and a compressed manifest.
		if uuid == "c2ma" || uuid == "c2um" || uuid == "c2cm" {
			active = label
		}
	}
	if len(active) > maxLabel || !manifestLabel.MatchString(active) {
		return "", false
	}
	return active, true
}

// nextBox splits the first JUMBF box off data. A box says its own length, header included. A
// length past the end is refused, and so is 0, which means "to the end", so that a cut file
// never reads as a whole one.
func nextBox(data []byte) (kind string, body, rest []byte, ok bool) {
	if len(data) < 8 {
		return "", nil, nil, false
	}
	size, header := uint64(binary.BigEndian.Uint32(data)), uint64(8)
	if size == 1 && len(data) >= 16 {
		size, header = binary.BigEndian.Uint64(data[8:]), 16
	}
	if size < header || size > uint64(len(data)) {
		return "", nil, nil, false
	}
	return string(data[4:8]), data[header:size], data[size:], true
}

// description reads the description box that starts the body of a superbox. uuid is the four
// letters of a C2PA type UUID, and empty for any other. label is empty when there is none.
func description(superbox []byte) (uuid, label string, contents []byte, ok bool) {
	kind, d, contents, ok := nextBox(superbox)
	// The type UUID, then a byte that says which fields follow.
	if !ok || kind != "jumd" || len(d) < 17 {
		return "", "", nil, false
	}
	if string(d[4:16]) == uuidTail {
		uuid = string(d[:4])
	}
	if d[16]&0x02 != 0 {
		text, _, ended := bytes.Cut(d[17:], []byte{0})
		if !ended {
			return "", "", nil, false
		}
		label = string(text)
	}
	return uuid, label, contents, true
}

// embedded is the JUMBF boxes that a JPEG or a PNG carries.
func embedded(data []byte) [][]byte {
	if rest, ok := bytes.CutPrefix(data, []byte("\xff\xd8")); ok {
		return inSegments(rest)
	}
	if rest, ok := bytes.CutPrefix(data, []byte("\x89PNG\r\n\x1a\n")); ok {
		return inChunks(rest)
	}
	return nil
}

// inSegments puts together the boxes of a JPEG from its APP11 segments. A box can span several,
// which share a box instance number, are ordered by packet sequence number from 1, and each
// repeat the box's length and type ahead of their part of its contents.
func inSegments(data []byte) (boxes [][]byte) {
	type packet struct {
		z    uint32
		data []byte
	}
	instances := map[uint16][]packet{}
walk:
	for len(data) >= 4 && data[0] == 0xff {
		switch marker := data[1]; {
		case marker == 0xff: // a fill byte
			data = data[1:]
		case marker == 0x01 || marker >= 0xd0 && marker <= 0xd8: // no length follows
			data = data[2:]
		case marker == 0xd9 || marker == 0xda: // the end, or the picture itself
			break walk
		default:
			n := int(binary.BigEndian.Uint16(data[2:]))
			if n < 2 || n > len(data)-2 {
				break walk
			}
			segment := data[4 : 2+n]
			data = data[2+n:]
			// "JP", the instance, the sequence number, then the box from its length on.
			if marker == 0xeb && len(segment) >= 16 && string(segment[:2]) == "JP" {
				instance := binary.BigEndian.Uint16(segment[2:])
				instances[instance] = append(instances[instance], packet{binary.BigEndian.Uint32(segment[4:]), segment[8:]})
			}
		}
	}
next:
	for _, packets := range instances {
		slices.SortFunc(packets, func(a, b packet) int { return cmp.Compare(a.z, b.z) })
		header := 8
		if binary.BigEndian.Uint32(packets[0].data) == 1 {
			header = 16
		}
		if len(packets[0].data) < header {
			continue
		}
		head := packets[0].data[:header]
		whole := slices.Clone(head)
		for i, p := range packets {
			// A gap or a repeat breaks the count.
			if p.z != uint32(i+1) || !bytes.HasPrefix(p.data, head) {
				continue next
			}
			whole = append(whole, p.data[header:]...)
		}
		boxes = append(boxes, whole)
	}
	return boxes
}

// inChunks is the contents of each caBX chunk of a PNG.
func inChunks(data []byte) (boxes [][]byte) {
	// A chunk is its length, its type, its contents and a checksum.
	for len(data) >= 12 {
		n := uint64(binary.BigEndian.Uint32(data))
		if n > uint64(len(data)-12) || string(data[4:8]) == "IEND" {
			break
		}
		if string(data[4:8]) == "caBX" {
			boxes = append(boxes, data[8:8+n])
		}
		data = data[12+n:]
	}
	return boxes
}
