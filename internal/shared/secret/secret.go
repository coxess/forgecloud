// Package secret holds values that must never be printed, logged or encoded.
package secret

import "log/slog"

const redacted = "[redacted]"

// String is a secret string. Every formatting and encoding path returns a
// placeholder. Call Expose at the single point where the value is needed.
type String struct{ value string }

// New wraps value.
func New(value string) String { return String{value: value} }

// Expose returns the wrapped value.
func (s String) Expose() string { return s.value }

// IsZero reports whether the value is empty.
func (s String) IsZero() bool { return s.value == "" }

func (String) String() string               { return redacted }
func (String) GoString() string             { return redacted }
func (String) LogValue() slog.Value         { return slog.StringValue(redacted) }
func (String) MarshalText() ([]byte, error) { return []byte(redacted), nil }
