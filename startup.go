package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"momo-summit/internal/attendance"
	"momo-summit/internal/bot"
	"momo-summit/internal/config"
	"momo-summit/internal/discord"
	"momo-summit/internal/postgres"
	"momo-summit/internal/ui"
)

// starter checks the startup preconditions before the runtime begins. Each
// step retries transient failures with backoff. A precondition failure is
// returned at once, and a shutdown signal returns the context's error.
type starter struct {
	log    *slog.Logger
	tuning config.Tuning
}

// discordSetup is what the runtime needs from the Discord startup checks.
type discordSetup struct {
	applicationID      string
	commandSyncPending bool
}

// prepareDatabase refuses a database still holding state of the legacy bot,
// runs startup recovery, and returns the sessions whose public messages must
// be redrawn.
func (s starter) prepareDatabase(ctx context.Context, store *postgres.Store, roster attendance.Roster) ([]attendance.SessionID, error) {
	if err := s.retry(ctx, "check_cutover", store.CheckCutoverResiduals); err != nil {
		return nil, err
	}

	var recovery attendance.StartupRecovery
	err := s.retry(ctx, "recover_startup", func(ctx context.Context) error {
		var err error
		recovery, err = store.RecoverStartup(ctx, roster, attendance.Snapshot(time.Now()))
		return err
	})
	if err != nil {
		return nil, err
	}
	s.log.InfoContext(ctx, "database startup recovery complete",
		slog.Int("members_added", recovery.MembersAdded),
		slog.Int("members_renamed", recovery.MembersRenamed),
		slog.Int("recovered_failed_notifications", recovery.RecoveredFailedCount),
	)

	var targets []attendance.SessionID
	err = s.retry(ctx, "load_startup_render_targets", func(ctx context.Context) error {
		var err error
		targets, err = store.LoadStartupRenderTargets(ctx)
		return err
	})
	return targets, err
}

// prepareDiscord verifies the token, waits for the session start limit to
// reset when it is nearly spent, and syncs the slash commands once. A
// transient sync failure is left to the runtime to retry.
func (s starter) prepareDiscord(ctx context.Context, dc *discord.Client) (discordSetup, error) {
	var preflight discord.PreflightInfo
	err := s.retry(ctx, "discord_preflight", func(ctx context.Context) error {
		var err error
		preflight, err = dc.Preflight(ctx)
		return err
	})
	if err != nil {
		return discordSetup{}, err
	}

	if preflight.SessionStartRemaining <= s.tuning.SessionStartMinRemain && preflight.SessionStartResetAfter > 0 {
		s.log.WarnContext(ctx, "discord session_start_limit low; waiting for reset",
			slog.Int("remaining", preflight.SessionStartRemaining),
			slog.Int64("reset_after_ms", preflight.SessionStartResetAfter.Milliseconds()),
		)
		if !waitOrSignal(ctx, preflight.SessionStartResetAfter) {
			return discordSetup{}, ctx.Err()
		}
	}

	setup := discordSetup{applicationID: preflight.ApplicationID}
	syncCtx, cancelSync := context.WithTimeout(ctx, s.tuning.DiscordSendTimeout)
	err = dc.SyncCommands(syncCtx, preflight.ApplicationID, ui.SlashCommands())
	cancelSync()
	switch {
	case err == nil:
	case ctx.Err() != nil:
		return discordSetup{}, ctx.Err()
	case errors.Is(err, discord.ErrPrecondition):
		s.log.ErrorContext(ctx, "discord command sync precondition failed", slog.Any("error", err))
		return discordSetup{}, err
	default:
		s.log.WarnContext(ctx, "initial slash command sync failed transiently; deferring retry", slog.Any("error", err))
		setup.commandSyncPending = true
	}
	return setup, nil
}

// retry runs step until it succeeds, a precondition fails, or ctx is done.
func (s starter) retry(ctx context.Context, op string, step func(context.Context) error) error {
	for attempt := 1; ; attempt++ {
		err := step(ctx)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, postgres.ErrPrecondition) || errors.Is(err, discord.ErrPrecondition) {
			s.log.ErrorContext(ctx, "startup precondition failed",
				slog.String("op", op),
				slog.Any("error", err),
			)
			return err
		}
		delay := bot.JitteredBackoff(s.tuning.StartupRetryInitial, s.tuning.StartupRetryMax, attempt, 0)
		s.log.WarnContext(ctx, "startup step failed transiently; retrying",
			slog.String("op", op),
			slog.Int("attempt", attempt),
			slog.Int64("retry_in_ms", delay.Milliseconds()),
			slog.Any("error", err),
		)
		if !waitOrSignal(ctx, delay) {
			return ctx.Err()
		}
	}
}

// waitOrSignal waits for d and reports false when ctx is done first.
func waitOrSignal(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
