// Package secrets encrypts values that are stored at rest and hashes bearer
// tokens. The format and rules are in docs/05-security/secrets-management.md.
package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/coxess/forgecloud/internal/shared/secret"
)

// Envelope layout, in bytes:
//
//	version 1 | master key ID 4 | wrap nonce 12 | wrapped data key and tag 48 |
//	nonce 12 | ciphertext and tag
const (
	formatVersion = 1
	keySize       = 32
	nonceSize     = 12
	tagSize       = 16
	keyIDSize     = 4
	wrappedSize   = nonceSize + keySize + tagSize
	headerSize    = 1 + keyIDSize + wrappedSize + nonceSize
)

// ErrDecrypt is returned for every failure to open an envelope. It carries no
// detail about which part failed.
var ErrDecrypt = errors.New("secrets: cannot decrypt value")

// AAD binds a ciphertext to its place as "table:column:row identifier".
// The parts of a composite row identifier are joined with "/".
func AAD(table, column string, rowID ...string) []byte {
	return []byte(table + ":" + column + ":" + strings.Join(rowID, "/"))
}

// KeyWrapper protects data keys with a master key. A key management service can
// implement it later.
type KeyWrapper interface {
	// WrapKey encrypts dataKey with the current master key and returns the ID of
	// that key. The result is the nonce followed by the ciphertext and tag.
	WrapKey(dataKey, aad []byte) (keyID uint32, wrapped []byte, err error)
	// UnwrapKey reverses WrapKey with the master key keyID.
	UnwrapKey(keyID uint32, wrapped, aad []byte) ([]byte, error)
}

// Keyring holds the master keys read from the key file.
type Keyring struct {
	current uint32
	keys    map[uint32]cipher.AEAD
}

var _ KeyWrapper = (*Keyring)(nil)

// ParseKeyring reads the content of the master key file. A file holding one
// base64 line is a single key with ID 1. Otherwise every line has the form
// "<id>:<base64>" and the key with the highest ID is current. Blank lines and
// lines starting with # are ignored. Errors never contain key material.
func ParseKeyring(file secret.String) (*Keyring, error) {
	var lines []string
	for line := range strings.SplitSeq(file.Expose(), "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		return nil, errors.New("master key file holds no key")
	}
	ring := &Keyring{keys: make(map[uint32]cipher.AEAD, len(lines))}
	for i, line := range lines {
		idText, encoded, found := strings.Cut(line, ":")
		if !found {
			if len(lines) != 1 {
				return nil, fmt.Errorf("master key line %d: expected <id>:<base64>", i+1)
			}
			idText, encoded = "1", line
		}
		id, err := strconv.ParseUint(strings.TrimSpace(idText), 10, 32)
		if err != nil || id == 0 {
			return nil, fmt.Errorf("master key line %d: the ID must be a positive number", i+1)
		}
		key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
		if err != nil || len(key) != keySize {
			return nil, fmt.Errorf("master key line %d: expected %d random bytes in base64", i+1, keySize)
		}
		if _, ok := ring.keys[uint32(id)]; ok {
			return nil, fmt.Errorf("master key line %d: duplicate ID %d", i+1, id)
		}
		aead, err := newAEAD(key)
		clear(key)
		if err != nil {
			return nil, err
		}
		ring.keys[uint32(id)] = aead
		ring.current = max(ring.current, uint32(id))
	}
	return ring, nil
}

// CurrentKeyID is the ID of the key used for new values.
func (k *Keyring) CurrentKeyID() uint32 { return k.current }

// WrapKey implements KeyWrapper.
func (k *Keyring) WrapKey(dataKey, aad []byte) (uint32, []byte, error) {
	nonce := randomBytes(nonceSize)
	return k.current, k.keys[k.current].Seal(nonce, nonce, dataKey, aad), nil
}

// UnwrapKey implements KeyWrapper.
func (k *Keyring) UnwrapKey(keyID uint32, wrapped, aad []byte) ([]byte, error) {
	aead, ok := k.keys[keyID]
	if !ok || len(wrapped) != wrappedSize {
		return nil, ErrDecrypt
	}
	key, err := aead.Open(nil, wrapped[:nonceSize], wrapped[nonceSize:], aad)
	if err != nil {
		return nil, ErrDecrypt
	}
	return key, nil
}

// Box seals and opens envelopes. Each value has its own random data key.
type Box struct{ keys KeyWrapper }

// NewBox returns a Box using keys.
func NewBox(keys KeyWrapper) *Box { return &Box{keys: keys} }

// Seal encrypts plaintext so that it can only be opened with the same aad.
func (b *Box) Seal(plaintext, aad []byte) ([]byte, error) {
	dataKey := randomBytes(keySize)
	defer clear(dataKey)
	keyID, wrapped, err := b.keys.WrapKey(dataKey, aad)
	if err != nil {
		return nil, fmt.Errorf("wrap data key: %w", err)
	}
	if len(wrapped) != wrappedSize {
		return nil, errors.New("wrapped data key has an unexpected size")
	}
	aead, err := newAEAD(dataKey)
	if err != nil {
		return nil, err
	}
	nonce := randomBytes(nonceSize)
	out := make([]byte, 0, headerSize+len(plaintext)+tagSize)
	out = append(out, formatVersion)
	out = binary.BigEndian.AppendUint32(out, keyID)
	out = append(out, wrapped...)
	out = append(out, nonce...)
	return aead.Seal(out, nonce, plaintext, aad), nil
}

// Open decrypts an envelope sealed with the same aad.
func (b *Box) Open(envelope, aad []byte) ([]byte, error) {
	dataKey, err := b.dataKey(envelope, aad)
	if err != nil {
		return nil, err
	}
	defer clear(dataKey)
	aead, err := newAEAD(dataKey)
	if err != nil {
		return nil, ErrDecrypt
	}
	nonce := envelope[headerSize-nonceSize : headerSize]
	plaintext, err := aead.Open(nil, nonce, envelope[headerSize:], aad)
	if err != nil {
		return nil, ErrDecrypt
	}
	return plaintext, nil
}

// Rewrap wraps the data key of an envelope with the current master key. The
// value itself is not re-encrypted. It is used for master key rotation.
func (b *Box) Rewrap(envelope, aad []byte) ([]byte, error) {
	dataKey, err := b.dataKey(envelope, aad)
	if err != nil {
		return nil, err
	}
	defer clear(dataKey)
	keyID, wrapped, err := b.keys.WrapKey(dataKey, aad)
	if err != nil {
		return nil, fmt.Errorf("wrap data key: %w", err)
	}
	out := make([]byte, 0, len(envelope))
	out = append(out, formatVersion)
	out = binary.BigEndian.AppendUint32(out, keyID)
	out = append(out, wrapped...)
	return append(out, envelope[1+keyIDSize+wrappedSize:]...), nil
}

// KeyID returns the ID of the master key that wraps an envelope.
func KeyID(envelope []byte) (uint32, error) {
	if len(envelope) < headerSize+tagSize || envelope[0] != formatVersion {
		return 0, ErrDecrypt
	}
	return binary.BigEndian.Uint32(envelope[1:]), nil
}

func (b *Box) dataKey(envelope, aad []byte) ([]byte, error) {
	keyID, err := KeyID(envelope)
	if err != nil {
		return nil, err
	}
	return b.keys.UnwrapKey(keyID, envelope[1+keyIDSize:1+keyIDSize+wrappedSize], aad)
}

func newAEAD(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// randomBytes returns n bytes from the system source. rand.Read never fails.
func randomBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}
