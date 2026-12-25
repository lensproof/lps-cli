package records

// The records key file is the only thing that can open a user's trace records.
//
// Ways the key file can fail a user:
//   - A key made by lps does not open in sealed-records.mjs or the console, or one made there
//     does not open in lps.
//   - lps writes over a key that already exists, and every record sealed to it is lost.
//   - lps uses a key file that other users on the computer can read.
//   - A damaged or wrong file is taken as a key, and records are sealed to nothing anyone holds.
//   - An error message prints part of the private key.

import (
	"bytes"
	"crypto/sha3"
	"crypto/sha512"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// syntheticSeed is a test key derived at run time, so that no private key file is committed.
// testdata/sealed-by-backend.json holds only ciphertext sealed to its public half.
func syntheticSeed() []byte {
	s := sha512.Sum512([]byte("lps synthetic test key, never used for real records"))
	return s[:]
}

func syntheticKey(t testing.TB) *Key {
	t.Helper()
	k, err := keyFromSeed(syntheticSeed())
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func newKey(t testing.TB) *Key {
	t.Helper()
	k, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// bothForm is PKCS #8 with the seed and the expanded key, which OpenSSL writes by default.
// Only the parts of the expanded key that can be recomputed from the public half are real.
func bothForm(seed []byte, k *Key) []byte {
	ek := k.dk.EncapsulationKey().Bytes()
	hash := sha3.Sum256(ek)
	expanded := bytes.Join([][]byte{make([]byte, 1536), ek, hash[:], seed[32:]}, nil)
	der := append([]byte(nil), bothPrefix...)
	der = append(der, seed...)
	der = append(der, expandedHeader...)
	return append(der, expanded...)
}

func pemBlock(kind string, der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der})
}

func TestKeyRoundTripsThroughItsPEM(t *testing.T) {
	k := newKey(t)
	got, err := ParsePrivateKey(k.PrivatePEM())
	if err != nil {
		t.Fatal(err)
	}
	if got.ID() != k.ID() || !bytes.Equal(got.PrivatePEM(), k.PrivatePEM()) {
		t.Fatalf("parsed key differs: %s != %s", got.ID(), k.ID())
	}
	if len(k.ID()) != 16 {
		t.Fatalf("key id %q", k.ID())
	}
	if other := newKey(t); other.ID() == k.ID() {
		t.Fatal("two new keys have one id")
	}
}

func TestSeedWithExpandedKeyIsAcceptedOnlyWhenTheyAgree(t *testing.T) {
	seed, k := syntheticSeed(), syntheticKey(t)
	der := bothForm(seed, k)
	got, err := ParsePrivateKey(pemBlock("PRIVATE KEY", der))
	if err != nil {
		t.Fatal(err)
	}
	if got.ID() != k.ID() {
		t.Fatalf("id %s, want %s", got.ID(), k.ID())
	}
	expandedAt := len(der) - 3168
	for name, at := range map[string]int{"public key": expandedAt + 1536, "public key hash": expandedAt + 3104, "rejection secret": len(der) - 1} {
		bad := bytes.Clone(der)
		bad[at] ^= 1
		if _, err := ParsePrivateKey(pemBlock("PRIVATE KEY", bad)); err == nil {
			t.Errorf("accepted an expanded key whose %s disagrees with the seed", name)
		}
	}
}

func TestOtherFilesAreNotKeys(t *testing.T) {
	k := newKey(t)
	good := k.PrivatePEM()
	block, _ := pem.Decode(good)
	otherAlgorithm := bytes.Clone(block.Bytes)
	otherAlgorithm[17] = 0x02 // the OID of ML-KEM-768
	for name, data := range map[string][]byte{
		"empty":             nil,
		"text":              []byte("hello"),
		"public key":        k.PublicPEM(),
		"other algorithm":   pemBlock("PRIVATE KEY", otherAlgorithm),
		"cut short":         pemBlock("PRIVATE KEY", block.Bytes[:len(block.Bytes)-1]),
		"extra byte":        pemBlock("PRIVATE KEY", append(bytes.Clone(block.Bytes), 0)),
		"two keys":          append(bytes.Clone(good), good...),
		"other block type":  pemBlock("ENCRYPTED PRIVATE KEY", block.Bytes),
		"encrypted headers": pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Headers: map[string]string{"Proc-Type": "4,ENCRYPTED"}, Bytes: block.Bytes}),
	} {
		_, err := ParsePrivateKey(data)
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		secret := base64.StdEncoding.EncodeToString(block.Bytes[len(block.Bytes)-48:])
		if strings.Contains(err.Error(), secret[:12]) {
			t.Errorf("%s: the error holds key bytes: %v", name, err)
		}
	}
}

func TestKeyFileIsPrivateAndNeverReplaced(t *testing.T) {
	dir := t.TempDir()
	// A strict umask, set after TempDir, whose own folders it would break.
	old := syscall.Umask(0o277)
	defer syscall.Umask(old)
	path := filepath.Join(dir, "records-key.pem")
	k := newKey(t)
	if err := k.WriteNew(path); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, want 0600", info.Mode().Perm())
	}
	got, err := LoadKey(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID() != k.ID() {
		t.Fatal("another key came back")
	}
	if err := newKey(t).WriteNew(path); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("writing over a key: %v", err)
	}
	link := filepath.Join(dir, "dangling")
	if err := os.Symlink(filepath.Join(dir, "elsewhere"), link); err != nil {
		t.Fatal(err)
	}
	if err := newKey(t).WriteNew(link); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("writing through a symlink: %v", err)
	}
	if again, err := LoadKey(path); err != nil || again.ID() != k.ID() {
		t.Fatal("the first key changed")
	}
}

func TestKeyFileOthersCanReadIsRefused(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "key.pem")
	k := newKey(t)
	if err := os.WriteFile(path, k.PrivatePEM(), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.pem")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []os.FileMode{0o640, 0o604, 0o620, 0o602, 0o610} {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{path, link} {
			if _, err := LoadKey(p); !errors.Is(err, ErrKeyFileShared) {
				t.Errorf("mode %o through %s: %v", mode, filepath.Base(p), err)
			}
		}
	}
	for _, mode := range []os.FileMode{0o600, 0o400} {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadKey(link); err != nil {
			t.Errorf("mode %o: %v", mode, err)
		}
	}
}

func TestKeyPathThatIsNotASmallFileIsRefused(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skip("no fifo here:", err)
	}
	large := filepath.Join(dir, "large")
	if err := os.WriteFile(large, append(newKey(t).PrivatePEM(), bytes.Repeat([]byte("\n"), 1<<20)...), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{fifo, large, dir, filepath.Join(dir, "missing")} {
		if _, err := LoadKey(p); err == nil {
			t.Errorf("%s: accepted", filepath.Base(p))
		}
	}
}
