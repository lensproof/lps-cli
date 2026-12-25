package records

// A sealed record is what traces a copy years later.
//
// Ways sealing can fail a user:
//   - A record sealed by the backend does not open in lps, or one sealed by lps does not open
//     in sealed-records.mjs, and a leak cannot be traced.
//   - A record opens with another organization, photo, copy or key, so a record can be moved.
//   - A changed byte still opens.
//   - The fingerprint is rewritten on the way, so the server compares something else.
//   - A trace record with a missing or short part is sealed anyway, and the loss shows only
//     when the leak happens.
//   - A later copy of a photo carries the picture again, or two seals share a nonce.

import (
	"bytes"
	"crypto/hpke"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
)

const org = "org_01TEST"

var picture = []byte("\xff\xd8\xff\xe0synthetic reference picture\xff\xd9")

func newTrace(t testing.TB) Trace {
	t.Helper()
	random := make([]byte, 64)
	rand.Read(random)
	return Trace{
		Version:          1,
		PhotoID:          "ignored-the-sealed-id-comes-from-the-key",
		Key:              base64.StdEncoding.EncodeToString(random[:32]),
		Name:             hex.EncodeToString(random[32:]),
		Picture:          base64.StdEncoding.EncodeToString(picture),
		FingerprintModel: "sscd-1",
		Fingerprint:      json.RawMessage(`[0.0625,0,-1.5e-7]`),
	}
}

