package bot

import (
	"context"
	"log/slog"
	"runtime"
	"sync/atomic"
	"time"

	"momo-summit/internal/attendance"
	"momo-summit/internal/discord"
	"momo-summit/internal/ui"
)

type runtimePhase int32

const (
	phaseStarting runtimePhase = iota
	phaseReady
	phaseDraining
)

type router struct {
	reads  ReadStore
	engine *engine
	dc     DiscordClient
	opts   Options
	phase  *atomic.Int32
	log    *slog.Logger
}

func newRouter(reads ReadStore, eng *engine, dc DiscordClient, phase *atomic.Int32, opts Options) *router {
	return &router{
		reads:  reads,
		engine: eng,
		dc:     dc,
		opts:   opts,
		phase:  phase,
		log:    opts.Logger.With(slog.String("component", "router")),
	}
}

// HandleInteraction processes a single Discord interaction according to the
// exact ack-first and zero-DB-before-entry-validation contract in docs/contracts.md.
func (r *router) HandleInteraction(workCtx context.Context, stopCh <-chan struct{}, in discord.Interaction) {
	defer func() {
		if rec := recover(); rec != nil {
			r.log.ErrorContext(workCtx, "interaction handler panic recovered", slog.Any("interaction", in))
		}
	}()

	switch in.Kind {
	case discord.InteractionKindComponent:
		r.handleComponent(workCtx, stopCh, in)
	case discord.InteractionKindCommand:
		r.handleCommand(workCtx, stopCh, in)
	}
}

func (r *router) handleComponent(workCtx context.Context, _ <-chan struct{}, in discord.Interaction) {
	ackCtx, cancel := context.WithTimeout(workCtx, r.opts.DiscordAckTimeout)
	err := r.dc.DeferUpdate(ackCtx, in)
	cancel()
	if err != nil {
		// Never start business processing when ack fails.
		r.log.WarnContext(workCtx, "component ack failed", slog.Any("interaction", in), slog.Any("error", err))
		return
	}

	if runtimePhase(r.phase.Load()) != phaseReady {
		r.sendFollowup(workCtx, in, ui.TryAgainLaterMessage())
		return
	}

	if reason, ok := r.checkEntry(in); !ok {
		r.reject(workCtx, in, reason, r.sendFollowup)
		return
	}
	id, err := ui.ParseCustomID(in.CustomID)
	if err != nil {
		r.reject(workCtx, in, ui.RejectInvalidButton, r.sendFollowup)
		return
	}

	switch id.Kind {
	case ui.CustomActionAsk, ui.CustomActionAskAbsent, ui.CustomActionCancel, ui.CustomActionCancelWeek:
		// No button is handled yet; refuse without side effects.
		r.reject(workCtx, in, ui.RejectUnavailable, r.sendFollowup)
	}
}

func (r *router) handleCommand(workCtx context.Context, _ <-chan struct{}, in discord.Interaction) {
	if runtimePhase(r.phase.Load()) != phaseReady {
		ackCtx, cancel := context.WithTimeout(workCtx, r.opts.DiscordAckTimeout)
		err := r.dc.ReplyEphemeral(ackCtx, in, ui.TryAgainLaterMessage())
		cancel()
		if err != nil {
			r.log.WarnContext(workCtx, "not-ready command reply failed", slog.Any("interaction", in), slog.Any("error", err))
		}
		return
	}

	ackCtx, cancel := context.WithTimeout(workCtx, r.opts.DiscordAckTimeout)
	err := r.dc.DeferReplyEphemeral(ackCtx, in)
	cancel()
	if err != nil {
		r.log.WarnContext(workCtx, "command defer reply failed", slog.Any("interaction", in), slog.Any("error", err))
		return
	}

	if reason, ok := r.checkEntry(in); !ok {
		r.reject(workCtx, in, reason, r.editReply)
		return
	}
	cmd, ok := ui.ParseCommand(in.CommandName)
	if !ok {
		r.reject(workCtx, in, ui.RejectUnknownCommand, r.editReply)
		return
	}

	switch cmd {
	case ui.CommandStatus:
		r.handleStatus(workCtx, in)
	case ui.CommandAsk, ui.CommandCancel, ui.CommandCancelWeek:
		// Not handled yet; refuse without side effects.
		r.reject(workCtx, in, ui.RejectUnavailable, r.editReply)
	}
}

