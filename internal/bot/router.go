package bot

import (
	"context"
	"log/slog"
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

	if !r.passEntryValidation(in) {
		return
	}
	if _, err := ui.ParseCustomID(in.CustomID); err != nil {
		return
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

	if !r.passEntryValidation(in) {
		return
	}
}

func (r *router) passEntryValidation(in discord.Interaction) bool {
	if in.GuildID != r.opts.GuildID || in.ChannelID != r.opts.ChannelID {
		return false
	}
	_, ok := r.opts.Roster.MemberIndex(attendance.MemberID(in.UserID))
	return ok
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
