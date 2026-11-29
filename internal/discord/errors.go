package discord

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"time"

	disgodiscord "github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/rest"
	"github.com/gorilla/websocket"
)

// ErrPrecondition marks a fatal Discord authentication, guild/permission, or
// non-reconnectable Gateway close error.
var ErrPrecondition = errors.New("discord precondition failed")

// ErrorKind classifies sanitized Discord adapter errors.
type ErrorKind string

const (
	ErrorKindPrecondition ErrorKind = "precondition"
	ErrorKindPermanent    ErrorKind = "permanent"
	ErrorKindTransient    ErrorKind = "transient"
	ErrorKindRateLimited  ErrorKind = "rate_limited"
)

// Error wraps Discord REST/Gateway errors without exposing Interaction URLs,
// tokens, Authorization headers, or raw response bodies.
type Error struct {
	Op          string
	Kind        ErrorKind
	HTTPStatus  int
	DiscordCode int
	CloseCode   int
	RetryAfter  time.Duration
}

// Error implements error with sanitized metadata only.
func (e *Error) Error() string {
	return fmt.Sprintf(
		"discord %s: %s (http=%d code=%d close=%d)",
		e.Op,
		e.Kind,
		e.HTTPStatus,
		e.DiscordCode,
		e.CloseCode,
	)
}

// Unwrap exposes ErrPrecondition only when Kind == ErrorKindPrecondition.
func (e *Error) Unwrap() error {
	if e.Kind == ErrorKindPrecondition {
		return ErrPrecondition
	}
	return nil
}

// LogValue implements slog.LogValuer with safe structured fields.
func (e *Error) LogValue() slog.Value {
	attrs := []slog.Attr{
		slog.String("op", e.Op),
		slog.String("err_kind", string(e.Kind)),
	}
	if e.HTTPStatus != 0 {
		attrs = append(attrs, slog.Int("http_status", e.HTTPStatus))
	}
	if e.DiscordCode != 0 {
		attrs = append(attrs, slog.Int("discord_code", e.DiscordCode))
	}
	if e.CloseCode != 0 {
		attrs = append(attrs, slog.Int("close_code", e.CloseCode))
	}
	return slog.GroupValue(attrs...)
}

// IsFatalGatewayClose reports whether err represents a non-reconnectable
// Discord Gateway close code (e.g. 4004, 4010-4014).
// disgo's discord.ErrGatewayAlreadyConnected is explicitly ignored because it
// can occur during concurrent heartbeat/listen reconnect races.
func IsFatalGatewayClose(err error) (int, bool) {
	if err == nil || errors.Is(err, disgodiscord.ErrGatewayAlreadyConnected) {
		return 0, false
	}
	if closeErr, ok := errors.AsType[*websocket.CloseError](err); ok {
		code := closeErr.Code
		if code >= 4000 {
			ev := gateway.CloseEventCodeByCode(code)
			if !ev.Reconnect {
				return code, true
			}
		}
	}
	return 0, false
}

func classifyRESTError(op string, err error, preconditionStatuses ...int) error {
	if err == nil {
		return nil
	}
	if restErr, ok := errors.AsType[*rest.Error](err); ok {
		status := 0
		if restErr.Response != nil {
			status = restErr.Response.StatusCode
		}
		dErr := &Error{
			Op:          op,
			HTTPStatus:  status,
			DiscordCode: int(restErr.Code),
		}
		if slices.Contains(preconditionStatuses, status) {
			dErr.Kind = ErrorKindPrecondition
			return dErr
		}
		switch {
		case status == http.StatusTooManyRequests:
			dErr.Kind = ErrorKindRateLimited
			if seconds, err := strconv.ParseUint(restErr.Response.Header.Get("Retry-After"), 10, 32); err == nil {
				dErr.RetryAfter = time.Duration(seconds) * time.Second
			}
		case status >= 400 && status < 500:
			dErr.Kind = ErrorKindPermanent
		default:
			dErr.Kind = ErrorKindTransient
		}
		return dErr
	}
	return &Error{Op: op, Kind: ErrorKindTransient}
}
