package records

// A file to import holds one record, or a whole export, which can be far larger than any record.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

var errNotWhole = errors.New("it is not a whole export as lps writes it")

// OpenImport opens the file at path and says by its contents what it holds. An export comes back
// as a stream for ReadExport, and anything else as the bytes of one record.
func OpenImport(path string) (record []byte, export io.ReadCloser, err error) {
	f, err := openRegular(path)
	if err != nil {
		return nil, nil, err
	}
	head, err := io.ReadAll(io.LimitReader(f, maxRecordFile+1))
	if err == nil && isExport(head) {
		return nil, struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(head), f), f}, nil
	}
	f.Close()
	if err == nil && len(head) > maxRecordFile {
		err = fmt.Errorf("%s is too large to be a record, and it is not an export", path)
	}
	return head, nil, err
}

// isExport says whether data begins a JSON object that has records or labels. Only the names at
// the top count, in any order, because another tool may have sorted them.
func isExport(data []byte) bool {
	d := json.NewDecoder(bytes.NewReader(data))
	if start, err := d.Token(); err != nil || start != json.Delim('{') {
		return false
	}
	for d.More() {
		name, err := d.Token()
		if err != nil {
			return false
		}
		if name == "records" || name == "labels" {
			return true
		}
		var value json.RawMessage
		if d.Decode(&value) != nil {
			return false
		}
	}
	return false
}

// capped reads r no further than the offset end, so that one huge value cannot fill memory.
type capped struct {
	r       io.Reader
	n, end  int64
	refused bool
}

func (c *capped) Read(p []byte) (int, error) {
	if c.n >= c.end {
		c.refused = true
		return 0, io.ErrUnexpectedEOF
	}
	n, err := c.r.Read(p[:min(int64(len(p)), c.end-c.n)])
	c.n += int64(n)
	return n, err
}

// ReadExport reads an export and hands over one record or label at a time, so that a file of any
// size is never held whole. It stops at a record or label larger than maxRecordFile, at damage,
// and at the first error of record or label. What it handed over before that is whole.
func ReadExport(r io.Reader, record func(Record) error, label func(Label) error) error {
	in := &capped{r: r}
	d := json.NewDecoder(in)
	// next lets d read one more value of at most maxRecordFile.
	next := func() *json.Decoder {
		in.end = d.InputOffset() + maxRecordFile
		return d
	}
	err := readExport(next, record, label)
	if in.refused {
		return errors.New("a record in it is larger than any that lps writes")
	}
	return err
}

func readExport(next func() *json.Decoder, record func(Record) error, label func(Label) error) error {
	if start, err := next().Token(); err != nil || start != json.Delim('{') {
		return errNotWhole
	}
	for next().More() {
		name, err := next().Token()
		if err != nil {
			return errNotWhole
		}
		switch name {
		case "records":
			err = each(next, record)
		case "labels":
			err = each(next, label)
		case "version":
			var version int
			if next().Decode(&version) != nil || version != Version {
				err = errors.New("it is an export of a version this lps does not know")
			}
		default:
			var value json.RawMessage
			if next().Decode(&value) != nil {
				err = errNotWhole
			}
		}
		if err != nil {
			return err
		}
	}
	if end, err := next().Token(); err != nil || end != json.Delim('}') {
		return errNotWhole
	}
	if _, err := next().Token(); err != io.EOF {
		return errors.New("something follows the export in the file")
	}
	return nil
}

// each hands keep every element of the array that the decoder is at.
func each[T any](next func() *json.Decoder, keep func(T) error) error {
	if start, err := next().Token(); err != nil || start != json.Delim('[') {
		return errNotWhole
	}
	for next().More() {
		var v T
		if next().Decode(&v) != nil {
			return errNotWhole
		}
		if err := keep(v); err != nil {
			return err
		}
	}
	if _, err := next().Token(); err != nil {
		return errNotWhole
	}
	return nil
}