func seal(t testing.TB, k *Key, tr Trace, first bool) Record {
	t.Helper()
	r, err := k.Seal(org, tr, first)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func unb64(t testing.TB, s string) []byte {
	t.Helper()
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// checkOpens opens every part of r and compares it with the trace record it came from.
func checkOpens(t testing.TB, k *Key, r Record, tr Trace) {
	t.Helper()
	index, err := k.OpenIndex(r)
	if err != nil {
		t.Fatal(err)
	}
	if index.FingerprintModel != tr.FingerprintModel || string(index.Fingerprint) != string(tr.Fingerprint) {
		t.Fatalf("index %s %s", index.FingerprintModel, index.Fingerprint)
	}
	photoKey, pic, err := k.OpenPhoto(r)
	if err != nil {
		t.Fatal(err)
	}
	if base64.StdEncoding.EncodeToString(photoKey) != tr.Key || base64.StdEncoding.EncodeToString(pic) != tr.Picture {
		t.Fatal("another photo key or picture came back")
	}
	name, err := OpenCopy(photoKey, r)
	if err != nil {
		t.Fatal(err)
	}
	if name != tr.Name {
		t.Fatal("another copy name came back")
	}
	if r.PhotoID != PhotoID(photoKey, r.OrgID) || r.CopyID != CopyID(photoKey, unhex(t, name)) {
		t.Fatal("the ids do not come from the photo key")
	}
}

func unhex(t testing.TB, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestPublishedHPKEVector(t *testing.T) {
	var v map[string]any
	data, err := os.ReadFile("testdata/hpke-mlkem1024-vector.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatal(err)
	}
	if v["mode"] != 0.0 || v["kem_id"] != 66.0 || v["kdf_id"] != 2.0 || v["aead_id"] != 2.0 {
		t.Fatal("the vector is for another suite")
	}
	field := func(name string) []byte { return unhex(t, v[name].(string)) }
	k, err := keyFromSeed(field("skRm"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(k.dk.EncapsulationKey().Bytes(), field("pkRm")) {
		t.Fatal("public key differs from the vector")
	}
	envelope := append(field("enc"), field("ct")...)
	got, err := k.hpkeOpen(field("info"), field("aad"), envelope)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, field("pt")) {
		t.Fatal("plaintext differs from the vector")
	}
	// Sealing uses fresh randomness, so it is checked by opening what it makes.
	sealed, err := k.hpkeSeal(field("info"), field("aad"), field("pt"))
	if err != nil {
		t.Fatal(err)
	}
	if len(sealed) != len(envelope) {
		t.Fatalf("envelope of %d bytes, want %d", len(sealed), len(envelope))
	}
	r, err := hpke.NewRecipient(sealed[:1568], mustHPKE(t, k), hpke.HKDFSHA384(), hpke.AES256GCM(), field("info"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := r.Open(field("aad"), sealed[1568:]); err != nil || !bytes.Equal(got, field("pt")) {
		t.Fatal("a fresh seal does not open:", err)
	}
}

func mustHPKE(t testing.TB, k *Key) hpke.PrivateKey {
	t.Helper()
	p, err := hpke.NewMLKEMPrivateKey(k.dk)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

type backendFixture struct {
	OrgID, KeyID                     string
	PrivatePEMSHA256, PublicPEM      string
	Trace                            Trace
	First, Later                     Record
	Unmarked                         Record
	Challenge, ChallengeAnswerSHA256 string
}

// The fixture was made by the backend's seal.mjs, so it holds the Go code to the backend's
// bytes on a machine that has neither Node nor the backend.
func TestOpensWhatTheBackendSealed(t *testing.T) {
	data, err := os.ReadFile("testdata/sealed-by-backend.json")
	if err != nil {
		t.Fatal(err)
	}
	var f backendFixture
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	// The fixture file is indented; what was sealed is not.
	var compact bytes.Buffer
	if err := json.Compact(&compact, f.Trace.Fingerprint); err != nil {
		t.Fatal(err)
	}
	f.Trace.Fingerprint = compact.Bytes()
	k := syntheticKey(t)
	if k.ID() != f.KeyID || string(k.PublicPEM()) != f.PublicPEM {
		t.Fatalf("key id or public PEM differs from Node's: %s, want %s", k.ID(), f.KeyID)
	}
	if sum := sha256.Sum256(k.PrivatePEM()); hex.EncodeToString(sum[:]) != f.PrivatePEMSHA256 {
		t.Fatal("private PEM differs from the one Node writes")
	}
	checkOpens(t, k, f.First, f.Trace)

	photoKey := unb64(t, f.Trace.Key)
	name, err := OpenCopy(photoKey, f.Later)
	if err != nil {
		t.Fatal(err)
	}
	if name == f.Trace.Name || CopyID(photoKey, unhex(t, name)) != f.Later.CopyID || f.Later.PhotoID != f.First.PhotoID {
		t.Fatal("the later copy is not a second copy of the same photo")
	}

	noKey, pic, err := k.OpenPhoto(f.Unmarked)
	if err != nil {
		t.Fatal(err)
	}
	if noKey != nil || base64.StdEncoding.EncodeToString(pic) != f.Trace.Picture {
		t.Fatal("a photo with no marked copies opened wrong")
	}

	answer, err := k.AnswerChallenge(f.OrgID, f.KeyID, f.Challenge)
	if err != nil {
		t.Fatal(err)
	}
	if sum := sha256.Sum256([]byte(answer)); hex.EncodeToString(sum[:]) != f.ChallengeAnswerSHA256 {
		t.Fatal("wrong answer to the key check")
	}
}

func TestSealAndOpen(t *testing.T) {
	k, tr := newKey(t), newTrace(t)
	first := seal(t, k, tr, true)
	if first.Version != 1 || first.OrgID != org || first.KeyID != k.ID() || first.Suite != Suite {
		t.Fatalf("%+v", first)
	}
	checkOpens(t, k, first, tr)
	again := seal(t, k, tr, true)
	if again.Index == first.Index || again.Photo == first.Photo || again.Copy == first.Copy {
		t.Fatal("two seals of one record are the same bytes")
	}
	if len(unb64(t, first.Copy)) != 60 {
		t.Fatalf("a sealed copy is %d bytes, want 60", len(unb64(t, first.Copy)))
	}

	later := seal(t, k, tr, false)
	out, err := json.Marshal(later)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	json.Unmarshal(out, &fields)
	if len(fields) != 5 {
		t.Fatalf("a later copy's record holds %s", out)
	}
	for _, name := range []string{"version", "orgId", "photoId", "copyId", "copy"} {
		if _, ok := fields[name]; !ok {
			t.Errorf("missing %s", name)
		}
	}
}

func TestNothingOpensOutOfItsPlace(t *testing.T) {
	k, tr := newKey(t), newTrace(t)
	r, other := seal(t, k, tr, true), seal(t, k, newTrace(t), true)
	photoKey := unb64(t, tr.Key)

	flip := func(s string, at int) string {
		b := unb64(t, s)
		if at < 0 {
			at += len(b)
		}
		b[at] ^= 1
		return base64.StdEncoding.EncodeToString(b)
	}
	opens := func(k *Key, photoKey []byte, r Record) (names []string) {
		if _, err := k.OpenIndex(r); err == nil {
			names = append(names, "index")
		}
		if _, _, err := k.OpenPhoto(r); err == nil {
			names = append(names, "photo")
		}
		if _, err := OpenCopy(photoKey, r); err == nil {
			names = append(names, "copy")
		}
		return names
	}
	refused := func(what, allowed string, got []string) {
		if strings.Join(got, ",") != allowed {
			t.Errorf("%s: opened %v, want [%s]", what, got, allowed)
		}
	}
	change := func(edit func(*Record)) Record { c := r; edit(&c); return c }

	refused("the record itself", "index,photo,copy", opens(k, photoKey, r))
	// A copy is sealed under the photo key, so the organization's key does not matter to it.
	refused("another organization key", "copy", opens(newKey(t), photoKey, r))
	refused("another photo key", "index,photo", opens(k, unb64(t, newTrace(t).Key), r))
	refused("another organization", "", opens(k, photoKey, change(func(c *Record) { c.OrgID = "org_02OTHER" })))
	refused("another photo", "", opens(k, photoKey, change(func(c *Record) { c.PhotoID = other.PhotoID })))
	refused("another copy", "index,photo", opens(k, photoKey, change(func(c *Record) { c.CopyID = other.CopyID })))
	refused("another key id", "copy", opens(k, photoKey, change(func(c *Record) { c.KeyID = strings.Repeat("0", 16) })))
	refused("another suite", "copy", opens(k, photoKey, change(func(c *Record) { c.Suite = "rot13" })))
	refused("kinds swapped", "copy", opens(k, photoKey, change(func(c *Record) { c.Index, c.Photo = c.Photo, c.Index })))
	for _, at := range []int{0, 1568, -1} {
		refused("changed index", "photo,copy", opens(k, photoKey, change(func(c *Record) { c.Index = flip(c.Index, at) })))
		refused("changed photo", "index,copy", opens(k, photoKey, change(func(c *Record) { c.Photo = flip(c.Photo, at) })))
	}
	for _, at := range []int{0, 12, -1} {
		refused("changed copy", "index,photo", opens(k, photoKey, change(func(c *Record) { c.Copy = flip(c.Copy, at) })))
	}
	for _, bad := range []string{"", "!!", "AAAA", base64.StdEncoding.EncodeToString(make([]byte, 1583))} {
		refused("short or broken", "", opens(k, photoKey, change(func(c *Record) { c.Index, c.Photo, c.Copy = bad, bad, bad })))
	}

	// The key id is inside the associated data too, not only compared before opening.
	moved := change(func(c *Record) { c.KeyID = "" })
	refused("no key id", "copy", opens(k, photoKey, moved))

	if _, err := newKey(t).OpenIndex(r); !errors.Is(err, ErrOtherKey) {
		t.Errorf("another key should say so: %v", err)
	}
}

func TestKeyCheckNamesTheWrongKey(t *testing.T) {
	k := newKey(t)
	if _, err := k.AnswerChallenge(org, newKey(t).ID(), "AAAA"); !errors.Is(err, ErrOtherKey) {
		t.Errorf("another key id should say so: %v", err)
	}
	if _, err := k.AnswerChallenge(org, k.ID(), "AAAA"); !errors.Is(err, ErrDoesNotOpen) {
		t.Errorf("a broken challenge: %v", err)
	}
}

func TestBrokenTraceRecordIsNotSealed(t *testing.T) {
	k := newKey(t)
	for name, edit := range map[string]func(*Trace){
		"another version":        func(tr *Trace) { tr.Version = 2 },
		"no key":                 func(tr *Trace) { tr.Key = "" },
		"short key":              func(tr *Trace) { tr.Key = base64.StdEncoding.EncodeToString(make([]byte, 31)) },
		"short name":             func(tr *Trace) { tr.Name = "abcd" },
		"name that is not hex":   func(tr *Trace) { tr.Name = strings.Repeat("z", 64) },
		"upper case name":        func(tr *Trace) { tr.Name = strings.Repeat("A", 64) },
		"no picture":             func(tr *Trace) { tr.Picture = "" },
		"picture not base64":     func(tr *Trace) { tr.Picture = "!!" },
		"no model":               func(tr *Trace) { tr.FingerprintModel = "" },
		"no fingerprint":         func(tr *Trace) { tr.Fingerprint = nil },
		"empty fingerprint":      func(tr *Trace) { tr.Fingerprint = json.RawMessage(`[]`) },
		"null in fingerprint":    func(tr *Trace) { tr.Fingerprint = json.RawMessage(`[0.1,null]`) },
		"number out of range":    func(tr *Trace) { tr.Fingerprint = json.RawMessage(`[1e999]`) },
		"fingerprint not a list": func(tr *Trace) { tr.Fingerprint = json.RawMessage(`"x"`) },
	} {
		tr := newTrace(t)
		edit(&tr)
		if _, err := k.Seal(org, tr, true); err == nil {
			t.Errorf("%s: sealed", name)
		}
	}
	for _, orgID := range []string{"", "a|b"} {
		if _, err := k.Seal(orgID, newTrace(t), true); err == nil {
			t.Errorf("organization %q: sealed", orgID)
		}
	}
}

func FuzzOpen(f *testing.F) {
	k := syntheticKey(f)
	tr := newTrace(f)
	r := seal(f, k, tr, true)
	f.Add(r.Index, r.Photo, r.Copy)
	f.Add("", "AAAA", "!!")
	photoKey := unb64(f, tr.Key)
	f.Fuzz(func(t *testing.T, index, photo, copied string) {
		c := r
		c.Index, c.Photo, c.Copy = index, photo, copied
		if _, err := k.OpenIndex(c); err == nil && !bytes.Equal(unb64(t, index), unb64(t, r.Index)) {
			t.Fatal("opened a changed index")
		}
		if _, _, err := k.OpenPhoto(c); err == nil && !bytes.Equal(unb64(t, photo), unb64(t, r.Photo)) {
			t.Fatal("opened a changed photo")
		}
		if _, err := OpenCopy(photoKey, c); err == nil && !bytes.Equal(unb64(t, copied), unb64(t, r.Copy)) {
			t.Fatal("opened a changed copy")
		}
	})
}

func FuzzParsePrivateKey(f *testing.F) {
	k := syntheticKey(f)
	f.Add(k.PrivatePEM())
	f.Add(pemBlock("PRIVATE KEY", bothForm(syntheticSeed(), k)))
	f.Fuzz(func(t *testing.T, data []byte) {
		if got, err := ParsePrivateKey(data); err == nil {
			if _, err := ParsePrivateKey(got.PrivatePEM()); err != nil {
				t.Fatal(err)
			}
		}
	})
}

// The key goes back to the API in a header, so a form that only the decoder forgives is refused.
func TestAPhotoKeyWithALineBreakIsNotKept(t *testing.T) {
	trace := newTrace(t)
	trace.Key = trace.Key[:8] + "\n" + trace.Key[8:]
	if err := trace.Check(); err == nil || !strings.Contains(err.Error(), "key") {
		t.Fatalf("check: %v", err)
	}
}
