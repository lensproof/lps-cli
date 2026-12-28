package records

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hpke"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

const (
	// Suite is the API's name for how a record is sealed.
	Suite = "hpke-mlkem1024-sha384-aes256gcm"
	// Version is the version of a trace record and of its sealed form.
	Version = 1
	// detailedVersion is the version of a label that holds Details.
	detailedVersion = 2

	label        = "lens-proof-record-v1"
	encBytes     = 1568
	secretBytes  = 32
	noKey        = 0
	hasKey       = 1
	photoIDLabel = "lens-proof-photo-id-v1"
	copyIDLabel  = "lens-proof-copy-id-v1"
	copyKeyLabel = "lens-proof-copy-key-v1"
	labelContext = "lens-proof-local-label-v1"
	// detailsContext keeps a label's Details from opening as its label, and the other way round.
	detailsContext = "lens-proof-local-details-v1"
)

var (
	// ErrOtherKey means the record is sealed to another organization key than this one.
	ErrOtherKey = errors.New("the record is sealed to another key")
	// ErrDoesNotOpen means a wrong key, or a record that was changed or moved.
	ErrDoesNotOpen = errors.New("the record does not open: a wrong key, or changed data")
)

// Trace is one trace record as POST /v1/copies answers it. It is a secret.
type Trace struct {
	Version          int             `json:"version"`
	PhotoID          string          `json:"photoId"`
	Key              string          `json:"key"`
	Name             string          `json:"name"`
	Picture          string          `json:"picture"`
	FingerprintModel string          `json:"fingerprintModel"`
	Fingerprint      json.RawMessage `json:"fingerprint"`
}

// Record is a sealed trace record, the API's SealedRecord. A photo's first record holds all
// of it, and a later copy's only CopyID and Copy. The entries of /v1/records/list and
// /v1/records/read use the same names.
type Record struct {
	Version int    `json:"version"`
	OrgID   string `json:"orgId"`
	PhotoID string `json:"photoId"`
	KeyID   string `json:"keyId,omitempty"`
	Suite   string `json:"suite,omitempty"`
	Index   string `json:"index,omitempty"`
	Photo   string `json:"photo,omitempty"`
	CopyID  string `json:"copyId,omitempty"`
	Copy    string `json:"copy,omitempty"`
}

// Index is a photo's opened fingerprint. Fingerprint keeps the sealed bytes as they were.
type Index struct {
	FingerprintModel string          `json:"fingerprintModel"`
	Fingerprint      json.RawMessage `json:"fingerprint"`
}

// Usable says whether lps trace can compare the fingerprint: a list of numbers of a named model.
func (i Index) Usable() bool {
	// Pointers, because a null would otherwise read as 0 and be sealed as null.
	var numbers []*float64
	return i.FingerprintModel != "" && json.Unmarshal(i.Fingerprint, &numbers) == nil && len(numbers) > 0 && !slices.Contains(numbers, nil)
}

// PhotoID is the same for one photo key in one organization, and says nothing about either.
func PhotoID(photoKey []byte, orgID string) string {
	return id(photoKey, []byte(orgID), photoIDLabel)
}

// CopyID is made from the photo key and the copy's 32-byte name.
func CopyID(photoKey, name []byte) string { return id(photoKey, name, copyIDLabel) }

// textCipher seals the texts that lps keeps outside the records folder, with a key that is made
// from the private key.
func (k *Key) textCipher() cipher.AEAD {
	block, err := aes.NewCipher(derive(k.dk.Bytes(), nil, "lens-proof-cli-text-v1", secretBytes))
	if err != nil {
		panic(err) // Only for a wrong key length.
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		panic(err) // Only for another block size than that of AES.
	}
	return aead
}

// SealText seals text so that only this private key opens it.
func (k *Key) SealText(text string) string {
	return base64.StdEncoding.EncodeToString(k.textCipher().Seal(nil, nil, []byte(text), nil))
}

// OpenText opens what SealText sealed with this key.
func (k *Key) OpenText(sealed string) (text string, ok bool) {
	raw, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil {
		return "", false
	}
	opened, err := k.textCipher().Open(nil, nil, raw, nil)
	return string(opened), err == nil
}

func derive(secret, salt []byte, info string, length int) []byte {
	out, err := hkdf.Key(sha512.New384, secret, salt, info, length)
	if err != nil {
		panic(err) // Only for a length above 255 hashes.
	}
	return out
}

func id(secret, salt []byte, info string) string {
	return hex.EncodeToString(derive(secret, salt, info, 16))
}