// checkEntry validates, cheapest first and without touching the DB, that the
// interaction comes from the configured guild and channel and from one of the
// fixed members. The actor is always the user ID Discord authenticated.
func (r *router) checkEntry(in discord.Interaction) (ui.RejectReason, bool) {
	switch {
	case in.GuildID != r.opts.GuildID:
		return ui.RejectWrongGuild, false
	case in.ChannelID != r.opts.ChannelID:
		return ui.RejectWrongChannel, false
	}
	if _, ok := r.opts.Roster.MemberIndex(attendance.MemberID(in.UserID)); !ok {
		return ui.RejectNotMember, false
	}
	return "", true
}

// reject answers only the caller through respond; a refusal is a normal
// outcome, not an error.
func (r *router) reject(
	workCtx context.Context,
	in discord.Interaction,
	reason ui.RejectReason,
	respond func(context.Context, discord.Interaction, discord.Message),
) {
	r.log.InfoContext(workCtx, "interaction rejected", slog.Any("interaction", in), slog.String("reason", string(reason)))
	respond(workCtx, in, ui.RejectMessage(reason))
}

// handleStatus answers /status from one read-only snapshot taken at a single now.
func (r *router) handleStatus(workCtx context.Context, in discord.Interaction) {
	now := r.opts.Clock().In(attendance.JST).Truncate(time.Microsecond)
	snap, err := r.reads.LoadStatusSnapshot(workCtx, attendance.WeekKeyFromTime(now))
	if err != nil {
		r.log.WarnContext(workCtx, "status snapshot failed", slog.Any("interaction", in), slog.Any("error", err))
		r.editReply(workCtx, in, ui.ReadFailedMessage())
		return
	}
	r.logHealth(workCtx, in)
	r.editReply(workCtx, in, ui.RenderStatus(now, snap, r.opts.Roster))
}

// logHealth records process health when /status is served, so that it is
// observed without querying the DB for monitoring.
func (r *router) logHealth(workCtx context.Context, in discord.Interaction) {
	failures, lastSuccess := r.engine.Health()
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	db := r.reads.Stats()
	memberNo, _ := r.opts.Roster.MemberIndex(attendance.MemberID(in.UserID))
	r.log.InfoContext(workCtx, "status served",
		slog.Int("member_no", memberNo),
		slog.Int64("engine_consecutive_failures", failures),
		slog.Time("engine_last_success", lastSuccess),
		slog.Uint64("heap_alloc_bytes", mem.HeapAlloc),
		slog.Int("db_open_connections", db.OpenConnections),
		slog.Int("db_in_use", db.InUse),
		slog.Int64("db_wait_count", db.WaitCount),
	)
}

// waitCommandReply waits for an already-enqueued command result without
// aborting prematurely on stopCh. When engineDone fires simultaneously with
// replyCh, replyCh is drained non-blockingly so committed results are never lost.
func waitCommandReply(replyCh <-chan commandReply, engineDone <-chan struct{}, waitTimeout time.Duration) (commandReply, bool) {
	timer := time.NewTimer(waitTimeout)
	defer timer.Stop()

	select {
	case res := <-replyCh:
		return res, true
	case <-engineDone:
		select {
		case res := <-replyCh:
			return res, true
		default:
			return commandReply{restarting: true}, false
		}
	case <-timer.C:
		select {
		case res := <-replyCh:
			return res, true
		default:
			return commandReply{err: context.DeadlineExceeded}, false
		}
	}
}

func (r *router) sendFollowup(workCtx context.Context, in discord.Interaction, msg discord.Message) {
	ctx, cancel := context.WithTimeout(workCtx, r.opts.DiscordSendTimeout)
	defer cancel()
	if err := r.dc.FollowupEphemeral(ctx, in, msg); err != nil {
		r.log.WarnContext(workCtx, "ephemeral followup failed", slog.Any("interaction", in), slog.Any("error", err))
	}
}

func (r *router) editReply(workCtx context.Context, in discord.Interaction, msg discord.Message) {
	ctx, cancel := context.WithTimeout(workCtx, r.opts.DiscordSendTimeout)
	defer cancel()
	if err := r.dc.EditReply(ctx, in, msg); err != nil {
		r.log.WarnContext(workCtx, "deferred reply edit failed", slog.Any("interaction", in), slog.Any("error", err))
	}
}
