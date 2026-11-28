package discord

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	disgodiscord "github.com/disgoorg/disgo/discord"
	"github.com/gorilla/websocket"
)

func TestAllowedMentionsJSONSerializationAndRosterGuard(t *testing.T) {
	t.Parallel()

	allowlist := map[string]struct{}{
		"323456789012345678": {},
		"423456789012345678": {},
	}

	amNone, err := buildAllowedMentions(MentionNone(), allowlist)
	if err != nil {
		t.Fatalf("buildAllowedMentions(None): %v", err)
	}
	b, err := json.Marshal(amNone)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	got := string(b)
	if !strings.Contains(got, `"parse":[]`) {
		t.Errorf("expected explicit empty parse array in JSON, got %s", got)
	}
	if !strings.Contains(got, `"roles":[]`) || !strings.Contains(got, `"users":[]`) {
		t.Errorf("expected explicit empty roles/users arrays in JSON, got %s", got)
	}

	amUser, err := buildAllowedMentions(MentionUsers("323456789012345678"), allowlist)
	if err != nil {
		t.Fatalf("buildAllowedMentions(User): %v", err)
	}
	b, err = json.Marshal(amUser)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	if !strings.Contains(string(b), `"parse":[]`) || !strings.Contains(string(b), `"323456789012345678"`) {
		t.Errorf("unexpected allowed_mentions JSON: %s", string(b))
	}

	if _, err := buildAllowedMentions(MentionUsers("999999999999999999"), allowlist); err == nil {
		t.Error("expected error for user outside roster allowlist")
	}
}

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

	var interBuf bytes.Buffer
	interLog := slog.New(slog.NewJSONHandler(&interBuf, nil))
	in := Interaction{
		ID:          "999",
		Kind:        InteractionKindComponent,
		CommandName: "ask",
		token:       "CANARY_INTERACTION_SECRET_TOKEN",
	}
	interLog.InfoContext(t.Context(), "interaction received", slog.Any("interaction", in))
	if strings.Contains(interBuf.String(), "CANARY_INTERACTION_SECRET_TOKEN") {
		t.Errorf("Interaction.LogValue leaked token: %s", interBuf.String())
	}
}

func TestIsFatalGatewayClose(t *testing.T) {
	t.Parallel()

	if _, fatal := IsFatalGatewayClose(disgodiscord.ErrGatewayAlreadyConnected); fatal {
		t.Error("ErrGatewayAlreadyConnected must not be treated as fatal")
	}
	if code, fatal := IsFatalGatewayClose(&websocket.CloseError{Code: 4004}); !fatal || code != 4004 {
		t.Errorf("4004 expected fatal, got code=%d fatal=%v", code, fatal)
	}
	if code, fatal := IsFatalGatewayClose(&websocket.CloseError{Code: 4014}); !fatal || code != 4014 {
		t.Errorf("4014 expected fatal, got code=%d fatal=%v", code, fatal)
	}
	if _, fatal := IsFatalGatewayClose(&websocket.CloseError{Code: 4000}); fatal {
		t.Error("4000 (reconnectable) must not be fatal")
	}
}

func TestIdentifyRateLimiterUnblocksOnClose(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.April, 24, 12, 0, 0, 0, time.UTC)
	limiter := NewIdentifyRateLimiter(2*time.Minute, 500, func() time.Time { return now })

	if err := limiter.Wait(t.Context(), 0); err != nil {
		t.Fatalf("first Wait failed: %v", err)
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- limiter.Wait(t.Context(), 0)
	}()

	time.Sleep(10 * time.Millisecond)
	limiter.Close(t.Context())

	select {
	case err := <-errCh:
		if !errors.Is(err, ErrIdentifyLimiterStopped) {
			t.Fatalf("second Wait error = %v, want ErrIdentifyLimiterStopped", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Wait did not unblock promptly after Close")
	}
}