// envelopeAAD binds an envelope to its organization, key, photo and kind.
func envelopeAAD(orgID, keyID, photoID, kind string) []byte {
	return []byte(strings.Join([]string{label, orgID, keyID, photoID, kind}, "|"))
}

// copyCipher gives each copy its own key, so that no two copies share a key and a nonce. Its
// sealed form is a random 12-byte nonce, the ciphertext and the tag.
func copyCipher(photoKey []byte, orgID, copyID string) (cipher.AEAD, error) {
	block, err := aes.NewCipher(derive(photoKey, []byte(orgID+"|"+copyID), copyKeyLabel, secretBytes))
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func copyAAD(orgID, photoID, copyID string) []byte {
	return []byte(strings.Join([]string{label, orgID, photoID, "copy:" + copyID}, "|"))
}

// hpkeSeal is one HPKE SealBase message: the encapsulated key, the ciphertext and its tag.
func (k *Key) hpkeSeal(info, aad, plaintext []byte) ([]byte, error) {
	priv, err := k.hpkeKey()
	if err != nil {
		return nil, err
	}
	enc, sender, err := hpke.NewSender(priv.PublicKey(), hpke.HKDFSHA384(), hpke.AES256GCM(), info)
	if err != nil {
		return nil, err
	}
	ct, err := sender.Seal(aad, plaintext)
	if err != nil {
		return nil, err
	}
	return append(enc, ct...), nil
}

func (k *Key) hpkeOpen(info, aad, envelope []byte) ([]byte, error) {
	priv, err := k.hpkeKey()
	if err != nil {
		return nil, err
	}
	if len(envelope) < encBytes {
		return nil, ErrDoesNotOpen
	}
	recipient, err := hpke.NewRecipient(envelope[:encBytes], priv, hpke.HKDFSHA384(), hpke.AES256GCM(), info)
	if err != nil {
		return nil, ErrDoesNotOpen
	}
	plaintext, err := recipient.Open(aad, envelope[encBytes:])
	if err != nil {
		return nil, ErrDoesNotOpen
	}
	return plaintext, nil
}

// parts are a trace record's fields, decoded and checked.
type parts struct{ photoKey, name, picture, index []byte }

func (t Trace) parts() (p parts, err error) {
	bad := func(field string) (parts, error) {
		return parts{}, fmt.Errorf("the trace record's %s is missing or not as the API writes it", field)
	}
	if t.Version != Version {
		return bad("version")
	}
	if p.photoKey, err = base64.StdEncoding.DecodeString(t.Key); err != nil || len(p.photoKey) != secretBytes || base64.StdEncoding.EncodeToString(p.photoKey) != t.Key {
		return bad("key")
	}
	if p.name, err = hex.DecodeString(t.Name); err != nil || len(p.name) != secretBytes || t.Name != strings.ToLower(t.Name) {
		return bad("name")
	}
	if p.picture, err = base64.StdEncoding.DecodeString(t.Picture); err != nil || len(p.picture) == 0 {
		return bad("picture")
	}
	if t.FingerprintModel == "" {
		return bad("fingerprintModel")
	}
	index := Index{t.FingerprintModel, t.Fingerprint}
	if !index.Usable() {
		return bad("fingerprint")
	}
	if p.index, err = json.Marshal(index); err != nil {
		return bad("fingerprint")
	}
	return p, nil
}

func (t Trace) Check() error {
	_, err := t.parts()
	return err
}

// Seal seals one trace record to this key for an organization. The picture and the
// fingerprint belong to the photo, so only its first copy carries them.
func (k *Key) Seal(orgID string, t Trace, firstCopy bool) (Record, error) {
	if orgID == "" || strings.Contains(orgID, "|") {
		return Record{}, errors.New("an organization id is needed, without |")
	}
	p, err := t.parts()
	if err != nil {
		return Record{}, err
	}
	r := Record{Version: Version, OrgID: orgID, PhotoID: PhotoID(p.photoKey, orgID), CopyID: CopyID(p.photoKey, p.name)}
	if firstCopy {
		photo := append(append([]byte{hasKey}, p.photoKey...), p.picture...)
		if err := k.sealPhoto(&r, p.index, photo); err != nil {
			return Record{}, err
		}
	}
	aead, err := copyCipher(p.photoKey, orgID, r.CopyID)
	if err != nil {
		return Record{}, err
	}
	r.Copy = base64.StdEncoding.EncodeToString(aead.Seal(nil, nil, p.name, copyAAD(orgID, r.PhotoID, r.CopyID)))
	return r, nil
}

// sealPhoto seals a photo's two envelopes into r, whose ids are set, and names this key in it.
func (k *Key) sealPhoto(r *Record, index, photo []byte) error {
	r.KeyID, r.Suite = k.ID(), Suite
	seal := func(kind string, plaintext []byte) (string, error) {
		envelope, err := k.hpkeSeal([]byte(label), envelopeAAD(r.OrgID, r.KeyID, r.PhotoID, kind), plaintext)
		return base64.StdEncoding.EncodeToString(envelope), err
	}
	var err error
	if r.Index, err = seal("index", index); err != nil {
		return err
	}
	r.Photo, err = seal("photo", photo)
	return err
}

func (k *Key) open(kind, orgID, keyID, photoID, sealed string) ([]byte, error) {
	envelope, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil {
		return nil, ErrDoesNotOpen
	}
	return k.hpkeOpen([]byte(label), envelopeAAD(orgID, keyID, photoID, kind), envelope)
}

// check refuses a record that this key or this version of lps cannot open, with the reason.
func (k *Key) check(r Record) error {
	// The suite and the key id are quoted from the record, which can be long.
	if r.Suite != "" && r.Suite != Suite {
		return fmt.Errorf("the record is sealed with a suite this lps does not know: %.64q", r.Suite)
	}
	if r.KeyID != "" && r.KeyID != k.ID() {
		return fmt.Errorf("%w: %.64q, and this key file is %s", ErrOtherKey, r.KeyID, k.ID())
	}
	return nil
}

// OpenIndex opens a photo's fingerprint.
func (k *Key) OpenIndex(r Record) (Index, error) {
	_, index, err := k.openIndex(r)
	return index, err
}

// openIndex also gives the bytes as they were sealed.
func (k *Key) openIndex(r Record) (opened []byte, index Index, err error) {
	if err := k.check(r); err != nil {
		return nil, Index{}, err
	}
	if opened, err = k.open("index", r.OrgID, r.KeyID, r.PhotoID, r.Index); err != nil {
		return nil, Index{}, err
	}
	if err := json.Unmarshal(opened, &index); err != nil {
		return nil, Index{}, fmt.Errorf("the opened fingerprint is not readable: %w", err)
	}
	return opened, index, nil
}

// OpenPhoto opens a photo's reference picture and key. The key is nil for a photo with no
// marked copies.
func (k *Key) OpenPhoto(r Record) (photoKey, picture []byte, err error) {
	_, photoKey, picture, err = k.openPhoto(r)
	return photoKey, picture, err
}

// openPhoto also gives the bytes as they were sealed.
func (k *Key) openPhoto(r Record) (opened, photoKey, picture []byte, err error) {
	if err := k.check(r); err != nil {
		return nil, nil, nil, err
	}
	if opened, err = k.open("photo", r.OrgID, r.KeyID, r.PhotoID, r.Photo); err != nil {
		return nil, nil, nil, err
	}
	switch {
	case len(opened) > 1+secretBytes && opened[0] == hasKey:
		// The id comes from the key, and anyone with the public key could seal another pair.
		if PhotoID(opened[1:1+secretBytes], r.OrgID) != r.PhotoID {
			return nil, nil, nil, ErrDoesNotOpen
		}
		return opened, opened[1 : 1+secretBytes], opened[1+secretBytes:], nil
	case len(opened) > 1 && opened[0] == noKey:
		return opened, nil, opened[1:], nil
	}
	return nil, nil, nil, errors.New("the opened picture is not in a form this lps knows")
}

// OpenCopy opens one copy's name, as POST /v1/traces takes it, with the photo's key.
func OpenCopy(photoKey []byte, r Record) (string, error) {
	sealed, err := base64.StdEncoding.DecodeString(r.Copy)
	if err != nil || len(photoKey) != secretBytes {
		return "", ErrDoesNotOpen
	}
	aead, err := copyCipher(photoKey, r.OrgID, r.CopyID)
	if err != nil {
		return "", err
	}
	name, err := aead.Open(nil, nil, sealed, copyAAD(r.OrgID, r.PhotoID, r.CopyID))
	// The copy id comes from the name, and labels are found by copy id.
	if err != nil || len(name) != secretBytes || CopyID(photoKey, name) != r.CopyID {
		return "", ErrDoesNotOpen
	}
	return hex.EncodeToString(name), nil
}

// AnswerChallenge answers the console's check that the organization holds the private key.
func (k *Key) AnswerChallenge(orgID, keyID, challenge string) (string, error) {
	if err := k.check(Record{KeyID: keyID}); err != nil {
		return "", err
	}
	answer, err := k.open("key-check", orgID, keyID, "none", challenge)
	return string(answer), err
}

func labelAAD(keyID, photoID, copyID string) []byte {
	return []byte(strings.Join([]string{labelContext, keyID, photoID, copyID}, "|"))
}

// SealLabel seals who a copy is for. A label stays on this computer.
func (k *Key) SealLabel(photoID, copyID, text string) (Label, error) {
	if text == "" {
		return Label{}, errors.New("a label cannot be empty")
	}
	l := Label{Version: Version, PhotoID: photoID, CopyID: copyID, KeyID: k.ID(), Suite: Suite}
	envelope, err := k.hpkeSeal([]byte(labelContext), labelAAD(l.KeyID, photoID, copyID), []byte(text))
	l.Label = base64.StdEncoding.EncodeToString(envelope)
	return l, err
}

// OpenLabel opens a label sealed by SealLabel.
func (k *Key) OpenLabel(l Label) (string, error) {
	if err := k.check(Record{KeyID: l.KeyID, Suite: l.Suite}); err != nil {
		return "", err
	}
	envelope, err := base64.StdEncoding.DecodeString(l.Label)
	if err != nil {
		return "", ErrDoesNotOpen
	}
	text, err := k.hpkeOpen([]byte(labelContext), labelAAD(l.KeyID, l.PhotoID, l.CopyID), envelope)
	return string(text), err
}

func detailsAAD(keyID, photoID, copyID string) []byte {
	return []byte(strings.Join([]string{detailsContext, keyID, photoID, copyID}, "|"))
}

// SealDetails seals d into the label l, bound to the same key, photo and copy.
func (k *Key) SealDetails(l Label, d Details) (Label, error) {
	data, err := json.Marshal(d)
	if err != nil {
		return Label{}, err
	}
	return k.sealDetails(l, data)
}

func (k *Key) sealDetails(l Label, data []byte) (Label, error) {
	envelope, err := k.hpkeSeal([]byte(detailsContext), detailsAAD(l.KeyID, l.PhotoID, l.CopyID), data)
	l.Version, l.Details = detailedVersion, base64.StdEncoding.EncodeToString(envelope)
	return l, err
}

// OpenDetails opens what SealDetails sealed, and gives nil for a label that holds none.
func (k *Key) OpenDetails(l Label) (*Details, error) {
	if (l.Version == detailedVersion) != (l.Details != "") {
		return nil, ErrDamaged
	}
	if l.Details == "" {
		return nil, nil
	}
	data, err := k.openDetails(l)
	if err != nil {
		return nil, err
	}
	var d Details
	if err := json.Unmarshal(data, &d); err != nil {
		return nil, fmt.Errorf("the opened details are not readable: %w", err)
	}
	return &d, nil
}

// openDetails gives the bytes as they were sealed.
func (k *Key) openDetails(l Label) ([]byte, error) {
	if err := k.check(Record{KeyID: l.KeyID, Suite: l.Suite}); err != nil {
		return nil, err
	}
	envelope, err := base64.StdEncoding.DecodeString(l.Details)
	if err != nil {
		return nil, ErrDoesNotOpen
	}
	return k.hpkeOpen([]byte(detailsContext), detailsAAD(l.KeyID, l.PhotoID, l.CopyID), envelope)
}

// OpenTrace gives back the trace record of one copy from the photo's sealed part and the
// copy's, which for a first copy are the same record.
func (k *Key) OpenTrace(photo, copied Record) (Trace, error) {
	if photo.OrgID != copied.OrgID || photo.PhotoID != copied.PhotoID {
		return Trace{}, errors.New("the copy and the photo are not one record")
	}
	if copied.Copy == "" {
		return Trace{}, errors.New("the record has no copy")
	}
	index, err := k.OpenIndex(photo)
	if err != nil {
		return Trace{}, err
	}
	photoKey, picture, err := k.OpenPhoto(photo)
	if err != nil {
		return Trace{}, err
	}
	name, err := OpenCopy(photoKey, copied)
	if err != nil {
		return Trace{}, err
	}
	return Trace{Version, copied.PhotoID, base64.StdEncoding.EncodeToString(photoKey), name,
		base64.StdEncoding.EncodeToString(picture), index.FingerprintModel, index.Fingerprint}, nil
}
