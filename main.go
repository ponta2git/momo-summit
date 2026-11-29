package main

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"os"
	"os/signal"
	"runtime/debug"
	"sync"
	"syscall"
	"time"

	"momo-summit/internal/attendance"
	"momo-summit/internal/bot"
	"momo-summit/internal/config"
	"momo-summit/internal/discord"
	"momo-summit/internal/postgres"
	"momo-summit/internal/ui"
)

const (
	exitOK       = 0
	exitInternal = 1
	exitConfig   = 3
	exitDatabase = 4
	exitDiscord  = 5
)

func main() {
	os.Exit(run())
}

func run() int {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))
	slog.SetDefault(logger)

	signalCtx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stopSignals()

	cfg, err := config.Load(os.LookupEnv)
	if err != nil {
		logger.ErrorContext(signalCtx, "configuration invalid", slog.Any("problems", err))
		return exitConfig
	}

	// Apply code fallback memory limit only when Go runtime GOMEMLIMIT is unset.
	if debug.SetMemoryLimit(-1) == math.MaxInt64 {
		debug.SetMemoryLimit(cfg.Tuning.MemoryLimitBytes)
	}

	logStartupMetadata(signalCtx, logger)

	roster := buildRoster(cfg.Members)

	store, err := postgres.Open(cfg.DatabaseURL.Value(), postgres.Options{
		MaxOpenConns:     cfg.Tuning.DBMaxOpenConns,
		MaxIdleConns:     cfg.Tuning.DBMaxIdleConns,
		ConnMaxIdle:      cfg.Tuning.DBConnMaxIdle,
		ReadConcurrency:  cfg.Tuning.DBReadConcurrency,
		ConnectTimeout:   cfg.Tuning.DBConnectTimeout,
		StatementTimeout: cfg.Tuning.DBStatementTimeout,
		LockTimeout:      cfg.Tuning.DBLockTimeout,
		IdleInTxTimeout:  cfg.Tuning.DBIdleInTxTimeout,
		PeekTimeout:      cfg.Tuning.DBPeekTimeout,
		TxTimeout:        cfg.Tuning.DBTxTimeout,
	})
	if err != nil {
		logger.ErrorContext(signalCtx, "database open failed", slog.Any("error", err))
		return exitDatabase
	}
	closeStore := sync.OnceFunc(func() {
		closeStoreWithTimeout(context.WithoutCancel(signalCtx), logger, store, cfg.Tuning.ShutdownDBClose)
	})
	defer closeStore()

	if code, ok := runStartupStep(signalCtx, logger, "check_cutover", cfg.Tuning, store.CheckCutoverResiduals,
		postgres.ErrPrecondition, exitDatabase); !ok {
		return code
	}

	var recovery attendance.StartupRecovery
	if code, ok := runStartupStep(signalCtx, logger, "recover_startup", cfg.Tuning, func(ctx context.Context) error {
		rec, recErr := store.RecoverStartup(ctx, roster, time.Now().In(attendance.JST).Truncate(time.Microsecond))
		recovery = rec
		return recErr
	}, postgres.ErrPrecondition, exitDatabase); !ok {
		return code
	}
	logger.InfoContext(signalCtx, "database startup recovery complete",
		slog.Int("members_added", recovery.MembersAdded),
		slog.Int("members_renamed", recovery.MembersRenamed),
		slog.Int("recovered_failed_notifications", recovery.RecoveredFailedCount),
	)

	var startupTargets []attendance.SessionID
	if code, ok := runStartupStep(signalCtx, logger, "load_startup_render_targets", cfg.Tuning, func(ctx context.Context) error {
		targets, readErr := store.LoadStartupRenderTargets(ctx)
		startupTargets = targets
		return readErr
	}, postgres.ErrPrecondition, exitDatabase); !ok {
		return code
	}

	dc, err := discord.NewClient(discord.Options{
		Token:               cfg.DiscordToken.Value(),
		GuildID:             cfg.Discord.GuildID,
		ChannelID:           cfg.Discord.ChannelID,
		AllowedMemberIDs:    roster.UserIDs(),
		AckTimeout:          cfg.Tuning.DiscordAckTimeout,
		SendTimeout:         cfg.Tuning.DiscordSendTimeout,
		GatewayCloseTimeout: cfg.Tuning.ShutdownGatewayClose,
		IdentifyMinInterval: cfg.Tuning.IdentifyMinInterval,
		IdentifyMaxPer24h:   cfg.Tuning.IdentifyMaxPer24h,
		Logger:              logger,
	})
	if err != nil {
		logger.ErrorContext(signalCtx, "discord client init failed", slog.Any("error", err))
		return exitDiscord
	}

	var preflight discord.PreflightInfo
	if code, ok := runStartupStep(signalCtx, logger, "discord_preflight", cfg.Tuning, func(ctx context.Context) error {
		info, pErr := dc.Preflight(ctx)
		if pErr != nil {
			return pErr
		}
		preflight = info
		return nil
	}, discord.ErrPrecondition, exitDiscord); !ok {
		return code
	}

	if preflight.SessionStartRemaining <= cfg.Tuning.SessionStartMinRemain && preflight.SessionStartResetAfter > 0 {
		logger.WarnContext(signalCtx, "discord session_start_limit low; waiting for reset",
			slog.Int("remaining", preflight.SessionStartRemaining),
			slog.Int64("reset_after_ms", preflight.SessionStartResetAfter.Milliseconds()),
		)
		if !waitOrSignal(signalCtx, preflight.SessionStartResetAfter) {
			return exitOK
		}
	}

	commandSyncPending := false
	syncCtx, cancelSync := context.WithTimeout(signalCtx, cfg.Tuning.DiscordSendTimeout)
	syncErr := dc.SyncCommands(syncCtx, preflight.ApplicationID, ui.SlashCommands())
	cancelSync()
	if syncErr != nil {
		if signalCtx.Err() != nil {
			return exitOK
		}
		if errors.Is(syncErr, discord.ErrPrecondition) {
			logger.ErrorContext(signalCtx, "discord command sync precondition failed", slog.Any("error", syncErr))
			return exitDiscord
		}
		logger.WarnContext(signalCtx, "initial slash command sync failed transiently; deferring retry", slog.Any("error", syncErr))
		commandSyncPending = true
	}

	app := bot.New(store, store, dc, bot.Options{
		GuildID:                cfg.Discord.GuildID,
		ChannelID:              cfg.Discord.ChannelID,
		Roster:                 roster,
		ApplicationID:          preflight.ApplicationID,
		CommandSyncPending:     commandSyncPending,
		Logger:                 logger,
		Clock:                  time.Now,
		CommandQueueCap:        cfg.Tuning.CommandQueueCap,
		CommandEnqueueDeadline: cfg.Tuning.CommandEnqueueDeadline,
		InteractionWaitTimeout: cfg.Tuning.InteractionWaitTimeout,
		DiscordAckTimeout:      cfg.Tuning.DiscordAckTimeout,
		DiscordSendTimeout:     cfg.Tuning.DiscordSendTimeout,
		LoopBackoffInitial:     cfg.Tuning.LoopBackoffInitial,
		LoopBackoffMax:         cfg.Tuning.LoopBackoffMax,
		OutboxBackoffInitial:   cfg.Tuning.OutboxBackoffInitial,
		OutboxBackoffMax:       cfg.Tuning.OutboxBackoffMax,
		RendererMaxRetrySpan:   cfg.Tuning.RendererMaxRetrySpan,
		MaxSleep:               cfg.Tuning.MaxSleep,
		PurgeBatchLimit:        cfg.Tuning.PurgeBatchLimit,
		ShutdownGrace:          cfg.Tuning.ShutdownGrace,
		ShutdownCancelWait:     cfg.Tuning.ShutdownCancelWait,
	})

	runErr := app.Run(signalCtx, startupTargets)
	closeStore()
	switch {
	case runErr == nil && signalCtx.Err() != nil:
		logger.InfoContext(context.WithoutCancel(signalCtx), "shutdown complete")
		return exitOK
	case errors.Is(runErr, discord.ErrPrecondition):
		return exitDiscord
	case errors.Is(runErr, postgres.ErrPrecondition):
		return exitDatabase
	default:
		logger.ErrorContext(context.WithoutCancel(signalCtx), "unexpected runtime termination", slog.Any("error", runErr))
		return exitInternal
	}
}

