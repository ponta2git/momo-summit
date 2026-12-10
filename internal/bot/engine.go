package bot

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"momo-summit/internal/attendance"
)

// Errors for a write command that the engine did not run.
var (
	// errBusy reports that the command could not start within
	// CommandEnqueueDeadline.
	errBusy = errors.New("write engine busy")
	// errRestarting reports that the engine stopped before running the command.
	errRestarting = errors.New("write engine stopping")
)

// commandReply carries the result of a write command. err is errBusy or
// errRestarting when the command never ran; any other error leaves its
// outcome unknown.
type commandReply struct {
	outcome attendance.CommandOutcome
	err     error
}

// writeCommand is one state change run on the engine's single write loop at
// the snapshot time now. The engine passes its own store, so no caller can
// write to the store outside that loop.
type writeCommand func(ctx context.Context, store EngineStore, now time.Time) (attendance.CommandOutcome, error)

type engineCommand struct {
	deadline time.Time
	exec     writeCommand
	replyCh  chan commandReply
}

type engine struct {
	store    EngineStore
	dc       channelSender
	renderer *renderer
	opts     Options
	log      *slog.Logger

	// Run opens admission after startup deadlines have been settled.
	onReady func()
	// A successful POST survives a failed DB commit in memory.
	pending *attendance.DeliveryConfirm
	stopCh  chan struct{}
	cmdCh   chan engineCommand
	wakeCh  chan struct{}
	done    chan struct{}

	consecutiveFailures atomic.Int64
	lastSuccessUnixNano atomic.Int64
}

func newEngine(store EngineStore, dc channelSender, rend *renderer, opts Options) *engine {
	capSize := opts.CommandQueueCap
	if capSize < 1 {
		capSize = 16
	}
	return &engine{
		store:    store,
		dc:       dc,
		renderer: rend,
		opts:     opts,
		log:      opts.Logger.With(slog.String("component", "engine")),
		stopCh:   make(chan struct{}),
		cmdCh:    make(chan engineCommand, capSize),
		wakeCh:   make(chan struct{}, 1),
		done:     make(chan struct{}),
	}
}

func (e *engine) Done() <-chan struct{} {
	return e.done
}

func (e *engine) Wake() {
	select {
	case e.wakeCh <- struct{}{}:
	default:
	}
}

func (e *engine) Health() (consecutiveFailures int64, lastSuccess time.Time) {
	ns := e.lastSuccessUnixNano.Load()
	if ns > 0 {
		lastSuccess = time.Unix(0, ns).In(attendance.JST)
	}
	return e.consecutiveFailures.Load(), lastSuccess
}

// Submit runs cmd on the single write loop and waits up to
// InteractionWaitTimeout for its outcome. errBusy and errRestarting mean cmd
// never ran. Any other error, including a wait that timed out, means it may
// have committed.
func (e *engine) Submit(cmd writeCommand) (attendance.CommandOutcome, error) {
	reply := waitCommandReply(e.enqueue(cmd), e.done, e.opts.InteractionWaitTimeout)
	return reply.outcome, reply.err
}

// enqueue queues cmd without blocking. A command that cannot be queued is
// answered at once on the returned channel.
func (e *engine) enqueue(exec writeCommand) <-chan commandReply {
	replyCh := make(chan commandReply, 1)
	cmd := engineCommand{
		deadline: e.opts.Clock().Add(e.opts.CommandEnqueueDeadline),
		exec:     exec,
		replyCh:  replyCh,
	}

	// Check for a stop first: with free queue space, the select below could
	// otherwise queue a command behind the drain.
	if isClosed(e.stopCh) {
		replyCh <- commandReply{err: errRestarting}
		return replyCh
	}
	select {
	case e.cmdCh <- cmd:
	case <-e.stopCh:
		replyCh <- commandReply{err: errRestarting}
	default:
		replyCh <- commandReply{err: errBusy}
	}
	return replyCh
}

// waitCommandReply waits for the reply to a queued command. A reply that
// arrives together with engineDone or the timeout still wins, so a committed
// result is never reported as lost.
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
			return commandReply{err: errRestarting}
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

