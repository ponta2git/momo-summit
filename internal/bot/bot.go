package bot

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"momo-summit/internal/attendance"
	"momo-summit/internal/discord"
	"momo-summit/internal/ui"
)

// Bot coordinates the runtime lifecycle (renderer, single-writer engine,
// Gateway connection, optional command sync retry, and bounded graceful drain).
type Bot struct {
	engine *engine
	rend   *renderer
	router *router
	dc     DiscordClient
	opts   Options
	phase  atomic.Int32
	log    *slog.Logger
}

// New constructs a Bot from already-verified persistence and Discord adapters.
func New(store EngineStore, reads ReadStore, dc DiscordClient, opts Options) *Bot {
	if opts.Clock == nil {
		opts.Clock = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}

	b := &Bot{
		dc:   dc,
		opts: opts,
		log:  opts.Logger.With(slog.String("component", "bot")),
	}
	b.phase.Store(int32(phaseStarting))
	b.rend = newRenderer(reads, dc, opts)
	b.engine = newEngine(store, dc, b.rend, opts)
	b.router = newRouter(reads, b.engine, dc, &b.phase, opts)
	return b
}

// Run runs the bot until signalCtx is cancelled or a fatal Discord precondition
// error (such as a non-reconnectable Gateway close code) triggers drain and exit.
func (b *Bot) Run(signalCtx context.Context, startupTargets []attendance.SessionID) error {
	workCtx, cancelWork := context.WithCancel(context.WithoutCancel(signalCtx))
	defer cancelWork()

	stopCh := b.engine.stopCh
	var stopOnce sync.Once
	triggerStop := func() {
		stopOnce.Do(func() {
			b.phase.Store(int32(phaseDraining))
			b.dc.StopIdentify(workCtx)
			close(stopCh)
		})
	}

	fatalCh := make(chan error, 1)
	reportFatal := func(err error) {
		if err == nil {
			return
		}
		select {
		case fatalCh <- err:
		default:
		}
		triggerStop()
	}

	for _, id := range startupTargets {
		b.rend.MarkDirty(id)
	}

	var handlers interactionHandlers

	// Start renderer and engine before opening Gateway so overdue deadlines and
	// outbox delivery proceed independently of Gateway availability.
	go b.rend.Run(workCtx, stopCh)
	go b.engine.Run(workCtx, func() {
		if b.phase.CompareAndSwap(int32(phaseStarting), int32(phaseReady)) {
			b.log.InfoContext(workCtx, "bot ready")
		}
	})

	// Optional background command sync retry when initial preflight sync hit a transient error.
	if b.opts.CommandSyncPending {
		go b.retryCommandSync(workCtx, stopCh, reportFatal)
	}

	// Open Gateway once in a dedicated goroutine; disgo handles transient reconnects internally.
	gwCtx, cancelGW := context.WithCancel(signalCtx)
	defer cancelGW()

	go func() {
		err := b.dc.OpenGateway(
			gwCtx,
			func(_ context.Context, in discord.Interaction) {
				handlers.start(func() {
					b.router.HandleInteraction(workCtx, in)
				})
			},
			reportFatal,
		)
		if err != nil && errors.Is(err, discord.ErrPrecondition) {
			reportFatal(err)
		}
	}()

	var fatalErr error
	select {
	case <-signalCtx.Done():
		b.log.InfoContext(workCtx, "shutdown signal received")
		triggerStop()
	case fatalErr = <-fatalCh:
		b.log.ErrorContext(workCtx, "fatal discord precondition detected; draining", slog.Any("error", fatalErr))
		triggerStop()
	}
	cancelGW()

	b.awaitDrain(workCtx, cancelWork, &handlers)

	// Close Gateway after drain so in-flight responses finish cleanly.
	b.dc.CloseGateway(context.WithoutCancel(workCtx))
	return fatalErr
}

// awaitDrain waits for the engine, the renderer and the interaction handlers
// to finish. Work still running after ShutdownGrace is cancelled through
// cancelWork and given ShutdownCancelWait more before shutdown goes on.
func (b *Bot) awaitDrain(ctx context.Context, cancelWork context.CancelFunc, handlers *interactionHandlers) {
	drained := make(chan struct{})
	go func() {
		<-b.engine.Done()
		<-b.rend.Done()
		handlers.drain()
		close(drained)
	}()

	if closedWithin(drained, b.opts.ShutdownGrace) {
		return
	}
	b.log.WarnContext(ctx, "shutdown grace elapsed; cancelling remaining work")
	cancelWork()
	if !closedWithin(drained, b.opts.ShutdownCancelWait) {
		b.log.WarnContext(ctx, "forced drain timeout exceeded")
	}
}

// closedWithin reports whether done is closed within d.
func closedWithin(done <-chan struct{}, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

// interactionHandlers tracks active interaction goroutines while the Gateway
// stays open during drain. Closing admission under mu before wg.Wait avoids
// racing WaitGroup.Add with WaitGroup.Wait and keeps drain bounded.
type interactionHandlers struct {
	mu     sync.Mutex
	closed bool
	wg     sync.WaitGroup
}

func (h *interactionHandlers) start(handle func()) {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.wg.Add(1)
	h.mu.Unlock()
	go func() {
		defer h.wg.Done()
		handle()
	}()
}

// drain stops admitting new handlers and waits for already-started ones to finish.
func (h *interactionHandlers) drain() {
	h.mu.Lock()
	h.closed = true
	h.mu.Unlock()
	h.wg.Wait()
}

func (b *Bot) retryCommandSync(workCtx context.Context, stopCh <-chan struct{}, reportFatal func(error)) {
	defs := ui.SlashCommands()
	for attempt := 1; ; attempt++ {
		delay := JitteredBackoff(b.opts.LoopBackoffInitial, b.opts.LoopBackoffMax, attempt, 0)
		timer := time.NewTimer(delay)
		select {
		case <-stopCh:
			timer.Stop()
			return
		case <-timer.C:
		}

		syncCtx, cancel := context.WithTimeout(workCtx, b.opts.DiscordSendTimeout)
		err := b.dc.SyncCommands(syncCtx, b.opts.ApplicationID, defs)
		cancel()
		if err == nil {
			b.log.InfoContext(workCtx, "background slash command sync completed")
			return
		}
		if errors.Is(err, discord.ErrPrecondition) {
			reportFatal(err)
			return
		}
		b.log.WarnContext(workCtx, "background slash command sync failed; retrying", slog.Any("error", err))
	}
}
