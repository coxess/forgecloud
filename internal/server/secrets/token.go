package secrets

import (
	"crypto/sha256"
	"encoding/base64"
	"strings"

	"github.com/coxess/forgecloud/internal/shared/secret"
)

// Token prefixes make a leaked value recognisable and keep one kind of token
// from being accepted as another.
const (
	EnrollmentTokenPrefix = "fce_"
	BootstrapTokenPrefix  = "fcb_"
	SessionTokenPrefix    = ""
)

const tokenBytes = 32

// NewToken returns prefix followed by 32 random bytes in unpadded base64url.
func NewToken(prefix string) secret.String {
	return secret.New(prefix + base64.RawURLEncoding.EncodeToString(randomBytes(tokenBytes)))
}

// ValidToken reports whether token has the form produced by NewToken(prefix).
// It rejects obviously wrong input before any database lookup.
func ValidToken(prefix, token string) bool {
	body, ok := strings.CutPrefix(token, prefix)
	if !ok || len(body) != base64.RawURLEncoding.EncodedLen(tokenBytes) {
		return false
	}
	_, err := base64.RawURLEncoding.DecodeString(body)
	return err == nil
}

// HashToken is the SHA-256 of the whole token string. Only the hash is stored.
// Tokens are random and long, so a slow hash adds nothing.
func HashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}
