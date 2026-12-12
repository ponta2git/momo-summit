package postgres

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// fatalSQLStates are the SQLSTATEs docs/architecture.md maps to exit code 4.
var fatalSQLStates = map[string]bool{"28P01": true, "28000": true, "3D000": true, "42501": true}

// TestClassifyError pins how each kind of failure becomes an *Error,
// compared whole, and that only a precondition matches ErrPrecondition.
func TestClassifyError(t *testing.T) {
	t.Parallel()
	internal := &Error{Op: "answer", Kind: ErrorKindInternal}
	precondition := &Error{Op: "recover_startup", Kind: ErrorKindPrecondition, SQLState: "42501"}
	tests := []struct {
		name string
		err  error
		want *Error // nil expects a nil error
	}{
		{"nil stays nil", nil, nil},
		{"plain error is transient", errors.New("dial tcp: connection refused"), &Error{Op: "peek", Kind: ErrorKindTransient}},
		{"deadline is transient", context.DeadlineExceeded, &Error{Op: "peek", Kind: ErrorKindTransient}},
		{"precondition sentinel keeps its kind", fmt.Errorf("open: %w", ErrPrecondition), &Error{Op: "peek", Kind: ErrorKindPrecondition}},
		{"fatal SQLSTATE is a precondition", &pgconn.PgError{Code: "28P01"}, &Error{Op: "peek", Kind: ErrorKindPrecondition, SQLState: "28P01"}},
		{"other SQLSTATE is transient", &pgconn.PgError{Code: "57P03"}, &Error{Op: "peek", Kind: ErrorKindTransient, SQLState: "57P03"}},
		{"wrapped PgError is found", fmt.Errorf("query: %w", &pgconn.PgError{Code: "3D000"}), &Error{Op: "peek", Kind: ErrorKindPrecondition, SQLState: "3D000"}},
		{"classified error is kept", fmt.Errorf("tx: %w", precondition), precondition},
		{"internal error is kept", internal, internal},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := classifyError("peek", tc.err)
			if tc.want == nil {
				if got != nil {
					t.Fatalf("classifyError = %v, want nil", got)
				}
				return
			}
			e, ok := errors.AsType[*Error](got)
			if !ok || *e != *tc.want {
				t.Fatalf("classifyError = %#v, want %#v", got, tc.want)
			}
			if precond := errors.Is(got, ErrPrecondition); precond != (tc.want.Kind == ErrorKindPrecondition) {
				t.Fatalf("errors.Is(%v, ErrPrecondition) = %t for kind %s", got, precond, tc.want.Kind)
			}
		})
	}
}

// TestErrorTextAndLogValue pins the only text an *Error carries: its
// operation, kind and SQLSTATE.
func TestErrorTextAndLogValue(t *testing.T) {
	t.Parallel()
	tests := []struct {
		err      *Error
		wantText string
		wantLog  []slog.Attr
	}{
		{
			err:      &Error{Op: "peek", Kind: ErrorKindTransient},
			wantText: "postgres peek: transient",
			wantLog:  []slog.Attr{slog.String("op", "peek"), slog.String("err_kind", "transient")},
		},
		{
			err:      &Error{Op: "recover_startup", Kind: ErrorKindPrecondition, SQLState: "42501"},
			wantText: "postgres recover_startup: precondition (sqlstate 42501)",
			wantLog:  []slog.Attr{slog.String("op", "recover_startup"), slog.String("err_kind", "precondition"), slog.String("sqlstate", "42501")},
		},
	}
	for _, tc := range tests {
		if got := tc.err.Error(); got != tc.wantText {
			t.Errorf("%#v.Error() = %q, want %q", tc.err, got, tc.wantText)
		}
		got := tc.err.LogValue()
		if got.Kind() != slog.KindGroup || !slices.EqualFunc(got.Group(), tc.wantLog, slog.Attr.Equal) {
			t.Errorf("%#v.LogValue() = %v, want group %v", tc.err, got, tc.wantLog)
		}
	}
}

// TestClassifyErrorKeepsOnlySafeFields checks, over generated server errors
// (seed 0x7067, 0x657272), that the result is exactly the operation, the
// SQLSTATE and the kind the documented fatal set implies. Every text field the
// server sent, and the wrapping message, carries a canary that must reach
// neither the error text nor the log value.
func TestClassifyErrorKeepsOnlySafeFields(t *testing.T) {
	t.Parallel()
	const canary = "CANARY_SERVER_TEXT"
	const sqlStateChars = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	fatal := slices.Sorted(maps.Keys(fatalSQLStates))
	r := rand.New(rand.NewPCG(0x7067, 0x657272))

	for range 2000 {
		code := fatal[r.IntN(len(fatal))]
		if r.IntN(4) != 0 {
			b := make([]byte, 5)
			for i := range b {
				b[i] = sqlStateChars[r.IntN(len(sqlStateChars))]
			}
			code = string(b)
		}
		op := []string{"load_work_schedule", "answer", "load_startup_render_targets", "recover_startup"}[r.IntN(4)]
		var err error = &pgconn.PgError{
			Severity: canary, Code: code, Message: canary, Detail: canary, Hint: canary,
			InternalQuery: canary, Where: canary, SchemaName: canary, TableName: canary,
			ColumnName: canary, DataTypeName: canary, ConstraintName: canary, File: canary, Routine: canary,
		}
		if r.IntN(2) == 0 {
			err = fmt.Errorf("%s: %w", canary, err)
		}

		want := Error{Op: op, Kind: ErrorKindTransient, SQLState: code}
		if fatalSQLStates[code] {
			want.Kind = ErrorKindPrecondition
		}
		got := classifyError(op, err)
		e, ok := errors.AsType[*Error](got)
		if !ok || *e != want {
			t.Fatalf("classifyError(%q, SQLSTATE %s) = %#v, want %#v", op, code, got, want)
		}
		if errors.Is(got, ErrPrecondition) != fatalSQLStates[code] {
			t.Fatalf("SQLSTATE %s: errors.Is(ErrPrecondition) = %t", code, !fatalSQLStates[code])
		}
		if text := got.Error() + e.LogValue().String(); strings.Contains(text, canary) {
			t.Fatalf("SQLSTATE %s: server text leaked: %s", code, text)
		}
	}
}