func runStartupStep(
	signalCtx context.Context,
	logger *slog.Logger,
	op string,
	tuning config.Tuning,
	fn func(context.Context) error,
	preconditionSentinel error,
	preconditionExit int,
) (int, bool) {
	for attempt := 1; ; attempt++ {
		err := fn(signalCtx)
		if err == nil {
			return exitOK, true
		}
		if signalCtx.Err() != nil {
			return exitOK, false
		}
		if errors.Is(err, preconditionSentinel) {
			logger.ErrorContext(signalCtx, "startup precondition failed",
				slog.String("op", op),
				slog.Any("error", err),
			)
			return preconditionExit, false
		}
		delay := bot.JitteredBackoff(tuning.StartupRetryInitial, tuning.StartupRetryMax, attempt, 0)
		logger.WarnContext(signalCtx, "startup step failed transiently; retrying",
			slog.String("op", op),
			slog.Int("attempt", attempt),
			slog.Int64("retry_in_ms", delay.Milliseconds()),
			slog.Any("error", err),
		)
		if !waitOrSignal(signalCtx, delay) {
			return exitOK, false
		}
	}
}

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

func buildRoster(members []config.MemberConfig) attendance.Roster {
	out := make([]attendance.Member, len(members))
	for i, m := range members {
		out[i] = attendance.Member{
			UserID:      attendance.MemberID(m.UserID),
			DisplayName: m.DisplayName,
			Index:       i,
		}
	}
	return attendance.Roster{Members: out}
}

func closeStoreWithTimeout(ctx context.Context, logger *slog.Logger, store *postgres.Store, timeout time.Duration) {
	done := make(chan error, 1)
	go func() {
		done <- store.Close()
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case err := <-done:
		if err != nil {
			logger.WarnContext(ctx, "database close failed", slog.Any("error", err))
		}
	case <-timer.C:
		logger.WarnContext(ctx, "database close timeout exceeded")
	}
}

func logStartupMetadata(ctx context.Context, logger *slog.Logger) {
	attrs := make([]any, 0, 2)
	if machineID := os.Getenv("FLY_MACHINE_ID"); machineID != "" {
		attrs = append(attrs, slog.String("fly_machine_id", machineID))
	}
	if imageRef := os.Getenv("FLY_IMAGE_REF"); imageRef != "" {
		attrs = append(attrs, slog.String("fly_image_ref", imageRef))
	}
	logger.InfoContext(ctx, "starting momo-summit", attrs...)
}
