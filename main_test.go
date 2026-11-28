package main

import (
	"os"
	"testing"

	"momo-summit/internal/postgres/pgtest"
)

// TestRunStopsBeforeDiscordOnCutoverResiduals checks that state left by the
// legacy bot stops startup with exit code 4 before startup recovery and before
// any Discord access (the token is fake, so reaching Discord could not yield 4).
func TestRunStopsBeforeDiscordOnCutoverResiduals(t *testing.T) {
	configTOML, err := os.ReadFile("config.example.toml")
	if err != nil {
		t.Fatalf("read example config: %v", err)
	}

	tests := []struct {
		name    string
		residue string
	}{
		{
			name: "postpone voting session",
			residue: `
INSERT INTO public.sessions (id, legacy_id, week_key, candidate_date_iso, status, channel_id, deadline_at)
VALUES ('22222222-2222-4222-8222-222222222222', 'legacy-session', '2026-W48', '2026-11-27',
        'POSTPONE_VOTING', '223456789012345678', '2026-11-27T21:30:00+09:00')`,
		},
		{
			name: "in-flight attendance notification",
			residue: `
INSERT INTO public.discord_notifications (id, family, kind, dedupe_key, payload, payload_hash, status, claim_token, claim_expires_at)
VALUES ('legacy-notice', 'attendance', 'send_message', 'legacy-notice', '{}', repeat('a', 64),
        'IN_FLIGHT', '33333333-3333-4333-8333-333333333333', '2026-11-27T08:01:00+09:00')`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dbURL := pgtest.NewDatabase(t)
			db := pgtest.Open(t, dbURL)
			if _, err := db.ExecContext(t.Context(), tc.residue); err != nil {
				t.Fatalf("insert residue: %v", err)
			}

			t.Setenv("DISCORD_TOKEN", "fake-token-for-tests")
			t.Setenv("DATABASE_URL", dbURL)
			t.Setenv("SUMMIT_CONFIG_TOML", string(configTOML))

			if code := run(); code != exitDatabase {
				t.Fatalf("run() = %d, want %d", code, exitDatabase)
			}
			var members int
			if err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM public.members`).Scan(&members); err != nil {
				t.Fatalf("count members: %v", err)
			}
			if members != 0 {
				t.Errorf("members = %d, want 0: startup recovery ran despite residuals", members)
			}
		})
	}
}
