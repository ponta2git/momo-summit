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
)

// Process exit codes defined in docs/architecture.md. A Go runtime panic exits
// with 2 on its own.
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

// run starts the bot, serves until a shutdown signal or a fatal precondition
// failure, and returns the process exit code.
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
	applyMemoryLimit(cfg.Tuning.MemoryLimitBytes)
	logStartupMetadata(signalCtx, logger)

	roster := buildRoster(cfg.Members)

	store, err := postgres.Open(cfg.DatabaseURL.Value(), postgresOptions(cfg.Tuning))
	if err != nil {
		logger.ErrorContext(signalCtx, "database open failed", slog.Any("error", err))
		return exitDatabase
	}
	closeStore := sync.OnceFunc(func() {
		closeStoreWithTimeout(context.WithoutCancel(signalCtx), logger, store, cfg.Tuning.ShutdownDBClose)
	})
	defer closeStore()

	start := starter{log: logger, tuning: cfg.Tuning}
	startupTargets, err := start.prepareDatabase(signalCtx, store, roster)
	if err != nil {
		return exitCode(signalCtx, err)
	}

	dc, err := discord.NewClient(discordOptions(cfg, roster, logger))
	if err != nil {
		logger.ErrorContext(signalCtx, "discord client init failed", slog.Any("error", err))
		return exitDiscord
	}
	setup, err := start.prepareDiscord(signalCtx, dc)
	if err != nil {
		return exitCode(signalCtx, err)
	}

	app := bot.New(store, store, dc, botOptions(cfg, roster, logger, setup))
	runErr := app.Run(signalCtx, startupTargets)
	closeStore()

	code := exitCode(signalCtx, runErr)
	switch code {
	case exitOK:
		logger.InfoContext(context.WithoutCancel(signalCtx), "shutdown complete")
	case exitInternal:
		logger.ErrorContext(context.WithoutCancel(signalCtx), "unexpected runtime termination", slog.Any("error", runErr))
	}
	return code
}

// exitCode maps the error that ended startup or the runtime to the exit code.
// Without a precondition failure, only a shutdown signal ends the process
// normally; anything else is an unexpected termination.
func exitCode(signalCtx context.Context, err error) int {
	switch {
	case errors.Is(err, postgres.ErrPrecondition):
		return exitDatabase
	case errors.Is(err, discord.ErrPrecondition):
		return exitDiscord
	case signalCtx.Err() != nil && (err == nil || errors.Is(err, context.Canceled)):
		return exitOK
	default:
		return exitInternal
	}
}

// applyMemoryLimit sets the fallback soft memory limit only when GOMEMLIMIT
// has not set one.
func applyMemoryLimit(limit int64) {
	if debug.SetMemoryLimit(-1) == math.MaxInt64 {
		debug.SetMemoryLimit(limit)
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

func postgresOptions(t config.Tuning) postgres.Options {
	return postgres.Options{
		MaxOpenConns:     t.DBMaxOpenConns,
		MaxIdleConns:     t.DBMaxIdleConns,
		ConnMaxIdle:      t.DBConnMaxIdle,
		ReadConcurrency:  t.DBReadConcurrency,
		ConnectTimeout:   t.DBConnectTimeout,
		StatementTimeout: t.DBStatementTimeout,
		LockTimeout:      t.DBLockTimeout,
		IdleInTxTimeout:  t.DBIdleInTxTimeout,
		PeekTimeout:      t.DBPeekTimeout,
		TxTimeout:        t.DBTxTimeout,
	}
}

func discordOptions(cfg config.Config, roster attendance.Roster, logger *slog.Logger) discord.Options {
	return discord.Options{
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
	}
}

func botOptions(cfg config.Config, roster attendance.Roster, logger *slog.Logger, setup discordSetup) bot.Options {
	return bot.Options{
		GuildID:                cfg.Discord.GuildID,
		ChannelID:              cfg.Discord.ChannelID,
		Roster:                 roster,
		ApplicationID:          setup.applicationID,
		CommandSyncPending:     setup.commandSyncPending,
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
		ShutdownGrace:          cfg.Tuning.ShutdownGrace,
		ShutdownCancelWait:     cfg.Tuning.ShutdownCancelWait,
	}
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
