package main

import (
	"context"
	"log/slog"
	"testing"

	"momo-summit/internal/discord"
	"momo-summit/internal/postgres"
)

func TestStartupPreconditionStopsWithoutRetry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		op   string
		err  error
		want int
	}{
		{"recover_startup", &postgres.Error{Kind: postgres.ErrorKindPrecondition, SQLState: "28P01"}, 4},
		{"load_startup_render_targets", &postgres.Error{Kind: postgres.ErrorKindPrecondition, SQLState: "42501"}, 4},
		{"discord_preflight", &discord.Error{Kind: discord.ErrorKindPrecondition, HTTPStatus: 401}, 5},
	} {
		t.Run(tc.op, func(t *testing.T) {
			t.Parallel()
			s := starter{log: slog.New(slog.DiscardHandler)}
			called := false
			err := s.retry(t.Context(), tc.op, func(context.Context) error {
				if called {
					t.Fatal("retried a permanent startup failure")
				}
				called = true
				return tc.err
			})
			if got := exitCode(t.Context(), err); got != tc.want {
				t.Fatalf("exit code = %d for %v, want %d", got, err, tc.want)
			}
		})
	}
}
