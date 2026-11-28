package bot

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	"momo-summit/internal/attendance"
)

type commandReply struct {
	outcome    attendance.CommandOutcome
	restarting bool
	err        error
}

type engineCommand struct {
	deadline time.Time
	exec     func(ctx context.Context, now time.Time) (attendance.CommandOutcome, error)
	replyCh  chan commandReply
}

type pendingConfirmation struct {
	confirm attendance.DeliveryConfirm
}

type engine struct {
	store    EngineStore
	dc       DiscordClient
	renderer *renderer
	opts     Options
	log      *slog.Logger

	cmdCh  chan engineCommand
	wakeCh chan struct{}
	done   chan struct{}

	consecutiveFailures atomic.Int64
	lastSuccessUnixNano atomic.Int64
}

func newEngine(store EngineStore, dc DiscordClient, rend *renderer, opts Options) *engine {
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

// Enqueue submits a write command without blocking. Returns (replyCh, accepted, draining).
func (e *engine) Enqueue(
	stopCh <-chan struct{},
	exec func(ctx context.Context, now time.Time) (attendance.CommandOutcome, error),
) (<-chan commandReply, bool, bool) {
	replyCh := make(chan commandReply, 1)
	cmd := engineCommand{
		deadline: e.opts.Clock().Add(e.opts.CommandEnqueueDeadline),
		exec:     exec,
		replyCh:  replyCh,
	}

	select {
	case <-stopCh:
		return nil, false, true
	default:
	}

	select {
	case e.cmdCh <- cmd:
		return replyCh, true, false
	case <-stopCh:
		return nil, false, true
	default:
		return nil, false, false
	}
}

// Run owns the single-writer loop, single time.Timer, and 1-unit-at-a-time
// outbox delivery until stopCh closes.
func (e *engine) Run(workCtx context.Context, stopCh <-chan struct{}, onReady func()) {
	defer close(e.done)

	timer := time.NewTimer(0)
	defer timer.Stop()

	var (
		pending     *pendingConfirmation
		wakeAt      time.Time
		readyCalled bool
	)

	defer func() {
		// On drain, attempt one final confirmation if a Discord send already succeeded.
		if pending != nil {
			now := e.snapshotNow()
			if _, err := e.store.CompleteDelivery(workCtx, now, pending.confirm); err != nil {
				e.log.WarnContext(workCtx, "pending delivery confirmation lost during drain",
					slog.String("notification_id", pending.confirm.NotificationID),
					slog.String("message_id", pending.confirm.MessageID),
					slog.Any("error", err),
				)
			}
		}
		e.drainQueuedCommands()
	}()

	for {
		select {
		case <-stopCh:
			return
		case cmd := <-e.cmdCh:
			e.runSingleCommand(workCtx, cmd)
			continue
		case <-e.wakeCh:
		case <-timer.C:
			if now := e.opts.Clock(); !wakeAt.IsZero() && now.Before(wakeAt) {
				timer.Reset(min(wakeAt.Sub(now), e.opts.MaxSleep))
				continue
			}
		}

		next, becameReady, err := e.runCycle(workCtx, stopCh, &pending)
		if becameReady && !readyCalled {
			readyCalled = true
			if onReady != nil {
				onReady()
			}
		}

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
			now := e.opts.Clock()
			if !next.After(now) {
				// Prevent tight spin-loop against Neon when no progress occurred.
				next = now.Add(e.opts.LoopBackoffInitial)
			}
			wakeAt = next
		}

		timer.Reset(min(max(wakeAt.Sub(e.opts.Clock()), 0), e.opts.MaxSleep))
	}
}

