package discord

import (
	"bytes"
	"log/slog"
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
