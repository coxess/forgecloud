package identity

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	_ "embed" // for the common password list
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"

	"github.com/coxess/forgecloud/internal/shared/secret"
)

// Password length limits, in characters. There are no composition rules.
const (
	MinPasswordLength = 12
	MaxPasswordLength = 128
)

// Params are the Argon2id parameters stored in every hash.
type Params struct {
	Memory  uint32 // KiB
	Time    uint32
	Threads uint8
}

// DefaultParams follow the OWASP password storage recommendation of 19 MiB,
// two passes and one thread.
var DefaultParams = Params{Memory: 19 * 1024, Time: 2, Threads: 1}

const (
	saltLength = 16
	keyLength  = 32
	// Upper bounds on stored parameters, so that a damaged row cannot exhaust
	// memory or time.
	maxMemory = 1 << 20
	maxTime   = 16
)

var errMalformedHash = errors.New("stored password hash is malformed")

// Hasher hashes passwords with Argon2id and limits concurrent work to protect
// memory.
type Hasher struct {
	params Params
	slots  chan struct{}
}

// NewHasher returns a Hasher running at most concurrency hashes at once.
func NewHasher(params Params, concurrency int) *Hasher {
	return &Hasher{params: params, slots: make(chan struct{}, max(concurrency, 1))}
}

// Hash returns the PHC string form of a new hash of password.
func (h *Hasher) Hash(ctx context.Context, password secret.String) (string, error) {
	salt := make([]byte, saltLength)
	_, _ = rand.Read(salt)
	key, err := h.derive(ctx, password, salt, h.params, keyLength)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version,
		h.params.Memory, h.params.Time, h.params.Threads,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key)), nil
}

// Verify checks password against a stored hash. outdated is true when the hash
// was made with other parameters than the current ones.
func (h *Hasher) Verify(ctx context.Context, password secret.String, encoded string) (ok, outdated bool, err error) {
	params, salt, want, err := parseHash(encoded)
	if err != nil {
		return false, false, err
	}
	got, err := h.derive(ctx, password, salt, params, len(want))
	if err != nil {
		return false, false, err
	}
	ok = subtle.ConstantTimeCompare(got, want) == 1
	return ok, params != h.params || len(want) != keyLength, nil
}

func (h *Hasher) derive(ctx context.Context, password secret.String, salt []byte, p Params, length int) ([]byte, error) {
	select {
	case h.slots <- struct{}{}:
	case <-ctx.Done():
		return nil, fmt.Errorf("wait for password hashing: %w", ctx.Err())
	}
	defer func() { <-h.slots }()
	return argon2.IDKey([]byte(password.Expose()), salt, p.Time, p.Memory, p.Threads, uint32(length)), nil
}

func parseHash(encoded string) (Params, []byte, []byte, error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" {
		return Params{}, nil, nil, errMalformedHash
	}
	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return Params{}, nil, nil, errMalformedHash
	}
	var p Params
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &p.Memory, &p.Time, &p.Threads); err != nil ||
		p.Memory == 0 || p.Memory > maxMemory || p.Time == 0 || p.Time > maxTime || p.Threads == 0 {
		return Params{}, nil, nil, errMalformedHash
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil || len(salt) == 0 {
		return Params{}, nil, nil, errMalformedHash
	}
	key, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(key) < 16 || len(key) > 64 {
		return Params{}, nil, nil, errMalformedHash
	}
	return p, salt, key, nil
}

//go:embed passwords/common.txt
var commonList string

var commonPasswords = sync.OnceValue(func() map[string]struct{} {
	set := make(map[string]struct{})
	for line := range strings.Lines(commonList) {
		line = strings.TrimSuffix(line, "\n")
		if line != "" && !strings.HasPrefix(line, "# ") {
			set[line] = struct{}{}
		}
	}
	return set
})

// passwordProblem returns why a new password is refused, or an empty code.
func passwordProblem(password secret.String) (code, message string) {
	switch n := utf8.RuneCountInString(password.Expose()); {
	case n < MinPasswordLength:
		return "too_short", fmt.Sprintf("Use at least %d characters.", MinPasswordLength)
	case n > MaxPasswordLength:
		return "too_long", fmt.Sprintf("Use at most %d characters.", MaxPasswordLength)
	}
	if _, common := commonPasswords()[strings.ToLower(password.Expose())]; common {
		return "too_common", "This password is widely used. Choose another one."
	}
	return "", ""
}
