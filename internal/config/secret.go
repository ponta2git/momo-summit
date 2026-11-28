package config

import "log/slog"

const redactedValue = "[REDACTED]"

// Secret wraps sensitive string values so accidental formatting or logging
// never exposes their contents.
type Secret struct {
	value string
}

// NewSecret returns a Secret holding value.
func NewSecret(value string) Secret {
	return Secret{value: value}
}

// Value returns the raw secret string. Callers must restrict this to the
// narrowest adapter boundary that requires credentials.
func (s Secret) Value() string {
	return s.value
}

// IsEmpty reports whether the wrapped secret has no non-empty value.
func (s Secret) IsEmpty() bool {
	return s.value == ""
}

// String implements fmt.Stringer without leaking the secret.
func (s Secret) String() string {
	return redactedValue
}

// GoString implements fmt.GoStringer without leaking the secret.
func (s Secret) GoString() string {
	return redactedValue
}

// LogValue implements slog.LogValuer without leaking the secret.
func (s Secret) LogValue() slog.Value {
	return slog.StringValue(redactedValue)
}
