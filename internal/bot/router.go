package bot

import (
	"context"
	"log/slog"
	"runtime/metrics"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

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
func (r *router) HandleInteraction(workCtx context.Context, in discord.Interaction) {
	defer func() {
		if rec := recover(); rec != nil {
			r.log.ErrorContext(workCtx, "interaction handler panic recovered", slog.Any("interaction", in))
		}
	}()

	respond := r.acknowledge(workCtx, in)
	if respond == nil {
		return
	}
	msg := r.deferredReply(workCtx, in)
	if msg == nil {
		return
	}
	ctx, cancel := context.WithTimeout(workCtx, r.opts.DiscordSendTimeout)
	defer cancel()
	if err := respond(ctx, in, *msg); err != nil {
		r.log.WarnContext(workCtx, "interaction reply failed", slog.Any("interaction", in), slog.Any("error", err))
	}
}

type interactionReply func(context.Context, discord.Interaction, discord.Message) error

// acknowledge pairs a successful deferral with its private reply route.
// An immediate reply or a failed ack ends the interaction here.
func (r *router) acknowledge(workCtx context.Context, in discord.Interaction) interactionReply {
	ctx, cancel := context.WithTimeout(workCtx, r.opts.DiscordAckTimeout)
	defer cancel()

	var respond interactionReply
	var err error
	switch in.Kind {
	case discord.InteractionKindComponent:
		err = r.dc.DeferUpdate(ctx, in)
		respond = r.dc.FollowupEphemeral
		if in.MessageEphemeral {
			respond = r.dc.EditReply // Close the private dialog by replacing its buttons.
		}
	case discord.InteractionKindCommand:
		if runtimePhase(r.phase.Load()) == phaseReady {
			err = r.dc.DeferReplyEphemeral(ctx, in)
			respond = r.dc.EditReply
		} else {
			err = r.dc.ReplyEphemeral(ctx, in, ui.TryAgainLaterMessage())
		}
	default:
		return nil
	}
	if err != nil {
		r.log.WarnContext(workCtx, "interaction ack failed", slog.Any("interaction", in), slog.Any("error", err))
		return nil
	}
	return respond
}

func (r *router) deferredReply(ctx context.Context, in discord.Interaction) *discord.Message {
	// Drain may have started while Discord was acknowledging the interaction.
	if runtimePhase(r.phase.Load()) != phaseReady {
		return new(ui.TryAgainLaterMessage())
	}
	if reason := r.entryRejection(in); reason != "" {
		return new(r.rejection(ctx, in, reason))
	}

	switch in.Kind {
	case discord.InteractionKindComponent:
		action, err := ui.ParseCustomID(in.CustomID)
		if err != nil {
			return new(r.rejection(ctx, in, ui.RejectInvalidButton))
		}
		return r.handleButton(ctx, in, action)
	case discord.InteractionKindCommand:
		cmd, ok := ui.ParseCommand(in.CommandName)
		if !ok || in.HasCommandOptions {
			return new(r.rejection(ctx, in, ui.RejectUnknownCommand))
		}
		switch cmd {
		case ui.CommandStatus:
			return new(r.statusReply(ctx, in))
		case ui.CommandCancel:
			return new(r.previewCancel(ctx, in))
		case ui.CommandAsk:
			return r.commandMessage(ctx, in, ui.CommandOutcomeMessage, func(txCtx context.Context, now time.Time) (attendance.CommandOutcome, error) {
				return r.engine.store.Ask(txCtx, now, r.opts.ChannelID)
			})
		case ui.CommandCancelWeek:
			return new(r.previewCancelWeek(ctx, in))
		default:
			return new(r.rejection(ctx, in, ui.RejectUnknownCommand))
		}
	}
	return new(r.rejection(ctx, in, ui.RejectUnavailable))
}

func (r *router) handleButton(ctx context.Context, in discord.Interaction, action ui.CustomID) *discord.Message {
	id, actor := action.SessionLegacyID, attendance.MemberID(in.UserID)
	if action.Kind != ui.CustomActionAsk {
		if !in.MessageEphemeral {
			return new(r.rejection(ctx, in, ui.RejectInvalidButton))
		}
		if action.Decision == ui.ConfirmDecisionAbort {
			return new(ui.ConfirmationAborted())
		}
	}
	switch action.Kind {
	case ui.CustomActionAsk:
		if action.Choice == attendance.ChoiceAbsent {
			return new(r.previewAbsent(ctx, in, id))
		}
		answer := attendance.AnswerInput{SessionLegacyID: id, MessageID: in.MessageID, Actor: actor, Choice: action.Choice}
		kind, errMsg := r.runCommand(ctx, in, func(txCtx context.Context, now time.Time) (attendance.CommandOutcome, error) {
			return r.engine.store.Answer(txCtx, now, answer)
		})
		if errMsg != nil {
			return errMsg
		}
		if kind == attendance.OutcomeAccepted {
			return nil // The committed answer is visible through the public redraw.
		}
		return new(ui.CommandOutcomeMessage(kind))
	case ui.CustomActionAskAbsent:
		return r.commandMessage(ctx, in, ui.AbsentOutcomeMessage, func(txCtx context.Context, now time.Time) (attendance.CommandOutcome, error) {
			return r.engine.store.ConfirmAbsent(txCtx, now, attendance.ConfirmAbsentInput{SessionLegacyID: id, Actor: actor})
		})
	case ui.CustomActionCancel:
		return r.commandMessage(ctx, in, ui.CancelOutcomeMessage, func(txCtx context.Context, now time.Time) (attendance.CommandOutcome, error) {
			return r.engine.store.ConfirmCancel(txCtx, now, attendance.ConfirmCancelInput{SessionLegacyID: id, Actor: actor})
		})
	case ui.CustomActionCancelWeek:
		return r.commandMessage(ctx, in, ui.CancelWeekOutcomeMessage, func(txCtx context.Context, now time.Time) (attendance.CommandOutcome, error) {
			return r.engine.store.ConfirmCancelWeek(txCtx, now, attendance.ConfirmCancelWeekInput{WeekKey: action.WeekKey, Actor: actor})
		})
	default:
		return new(r.rejection(ctx, in, ui.RejectInvalidButton))
	}
}

func (r *router) loadActiveForPreview(ctx context.Context, in discord.Interaction) (*attendance.Session, time.Time, *discord.Message) {
	now := r.engine.snapshotNow()
	session, err := r.reads.LoadActiveSession(ctx)
	if err != nil {
		r.log.WarnContext(ctx, "confirmation preview failed", slog.Any("interaction", in), slog.Any("error", err))
		return nil, time.Time{}, new(ui.ReadFailedMessage())
	}
	return session, now, nil
}

func (r *router) previewAbsent(ctx context.Context, in discord.Interaction, legacyID string) discord.Message {
	session, now, errMsg := r.loadActiveForPreview(ctx, in)
	if errMsg != nil {
		return *errMsg
	}
	if session == nil || session.LegacyID != legacyID {
		return ui.AbsentOutcomeMessage(attendance.OutcomeRejectedNotFound)
	}
	if k := session.CheckAnswer(now, in.MessageID); k != attendance.OutcomeAccepted {
		return ui.AbsentOutcomeMessage(k)
	}
	return ui.AbsentConfirmDialog(*session)
}

func (r *router) previewCancel(ctx context.Context, in discord.Interaction) discord.Message {
	session, now, errMsg := r.loadActiveForPreview(ctx, in)
	if errMsg != nil {
		return *errMsg
	}
	if session == nil {
		return ui.CancelOutcomeMessage(attendance.OutcomeRejectedNotFound)
	}
	if k := session.CheckCancel(now); k != attendance.OutcomeAccepted {
		return ui.CancelOutcomeMessage(k)
	}
	return ui.CancelConfirmDialog(*session)
}

func (r *router) previewCancelWeek(ctx context.Context, in discord.Interaction) discord.Message {
	week := attendance.WeekKeyFromTime(r.engine.snapshotNow())
	schedule, err := r.reads.LoadWeeklySchedule(ctx, week)
	if err != nil {
		r.log.WarnContext(ctx, "weekly confirmation preview failed", slog.Any("interaction", in), slog.Any("error", err))
		return ui.ReadFailedMessage()
	}
	if kind := schedule.CheckCancelWeek(); kind != attendance.OutcomeAccepted {
		return ui.CancelWeekOutcomeMessage(kind)
	}
	nonce, err := uuid.NewRandom()
	if err != nil {
		r.log.WarnContext(ctx, "weekly confirmation nonce failed", slog.Any("interaction", in))
		return ui.ReadFailedMessage()
	}
	return ui.CancelWeekConfirmDialog(week, nonce.String())
}

func (r *router) commandMessage(ctx context.Context, in discord.Interaction, render func(attendance.OutcomeKind) discord.Message,
	exec func(context.Context, time.Time) (attendance.CommandOutcome, error),
) *discord.Message {
	kind, errMsg := r.runCommand(ctx, in, exec)
	if errMsg != nil {
		return errMsg
	}
	return new(render(kind))
}

func (r *router) runCommand(ctx context.Context, in discord.Interaction, exec func(context.Context, time.Time) (attendance.CommandOutcome, error)) (attendance.OutcomeKind, *discord.Message) {
	result, queued, draining := r.engine.Enqueue(exec)
	if draining {
		return "", new(ui.TryAgainLaterMessage())
	}
	if !queued {
		return "", new(ui.BusyMessage())
	}
	reply := waitCommandReply(result, r.engine.Done(), r.opts.InteractionWaitTimeout)
	if reply.busy {
		return "", new(ui.BusyMessage())
	}
	if reply.restarting {
		return "", new(ui.TryAgainLaterMessage())
	}
	if reply.err != nil {
		r.log.WarnContext(ctx, "command outcome uncertain", slog.Any("interaction", in), slog.Any("error", reply.err))
		return "", new(ui.UncertainOutcomeMessage())
	}
	memberNo, _ := r.opts.Roster.MemberIndex(attendance.MemberID(in.UserID))
	r.log.InfoContext(ctx, "attendance command processed", slog.Int("member_no", memberNo), slog.String("outcome", string(reply.outcome.Kind)))
	return reply.outcome.Kind, nil
}

func (r *router) entryRejection(in discord.Interaction) ui.RejectReason {
	switch {
	case in.GuildID != r.opts.GuildID:
		return ui.RejectWrongGuild
	case in.ChannelID != r.opts.ChannelID:
		return ui.RejectWrongChannel
	}
	if _, ok := r.opts.Roster.MemberIndex(attendance.MemberID(in.UserID)); !ok {
		return ui.RejectNotMember
	}
	return ""
}

func (r *router) rejection(ctx context.Context, in discord.Interaction, reason ui.RejectReason) discord.Message {
	r.log.InfoContext(ctx, "interaction rejected", slog.Any("interaction", in), slog.String("reason", string(reason)))
	return ui.RejectMessage(reason)
}

func (r *router) statusReply(ctx context.Context, in discord.Interaction) discord.Message {
	now := r.engine.snapshotNow()
	snap, err := r.reads.LoadStatusSnapshot(ctx, attendance.WeekKeyFromTime(now))
	if err != nil {
		r.log.WarnContext(ctx, "status snapshot failed", slog.Any("interaction", in), slog.Any("error", err))
		return ui.ReadFailedMessage()
	}
	r.logHealth(ctx, in)
	return ui.RenderStatus(now, snap, r.opts.Roster)
}

// logHealth samples only the metrics included in the status log.
func (r *router) logHealth(ctx context.Context, in discord.Interaction) {
	if !r.log.Enabled(ctx, slog.LevelInfo) {
		return
	}
	heap := [...]metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	metrics.Read(heap[:])
	failures, lastSuccess := r.engine.Health()
	db := r.reads.Stats()
	memberNo, _ := r.opts.Roster.MemberIndex(attendance.MemberID(in.UserID))
	r.log.InfoContext(ctx, "status served",
		slog.Int("member_no", memberNo),
		slog.Int64("engine_consecutive_failures", failures),
		slog.Time("engine_last_success", lastSuccess),
		slog.Uint64("heap_alloc_bytes", heap[0].Value.Uint64()),
		slog.Int("db_open_connections", db.OpenConnections),
		slog.Int("db_in_use", db.InUse),
		slog.Int64("db_wait_count", db.WaitCount),
	)
}

// waitCommandReply waits for an already-enqueued command result without
// aborting prematurely on stopCh. When engineDone fires simultaneously with
// replyCh, replyCh is drained non-blockingly so committed results are never lost.
func waitCommandReply(replyCh <-chan commandReply, engineDone <-chan struct{}, waitTimeout time.Duration) commandReply {
	timer := time.NewTimer(waitTimeout)
	defer timer.Stop()

	select {
	case res := <-replyCh:
		return res
	case <-engineDone:
		select {
		case res := <-replyCh:
			return res
		default:
			return commandReply{restarting: true}
		}
	case <-timer.C:
		select {
		case res := <-replyCh:
			return res
		default:
			return commandReply{err: context.DeadlineExceeded}
		}
	}
}