// Run owns the single-writer loop, single time.Timer, and 1-unit-at-a-time
// outbox delivery until stopCh closes.
func (e *engine) Run(workCtx context.Context, onReady func()) {
	defer close(e.done)

	timer := time.NewTimer(0)
	defer timer.Stop()

	var wakeAt time.Time
	e.onReady = onReady

	defer func() {
		// On drain, attempt one final confirmation if a Discord send already succeeded.
		if pending := e.pending; pending != nil {
			if err := e.confirmPending(workCtx); err != nil {
				e.log.WarnContext(workCtx, "pending delivery confirmation lost during drain",
					slog.String("notification_id", pending.NotificationID),
					slog.String("message_id", pending.MessageID),
					slog.Any("error", err),
				)
			}
		}
		e.drainQueuedCommands()
	}()

	for !isClosed(e.stopCh) {
		// Finish binding an already-sent post before /cancel can retire its
		// outbox row. Otherwise there is no saved message ID for the redraw.
		commands := e.cmdCh
		if e.pending != nil {
			commands = nil
		}
		select {
		case <-e.stopCh:
			return
		case cmd := <-commands:
			e.runSingleCommand(workCtx, cmd)
			continue
		case <-e.wakeCh:
		case <-timer.C:
			if now := e.opts.Clock(); !wakeAt.IsZero() && now.Before(wakeAt) {
				timer.Reset(min(wakeAt.Sub(now), e.opts.MaxSleep))
				continue
			}
		}

		// Yield between delivery units even when both wake and command are ready.
		select {
		case cmd := <-commands:
			e.runSingleCommand(workCtx, cmd)
		default:
		}
		if isClosed(e.stopCh) {
			return
		}
		next, dirty, err := e.runCycle(workCtx)

		if err != nil {
			fails := e.consecutiveFailures.Add(1)
			delay := JitteredBackoff(e.opts.LoopBackoffInitial, e.opts.LoopBackoffMax, int(fails), 0)
			wakeAt = e.opts.Clock().Add(delay)
			e.log.WarnContext(workCtx, "engine cycle failed; backing off",
				slog.Int64("consecutive_failures", fails),
				slog.Int64("retry_in_ms", delay.Milliseconds()),
				slog.Any("error", err),
			)
		} else {
			e.consecutiveFailures.Store(0)
			e.lastSuccessUnixNano.Store(e.opts.Clock().UnixNano())
			wakeAt = next
		}

		timer.Reset(min(max(wakeAt.Sub(e.opts.Clock()), 0), e.opts.MaxSleep))
		for _, id := range dirty {
			e.renderer.MarkDirty(id)
		}
	}
}

// runCycle processes at most one delivery unit. Progress schedules another
// unit immediately, yielding the single writer to waiting commands in between.
func (e *engine) runCycle(ctx context.Context) (next time.Time, dirty []attendance.SessionID, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			e.log.ErrorContext(ctx, "engine cycle panic recovered")
			err = context.Canceled
		}
	}()
	if e.pending != nil {
		return time.Time{}, nil, e.confirmPending(ctx)
	}
	work, err := e.store.LoadWorkSchedule(ctx)
	if err != nil {
		return time.Time{}, nil, err
	}
	if isClosed(e.stopCh) {
		return time.Time{}, nil, nil
	}
	now := e.snapshotNow()
	due := !work.SessionAt.IsZero() && !work.SessionAt.After(now)
	if due {
		out, err := e.store.ProcessDue(ctx, now, e.opts.Roster)
		if err == nil && len(out.DirtySessionIDs) > 0 {
			e.log.InfoContext(ctx, "due session settled", slog.String("session_id", string(out.DirtySessionIDs[0])))
		}
		dirty = out.DirtySessionIDs
		if err != nil {
			return time.Time{}, dirty, err
		}
		// Weekly creation starts a separate transaction and may cross a cutoff.
		now = e.snapshotNow()
	}
	if (due || work.SessionAt.IsZero()) && attendance.InWeeklyAskWindow(now) && !isClosed(e.stopCh) {
		out, err := e.store.EnsureWeeklyAsk(ctx, now, e.opts.ChannelID)
		if err != nil {
			return time.Time{}, dirty, err
		}
		if out.Kind == attendance.WeeklyAskCreated {
			e.log.InfoContext(ctx, "weekly recruitment created", slog.String("session_id", string(out.SessionID)))
			return time.Time{}, dirty, nil
		}
	}
	if due {
		// Reload the FIFO head after settlement before attempting delivery.
		return time.Time{}, dirty, nil
	}
	// Startup accepts commands after deadline and weekly checks, even if
	// delivery is backed off or currently blocked in Discord.
	if e.onReady != nil {
		e.onReady()
		e.onReady = nil
	}
	if work.Head != nil && !work.Head.NextAttemptAt.After(now) {
		if !isClosed(e.stopCh) {
			err = e.deliver(ctx, work.Head)
		}
		return time.Time{}, nil, err
	}
	next = work.NextWake(now)
	if !next.After(now) {
		// Prevent tight spin-loop against Neon when no progress occurred.
		next = now.Add(e.opts.LoopBackoffInitial)
	}
	return next, nil, nil
}

func (e *engine) confirmPending(ctx context.Context) error {
	_, err := e.store.CompleteDelivery(ctx, e.snapshotNow(), *e.pending)
	if err == nil {
		e.pending = nil
	}
	return err
}

func (e *engine) runSingleCommand(workCtx context.Context, cmd engineCommand) {
	if isClosed(e.stopCh) {
		sendNonBlocking(cmd.replyCh, commandReply{err: errRestarting})
		return
	}
	now := e.snapshotNow()
	if now.After(cmd.deadline) {
		sendNonBlocking(cmd.replyCh, commandReply{err: errBusy})
		return
	}
	out, err := cmd.exec(workCtx, e.store, now)
	// Per docs/contracts.md: request scheduler wake-up BEFORE public message editing.
	if err != nil || out.Kind == attendance.OutcomeAccepted {
		e.Wake()
	}
	for _, id := range out.DirtySessionIDs {
		e.renderer.MarkDirty(id)
	}
	sendNonBlocking(cmd.replyCh, commandReply{outcome: out, err: err})
}

func (e *engine) drainQueuedCommands() {
	for {
		select {
		case cmd := <-e.cmdCh:
			sendNonBlocking(cmd.replyCh, commandReply{err: errRestarting})
		default:
			return
		}
	}
}

func (e *engine) snapshotNow() time.Time {
	return attendance.Snapshot(e.opts.Clock())
}

func sendNonBlocking(ch chan<- commandReply, reply commandReply) {
	select {
	case ch <- reply:
	default:
	}
}

func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}
