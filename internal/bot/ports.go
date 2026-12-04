package bot

import (
	"context"
	"database/sql"
	"log/slog"
	"time"

	"momo-summit/internal/attendance"
	"momo-summit/internal/discord"
)

// Options configures Bot without importing internal/config.
type Options struct {
	GuildID                string
	ChannelID              string
	Roster                 attendance.Roster
	ApplicationID          string
	CommandSyncPending     bool
	Logger                 *slog.Logger
	Clock                  func() time.Time
	CommandQueueCap        int
	CommandEnqueueDeadline time.Duration
	InteractionWaitTimeout time.Duration
	DiscordAckTimeout      time.Duration
	DiscordSendTimeout     time.Duration
	LoopBackoffInitial     time.Duration
	LoopBackoffMax         time.Duration
	OutboxBackoffInitial   time.Duration
	OutboxBackoffMax       time.Duration
	RendererMaxRetrySpan   time.Duration
	MaxSleep               time.Duration
	ShutdownGrace          time.Duration
	ShutdownCancelWait     time.Duration
}

// ReadStore defines the read-only persistence operations used by router and renderer.
type ReadStore interface {
	LoadActiveSession(ctx context.Context) (*attendance.Session, error)
	LoadWeeklySchedule(ctx context.Context, week attendance.WeekKey) (*attendance.WeeklySchedule, error)
	LoadStatusSnapshot(ctx context.Context, week attendance.WeekKey) (attendance.StatusSnapshot, error)
	LoadSessionView(ctx context.Context, id attendance.SessionID) (attendance.SessionView, bool, error)
	// Stats reports connection pool statistics without querying the DB.
	Stats() sql.DBStats
}

// EngineStore defines the coarse-grained atomic DB operations owned by the write engine.
type EngineStore interface {
	ConfirmAbsent(ctx context.Context, now time.Time, in attendance.ConfirmAbsentInput) (attendance.CommandOutcome, error)
	ConfirmCancel(ctx context.Context, now time.Time, in attendance.ConfirmCancelInput) (attendance.CommandOutcome, error)
	Ask(ctx context.Context, now time.Time, channelID string) (attendance.CommandOutcome, error)
	Answer(ctx context.Context, now time.Time, in attendance.AnswerInput) (attendance.CommandOutcome, error)
	ConfirmCancelWeek(ctx context.Context, now time.Time, in attendance.ConfirmCancelWeekInput) (attendance.CommandOutcome, error)
	EnsureWeeklyAsk(ctx context.Context, now time.Time, channelID string) (attendance.WeeklyAskOutcome, error)
	ProcessDue(ctx context.Context, now time.Time, roster attendance.Roster) (attendance.DueOutcome, error)
	CancelExpiredNotification(ctx context.Context, now time.Time, id string) error
	LoadWorkSchedule(ctx context.Context) (attendance.WorkSchedule, error)
	CompleteDelivery(ctx context.Context, now time.Time, in attendance.DeliveryConfirm) (attendance.DeliveryConfirmOutcome, error)
	FailDelivery(ctx context.Context, now time.Time, in attendance.DeliveryFailure) error
}

// DiscordClient defines the minimal Discord operations consumed by Bot.
type DiscordClient interface {
	SyncCommands(ctx context.Context, appID string, defs []discord.CommandDef) error
	OpenGateway(ctx context.Context, onEvent discord.EventHandler, onFatalClose func(error)) error
	StopIdentify(ctx context.Context)
	CloseGateway(ctx context.Context)
	SendChannelMessage(ctx context.Context, msg discord.Message) (string, error)
	EditChannelMessage(ctx context.Context, messageID string, msg discord.Message) error
	DeferUpdate(ctx context.Context, in discord.Interaction) error
	DeferReplyEphemeral(ctx context.Context, in discord.Interaction) error
	ReplyEphemeral(ctx context.Context, in discord.Interaction, msg discord.Message) error
	EditReply(ctx context.Context, in discord.Interaction, msg discord.Message) error
	FollowupEphemeral(ctx context.Context, in discord.Interaction, msg discord.Message) error
}
