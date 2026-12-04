package discord

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"
)

func TestSDKLoggerStripsSensitiveAttributes(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	base := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	sdkLog := NewSDKLogger(base)

	sdkLog.DebugContext(t.Context(), "ignored debug", slog.String("body", "SHOULD_NOT_APPEAR"))
	sdkLog.ErrorContext(
		t.Context(),
		"rest decode failed",
		slog.String("endpoint", "https://discord.com/api/v10/webhooks/123/SECRET_INTERACTION_TOKEN"),
		slog.String("body", "SECRET_BODY_PAYLOAD"),
		slog.String("err", "Post https://discord.com/SECRET_URL_TOKEN: timeout"),
		slog.Int("code", 429),
	)

	out := buf.String()
	for _, secret := range []string{"SECRET_INTERACTION_TOKEN", "SECRET_BODY_PAYLOAD", "SECRET_URL_TOKEN", "SHOULD_NOT_APPEAR"} {
		if strings.Contains(out, secret) {
			t.Errorf("SDK logger leaked %q in %s", secret, out)
		}
	}
	if !strings.Contains(out, `"code":429`) {
		t.Errorf("expected allowlisted attribute code=429 in %s", out)
	}
}

// TestSDKLoggerEmitsOnlyAllowedScalars proves a security invariant over
// seeded random records, with attributes given both on the record and
// through With. A record below Warn emits nothing. Any other record emits
// exactly its allowlisted scalar attributes. A secret given under another
// key, or nested in a group or arbitrary value under an allowed key, never
// appears.
func TestSDKLoggerEmitsOnlyAllowedScalars(t *testing.T) {
	t.Parallel()
	const canary = "CANARY_SDK_VALUE"
	levels := []slog.Level{slog.LevelDebug, slog.LevelInfo, slog.LevelWarn, slog.LevelError}

	rng := rand.New(rand.NewPCG(0x73646b, 0x6c6f67))
	for trial := range 500 {
		var withAttrs []any
		var recordAttrs []slog.Attr
		want := map[string]any{"msg": "sdk event", "component": "discord_sdk"}
		used := map[string]bool{"component": true}
		for range rng.IntN(8) {
			attr, kept, ok := randomSDKAttr(rng, canary)
			if used[attr.Key] {
				continue // Unique keys keep the expected output unambiguous.
			}
			used[attr.Key] = true
			if ok {
				want[attr.Key] = kept
			}
			if rng.IntN(2) == 0 {
				withAttrs = append(withAttrs, attr)
			} else {
				recordAttrs = append(recordAttrs, attr)
			}
		}
		level := levels[rng.IntN(len(levels))]

		var buf bytes.Buffer
		base := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
		NewSDKLogger(base).With(withAttrs...).LogAttrs(t.Context(), level, "sdk event", recordAttrs...)

		out := buf.String()
		if strings.Contains(out, canary) {
			t.Fatalf("trial %d: canary leaked: %s", trial, out)
		}
		if level < slog.LevelWarn {
			if out != "" {
				t.Fatalf("trial %d: %s record emitted %s", trial, level, out)
			}
			continue
		}
		var got map[string]any
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatalf("trial %d: output %q is not one JSON record: %v", trial, out, err)
		}
		delete(got, "time")
		delete(got, "level")
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("trial %d: emitted %v, want %v (with %v, record %v)", trial, got, want, withAttrs, recordAttrs)
		}
	}
}

// randomSDKAttr returns an attribute the SDK might log. When the filter must
// keep it, kept is its value as JSON decodes it and ok is true.
func randomSDKAttr(rng *rand.Rand, canary string) (attr slog.Attr, kept any, ok bool) {
	allowed := []string{"component", "shard_id", "op", "code", "status", "reconnect"}
	denied := []string{"err", "error", "body", "endpoint", "url", "token", "authorization", "request", "x"}
	key := allowed[rng.IntN(len(allowed))]
	switch rng.IntN(5) {
	case 0:
		n := rng.IntN(5000)
		return slog.Int(key, n), float64(n), true
	case 1:
		b := rng.IntN(2) == 0
		return slog.Bool(key, b), b, true
	case 2:
		return slog.Group(key, slog.String("token", canary)), nil, false
	case 3:
		return slog.Any(key, errors.New("dial "+canary)), nil, false
	default:
		return slog.String(denied[rng.IntN(len(denied))], canary), nil, false
	}
}