func (e *engine) runCycle(
	workCtx context.Context,
	stopCh <-chan struct{},
	pending **pendingConfirmation,
) (nextWake time.Time, initialDueReady bool, retErr error) {
	defer func() {
		if rec := recover(); rec != nil {
			e.log.ErrorContext(workCtx, "engine cycle panic recovered")
			retErr = context.Canceled
		}
	}()

	// Phase 1: confirmPending (highest priority; blocks deliverHead while set).
	if *pending != nil {
		if err := e.confirmPendingUnit(workCtx, pending); err != nil {
			return time.Time{}, false, err
		}
	}

	// Yield to stopCh or queued user command after each unit.
	if e.processOneQueuedOrStop(workCtx, stopCh) {
		return e.opts.Clock(), false, nil
	}

	// Phase 2: processDue.
	dueOut, err := e.store.ProcessDue(workCtx, e.snapshotNow())
	if err != nil {
		return time.Time{}, false, err
	}
	for _, id := range dueOut.DirtySessionIDs {
		e.renderer.MarkDirty(id)
	}

	if e.processOneQueuedOrStop(workCtx, stopCh) {
		return e.opts.Clock(), false, nil
	}

	// Phase 3: ensureWeeklyAsk (+ batched weekly purge when created).
	weeklyOut, err := e.store.EnsureWeeklyAsk(workCtx, e.snapshotNow())
	if err != nil {
		return time.Time{}, false, err
	}
	if weeklyOut.Kind == attendance.WeeklyAskCreated {
		e.renderer.MarkDirty(weeklyOut.SessionID)
		if !e.processOneQueuedOrStop(workCtx, stopCh) {
			if _, purgeErr := e.store.PurgeHistory(workCtx, e.snapshotNow(), e.opts.PurgeBatchLimit); purgeErr != nil {
				e.log.WarnContext(workCtx, "weekly history purge failed", slog.Any("error", purgeErr))
			}
		}
	}
	initialDueReady = true

	if e.processOneQueuedOrStop(workCtx, stopCh) {
		return e.opts.Clock(), initialDueReady, nil
	}

	// Phase 4: deliverHead (only when no pending confirmation and not draining).
	if *pending == nil && !isClosed(stopCh) {
		if err := e.deliverHeadUnit(workCtx, pending); err != nil {
			return time.Time{}, initialDueReady, err
		}
	}

	// Phase 5: scheduleNextWake.
	nextWake, err = e.store.NextWake(workCtx, e.snapshotNow())
	if err != nil {
		return time.Time{}, initialDueReady, err
	}
	return nextWake, initialDueReady, nil
}

func (e *engine) confirmPendingUnit(workCtx context.Context, pending **pendingConfirmation) error {
	out, err := e.store.CompleteDelivery(workCtx, e.snapshotNow(), (*pending).confirm)
	if err != nil {
		return err
	}
	if out.DirtySessionID != "" {
		e.renderer.MarkDirty(out.DirtySessionID)
	}
	*pending = nil
	return nil
}

func (e *engine) deliverHeadUnit(workCtx context.Context, _ **pendingConfirmation) error {
	item, ok, err := e.store.PeekHeadPending(workCtx)
	if err != nil || !ok {
		return err
	}
	if item.NextAttemptAt.After(e.snapshotNow()) {
		// Head-of-line backoff: never overtake a waiting notification.
		return nil
	}
	// Feature PR wires payload decoding, reminder expiry cancellation,
	// single-attempt REST SendChannelMessage, CompleteDelivery / FailDelivery.
	return nil
}

func (e *engine) processOneQueuedOrStop(workCtx context.Context, stopCh <-chan struct{}) bool {
	select {
	case <-stopCh:
		return true
	case cmd := <-e.cmdCh:
		e.runSingleCommand(workCtx, cmd)
		return true
	default:
		return false
	}
}

func (e *engine) runSingleCommand(workCtx context.Context, cmd engineCommand) {
	now := e.snapshotNow()
	if now.After(cmd.deadline) {
		sendNonBlocking(cmd.replyCh, commandReply{err: context.DeadlineExceeded})
		return
	}
	out, err := cmd.exec(workCtx, now)
	// Per docs/contracts.md: request scheduler wake-up BEFORE public message editing.
	e.Wake()
	for _, id := range out.DirtySessionIDs {
		e.renderer.MarkDirty(id)
	}
	sendNonBlocking(cmd.replyCh, commandReply{outcome: out, err: err})
}

func (e *engine) drainQueuedCommands() {
	for {
		select {
		case cmd := <-e.cmdCh:
			sendNonBlocking(cmd.replyCh, commandReply{restarting: true})
		default:
			return
		}
	}
}

func (e *engine) snapshotNow() time.Time {
	return e.opts.Clock().In(attendance.JST).Truncate(time.Microsecond)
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
