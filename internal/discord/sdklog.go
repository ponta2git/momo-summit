package discord

import (
	"context"
	"log/slog"
)

// allowedSDKLogKeys restricts attributes emitted by disgo's internal logger so
// error text, HTTP bodies, and endpoints (which contain Interaction tokens)
// can never reach stdout logs.
var allowedSDKLogKeys = map[string]struct{}{
	"component": {},
	"shard_id":  {},
	"op":        {},
	"code":      {},
	"status":    {},
	"reconnect": {},
}

// NewSDKLogger wraps base with an allowlist slog.Handler that strips sensitive
// SDK attributes (including err, body, endpoint, url, token, authorization).
// A nil base is filtered the same way around slog.Default().
func NewSDKLogger(base *slog.Logger) *slog.Logger {
	if base == nil {
		base = slog.Default()
	}
	return slog.New(&allowlistHandler{
		next: base.With(slog.String("component", "discord_sdk")).Handler(),
	})
}

type allowlistHandler struct {
	next slog.Handler
}

func (h *allowlistHandler) Enabled(ctx context.Context, level slog.Level) bool {
	if level < slog.LevelWarn {
		return false
	}
	return h.next.Enabled(ctx, level)
}

func (h *allowlistHandler) Handle(ctx context.Context, r slog.Record) error {
	filtered := slog.NewRecord(r.Time, r.Level, r.Message, r.PC)
	r.Attrs(func(a slog.Attr) bool {
		if _, ok := allowedSDKLogKeys[a.Key]; ok {
			filtered.AddAttrs(a)
		}
		return true
	})
	return h.next.Handle(ctx, filtered)
}

func (h *allowlistHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	safe := make([]slog.Attr, 0, len(attrs))
	for _, a := range attrs {
		if _, ok := allowedSDKLogKeys[a.Key]; ok {
			safe = append(safe, a)
		}
	}
	return &allowlistHandler{next: h.next.WithAttrs(safe)}
}

func (h *allowlistHandler) WithGroup(name string) slog.Handler {
	return &allowlistHandler{next: h.next.WithGroup(name)}
}
