// Package records holds the key file and the sealed format of trace records, the format the
// Sign API publishes (https://sign.lensproof.app/openapi.yaml, SealedRecord) and the
// published sealed-records.mjs script reads: HPKE with ML-KEM-1024, HKDF-SHA384 and
// AES-256-GCM.
package records

import (
	"bytes"
	"crypto/hpke"
	"crypto/mlkem"
	"crypto/sha256"
	"crypto/sha3"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
)

// ErrKeyFileShared means users other than the owner can use the key file.
var ErrKeyFileShared = errors.New("other users on this computer can read or change the key file; run: chmod 600")

var errNotAKey = errors.New("not an ML-KEM-1024 private key in PEM form, as lps or sealed-records.mjs writes it")

// An ML-KEM key has one DER form for each way of holding it, all of fixed length, so each is
// a fixed prefix. x509 does not read or write ML-KEM keys.
var (
	// PKCS #8 with the 64-byte seed, which lps and Node write.
	seedPrefix = []byte{0x30, 0x54, 0x02, 0x01, 0x00, 0x30, 0x0b, 0x06, 0x09, 0x60, 0x86, 0x48, 0x01, 0x65, 0x03, 0x04, 0x04, 0x03, 0x04, 0x42, 0x80, 0x40}
	// PKCS #8 with the seed and the 3168-byte expanded key, which OpenSSL writes.
	bothPrefix     = []byte{0x30, 0x82, 0x0c, 0xbe, 0x02, 0x01, 0x00, 0x30, 0x0b, 0x06, 0x09, 0x60, 0x86, 0x48, 0x01, 0x65, 0x03, 0x04, 0x04, 0x03, 0x04, 0x82, 0x0c, 0xaa, 0x30, 0x82, 0x0c, 0xa6, 0x04, 0x40}
	expandedHeader = []byte{0x04, 0x82, 0x0c, 0x60}
	// SubjectPublicKeyInfo, before the 1568-byte encapsulation key.
	publicPrefix = []byte{0x30, 0x82, 0x06, 0x32, 0x30, 0x0b, 0x06, 0x09, 0x60, 0x86, 0x48, 0x01, 0x65, 0x03, 0x04, 0x04, 0x03, 0x03, 0x82, 0x06, 0x21, 0x00}
)

const (
	seedBytes     = mlkem.SeedSize
	expandedBytes = 3168
	// maxKeyFile is well above the largest key file, about 4.5 KB.
	maxKeyFile = 16 << 10
)

// Key is an organization's records key. Its private half never leaves the computer.
type Key struct {
	dk *mlkem.DecapsulationKey1024
}

// NewKey makes a key.
func NewKey() (*Key, error) {
	dk, err := mlkem.GenerateKey1024()
	if err != nil {
		return nil, err
	}
	return &Key{dk}, nil
}

func keyFromSeed(seed []byte) (*Key, error) {
	dk, err := mlkem.NewDecapsulationKey1024(seed)
	if err != nil {
		return nil, errNotAKey
	}
	return &Key{dk}, nil
}

// ParsePrivateKey reads a PEM private key that holds a seed, or a seed with its expanded key.
func ParsePrivateKey(data []byte) (*Key, error) {
	block, rest := pem.Decode(data)
	if block == nil || block.Type != "PRIVATE KEY" || len(block.Headers) != 0 || len(bytes.TrimSpace(rest)) != 0 {
		return nil, errNotAKey
	}
	der := block.Bytes
	if seed, ok := bytes.CutPrefix(der, seedPrefix); ok && len(seed) == seedBytes {
		return keyFromSeed(seed)
	}
	body, ok := bytes.CutPrefix(der, bothPrefix)
	if !ok || len(body) != seedBytes+len(expandedHeader)+expandedBytes {
		return nil, errNotAKey
	}
	seed := body[:seedBytes]
	expanded, ok := bytes.CutPrefix(body[seedBytes:], expandedHeader)
	if !ok {
		return nil, errNotAKey
	}
	k, err := keyFromSeed(seed)
	if err != nil {
		return nil, err
	}
	// The expanded key is dkPKE (1536 bytes), ek, H(ek) and z. crypto/mlkem gives no way to
	// recompute dkPKE, so it is not compared. lps never uses it: it decapsulates from the seed.
	ek := k.dk.EncapsulationKey().Bytes()
	hash := sha3.Sum256(ek)
	if !bytes.Equal(expanded[1536:], bytes.Join([][]byte{ek, hash[:], seed[32:]}, nil)) {
		return nil, errors.New("the key file's seed and expanded key do not agree")
	}
	return k, nil
}

// openRegular opens a file, refusing a folder or a pipe.
func openRegular(path string) (*os.File, error) {
	// O_NONBLOCK, so a path that is a pipe is refused instead of waited on.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("%s is not a file", path)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// LoadKey reads the key file at path. It refuses a file that other users can read or change,
// judged by the file a symlink leads to.
func LoadKey(path string) (*Key, error) {
	f, err := openRegular(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s: %w", path, ErrKeyFileShared)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxKeyFile+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxKeyFile {
		return nil, fmt.Errorf("%s: %w", path, errNotAKey)
	}
	k, err := ParsePrivateKey(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return k, nil
}

// PrivatePEM is the key file's content, byte for byte what sealed-records.mjs writes.
func (k *Key) PrivatePEM() []byte {
	der := append(bytes.Clone(seedPrefix), k.dk.Bytes()...)
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
}

func (k *Key) publicDER() []byte {
	return append(bytes.Clone(publicPrefix), k.dk.EncapsulationKey().Bytes()...)
}

// PublicPEM is what goes into the developer console.
func (k *Key) PublicPEM() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: k.publicDER()})
}

// ID is the API's keyId: the first 16 hexadecimal digits of the SHA-256 of the public DER.
func (k *Key) ID() string {
	sum := sha256.Sum256(k.publicDER())
	return hex.EncodeToString(sum[:8])
}

func (k *Key) hpkeKey() (hpke.PrivateKey, error) { return hpke.NewMLKEMPrivateKey(k.dk) }

// WriteNew writes the key to a new file that only its owner can read. It never replaces a
// file or follows a symlink: the error is then fs.ErrExist.
func (k *Key) WriteNew(path string) error { return WriteNewFile(path, k.PrivatePEM()) }
