package secrets

import (
	"bytes"
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/coxess/forgecloud/internal/shared/secret"
)

func key(b byte) string {
	return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{b}, 32))
}

func ring(t *testing.T, file string) *Keyring {
	t.Helper()
	k, err := ParseKeyring(secret.New(file))
	if err != nil {
		t.Fatalf("parse keyring: %v", err)
	}
	return k
}

func TestSealOpen(t *testing.T) {
	box := NewBox(ring(t, key(1)))
	aad := AAD("application_env_vars", "value_enc", "app-1", "API_KEY")
	if got, want := string(aad), "application_env_vars:value_enc:app-1/API_KEY"; got != want {
		t.Fatalf("aad = %q, want %q", got, want)
	}
	for _, plain := range []string{"", "x", "canary-7f3a9d-value", strings.Repeat("z", 70000)} {
		sealed, err := box.Seal([]byte(plain), aad)
		if err != nil {
			t.Fatal(err)
		}
		if len(sealed) != headerSize+len(plain)+tagSize {
			t.Fatalf("length %d for %d byte value", len(sealed), len(plain))
		}
		if len(plain) > 8 && bytes.Contains(sealed, []byte(plain)) {
			t.Fatal("plaintext is visible in the envelope")
		}
		opened, err := box.Open(sealed, aad)
		if err != nil {
			t.Fatal(err)
		}
		if string(opened) != plain {
			t.Fatal("round trip changed the value")
		}
	}
}

func TestSealUsesFreshKeys(t *testing.T) {
	box := NewBox(ring(t, key(1)))
	a, _ := box.Seal([]byte("same"), []byte("aad"))
	b, _ := box.Seal([]byte("same"), []byte("aad"))
	if bytes.Equal(a, b) {
		t.Fatal("two envelopes of one value are identical")
	}
}

func TestOpenRefuses(t *testing.T) {
	box := NewBox(ring(t, key(1)))
	aad := AAD("git_credentials", "token_enc", "row-1")
	sealed, err := box.Seal([]byte("secret value"), aad)
	if err != nil {
		t.Fatal(err)
	}
	for i := range sealed {
		tampered := bytes.Clone(sealed)
		tampered[i] ^= 0x01
		if _, err := box.Open(tampered, aad); !errors.Is(err, ErrDecrypt) {
			t.Fatalf("byte %d changed: err = %v", i, err)
		}
	}
	for name, c := range map[string]struct {
		envelope, aad []byte
	}{
		"another row":    {sealed, AAD("git_credentials", "token_enc", "row-2")},
		"another column": {sealed, AAD("git_credentials", "username", "row-1")},
		"truncated":      {sealed[:headerSize], aad},
		"empty":          {nil, aad},
	} {
		if _, err := box.Open(c.envelope, c.aad); !errors.Is(err, ErrDecrypt) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	other := NewBox(ring(t, key(2)))
	if _, err := other.Open(sealed, aad); !errors.Is(err, ErrDecrypt) {
		t.Errorf("another master key: err = %v", err)
	}
}

func TestRotation(t *testing.T) {
	aad := AAD("t", "c", "1")
	old := NewBox(ring(t, key(1)))
	sealed, _ := old.Seal([]byte("value"), aad)

	both := ring(t, "# rotated\n1:"+key(1)+"\n\n2:"+key(2))
	if both.CurrentKeyID() != 2 {
		t.Fatalf("current = %d", both.CurrentKeyID())
	}
	box := NewBox(both)
	if got, err := box.Open(sealed, aad); err != nil || string(got) != "value" {
		t.Fatalf("old value after adding a key: %q %v", got, err)
	}
	rewrapped, err := box.Rewrap(sealed, aad)
	if err != nil {
		t.Fatal(err)
	}
	if id, _ := KeyID(rewrapped); id != 2 {
		t.Fatalf("key ID after rewrap = %d", id)
	}
	// The value ciphertext is unchanged, only the data key is wrapped again.
	if !bytes.Equal(rewrapped[headerSize-nonceSize:], sealed[headerSize-nonceSize:]) {
		t.Fatal("rewrap changed the value ciphertext")
	}
	onlyNew := NewBox(ring(t, "2:"+key(2)))
	if got, err := onlyNew.Open(rewrapped, aad); err != nil || string(got) != "value" {
		t.Fatalf("after removing the old key: %q %v", got, err)
	}
	if _, err := onlyNew.Open(sealed, aad); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("envelope of a removed key: %v", err)
	}
}

func TestParseKeyringRejects(t *testing.T) {
	short := base64.StdEncoding.EncodeToString([]byte("short"))
	for name, file := range map[string]string{
		"empty":            "",
		"only comments":    "# nothing",
		"short key":        short,
		"not base64":       "!!!!",
		"zero ID":          "0:" + key(1),
		"text ID":          "a:" + key(1),
		"duplicate ID":     "1:" + key(1) + "\n1:" + key(2),
		"mixed line forms": key(1) + "\n2:" + key(2),
	} {
		_, err := ParseKeyring(secret.New(file))
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if strings.Contains(err.Error(), key(1)) || strings.Contains(err.Error(), short) {
			t.Errorf("%s: error reveals key material: %v", name, err)
		}
	}
}

func TestTokens(t *testing.T) {
	a, b := NewToken(EnrollmentTokenPrefix), NewToken(EnrollmentTokenPrefix)
	if a.Expose() == b.Expose() {
		t.Fatal("tokens repeat")
	}
	if len(a.Expose()) != len("fce_")+43 || !ValidToken(EnrollmentTokenPrefix, a.Expose()) {
		t.Fatalf("unexpected token form, length %d", len(a.Expose()))
	}
	for _, bad := range []string{"", "fce_", a.Expose()[1:], "fcb_" + a.Expose()[4:], a.Expose() + "x", "fce_" + strings.Repeat("!", 43)} {
		if ValidToken(EnrollmentTokenPrefix, bad) {
			t.Errorf("accepted %q", bad)
		}
	}
	if len(HashToken("x")) != 32 || bytes.Equal(HashToken("x"), HashToken("y")) {
		t.Fatal("unexpected hash")
	}
}
