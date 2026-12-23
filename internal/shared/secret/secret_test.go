package secret

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

func TestStringNeverLeaks(t *testing.T) {
	const canary = "canary-3f9a1c"
	s := New(canary)

	var logged bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logged, nil))
	log.Info("value", "secret", s, "nested", struct{ S String }{s})

	encoded, err := json.Marshal(map[string]any{"s": s})
	if err != nil {
		t.Fatal(err)
	}
	outputs := []string{
		fmt.Sprint(s), fmt.Sprintf("%v %+v %#v %s %q", s, s, s, s, s),
		fmt.Sprintf("%+v %#v", struct{ S String }{s}, struct{ S String }{s}),
		string(encoded), logged.String(),
	}
	for _, out := range outputs {
		if strings.Contains(out, canary) {
			t.Errorf("secret leaked: %s", out)
		}
	}
	if s.Expose() != canary {
		t.Errorf("Expose() = %q", s.Expose())
	}
}
