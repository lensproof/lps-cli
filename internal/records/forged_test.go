package records

// Anyone with the public key can seal a record, so what opens is not yet what it says it is.
// Ways that can fail a user:
//   - A record pairs one copy's id with another copy's name, so lps trace shows the label of
//     the wrong recipient.
//   - A record puts one photo's key under another photo's id.

import (
	"encoding/base64"
	"testing"
)

func TestRecordWhoseIDsDoNotComeFromWhatItHoldsDoesNotOpen(t *testing.T) {
	k, err := NewKey()
	must(t, err)
	photoKey := make([]byte, secretBytes)
	name, other := make([]byte, secretBytes), make([]byte, secretBytes)
	name[0], other[0] = 1, 2

	// Another copy's name under this copy's id, sealed correctly in every other way.
	r := Record{Version: Version, OrgID: org, PhotoID: PhotoID(photoKey, org), CopyID: CopyID(photoKey, name)}
	aead, err := copyCipher(photoKey, org, r.CopyID)
	must(t, err)
	r.Copy = base64.StdEncoding.EncodeToString(aead.Seal(nil, nil, other, copyAAD(org, r.PhotoID, r.CopyID)))
	if got, err := OpenCopy(photoKey, r); err == nil {
		t.Errorf("opened as %s", got)
	}

	// This photo key under another photo's id.
	p := Record{Version: Version, OrgID: org, PhotoID: PhotoID(other, org), KeyID: k.ID(), Suite: Suite}
	envelope, err := k.hpkeSeal([]byte(label), envelopeAAD(org, p.KeyID, p.PhotoID, "photo"), append(append([]byte{hasKey}, photoKey...), 'x'))
	must(t, err)
	p.Photo = base64.StdEncoding.EncodeToString(envelope)
	if _, _, err := k.OpenPhoto(p); err == nil {
		t.Error("another photo's id opened")
	}
}
