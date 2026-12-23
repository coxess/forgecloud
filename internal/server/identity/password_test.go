package identity

import (
	"context"
	"errors"
	"testing"

	"github.com/coxess/forgecloud/internal/shared/secret"
)

func TestHasherWaitsForASlotUntilCancelled(t *testing.T) {
	h := NewHasher(Params{Memory: 64, Time: 1, Threads: 1}, 1)
	h.slots <- struct{}{} // another hash is running
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := h.Hash(ctx, secret.New("a long passphrase")); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	<-h.slots
	if _, err := h.Hash(t.Context(), secret.New("a long passphrase")); err != nil {
		t.Fatal(err)
	}
}

func TestCommonPasswordList(t *testing.T) {
	if n := len(commonPasswords()); n < 1000 {
		t.Fatalf("only %d entries", n)
	}
	for _, p := range []string{"password1234", "123456789012", "qwertyuiop12"} {
		if code, _ := passwordProblem(secret.New(p)); code != "too_common" {
			t.Errorf("%s: %q", p, code)
		}
	}
	for p := range commonPasswords() {
		if len([]rune(p)) < MinPasswordLength {
			t.Fatalf("entry %q is shorter than the minimum", p)
		}
	}
}
