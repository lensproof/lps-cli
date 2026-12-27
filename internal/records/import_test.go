package records

// Ways reading a file to import can hurt a user: a damaged or cut off export is read as a whole
// one, so that nobody looks for what is missing, or a hostile file stops the program. What the
// command does with what it reads is tested in internal/cli.

import (
	"bytes"
	"encoding/json"
	"testing"
)

func FuzzReadExport(f *testing.F) {
	for _, seed := range []string{
		`{"version":1,"records":[{"version":1,"photoId":"a"}],"labels":[{"label":"b"}]}`,
		`{"labels":[],"records":[],"later":{"field":[1]}}`,
		`{"version":1,"records":[{"version":1}`,
		`{"version":1,"records":[],"labels":[]}{}`,
		`{"records":null}`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		err := ReadExport(bytes.NewReader(data), func(Record) error { return nil }, func(Label) error { return nil })
		if err == nil && !json.Valid(data) {
			t.Fatalf("%q was read as a whole export", data)
		}
	})
}
