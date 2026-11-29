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
// Gateway connection, optional command sync retry, and 27-second graceful drain).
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

	stopCh := make(chan struct{})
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
	go b.engine.Run(workCtx, stopCh, func() {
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

	// Drain within ShutdownGrace (18s), then force-cancel workCtx and wait ShutdownCancelWait (3s).
	drained := make(chan struct{})
	go func() {
		<-b.engine.Done()
		<-b.rend.Done()
		<-handlers.drain()
		close(drained)
	}()

	graceTimer := time.NewTimer(b.opts.ShutdownGrace)
	select {
	case <-drained:
		graceTimer.Stop()
	case <-graceTimer.C:
		b.log.WarnContext(workCtx, "shutdown grace elapsed; cancelling remaining work")
		cancelWork()
		cancelTimer := time.NewTimer(b.opts.ShutdownCancelWait)
		select {
		case <-drained:
			cancelTimer.Stop()
		case <-cancelTimer.C:
			b.log.WarnContext(workCtx, "forced drain timeout exceeded")
		}
	}

	// Close Gateway after drain so in-flight responses finish cleanly.
	b.dc.CloseGateway(context.WithoutCancel(workCtx))
	return fatalErr
}

// The Gateway stays open during drain. It may deliver another interaction as
// the last handler finishes. Close admission and signal completion together.
type interactionHandlers struct {
	mu      sync.Mutex
	active  int
	drained chan struct{}
}

func (h *interactionHandlers) start(handle func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.drained != nil && h.active == 0 {
		return
	}
	h.active++
	go func() {
		defer h.finish()
		handle()
	}()
}

func (h *interactionHandlers) finish() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.active--
	if h.active == 0 && h.drained != nil {
		close(h.drained)
	}
}

// drain is called once, after the engine and renderer have stopped.
func (h *interactionHandlers) drain() <-chan struct{} {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.drained = make(chan struct{})
	if h.active == 0 {
		close(h.drained)
	}
	return h.drained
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
