package bot

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"momo-summit/internal/attendance"
	"momo-summit/internal/discord"
	"momo-summit/internal/ui"
)

type renderer struct {
	reads        ReadStore
	dc           DiscordClient
	roster       attendance.Roster
	sendTimeout  time.Duration
	maxRetrySpan time.Duration
	now          func() time.Time
	log          *slog.Logger

	mu       sync.Mutex
	dirty    map[attendance.SessionID]time.Time // first failure time; zero when fresh
	notifyCh chan struct{}
	done     chan struct{}
}

func newRenderer(reads ReadStore, dc DiscordClient, opts Options) *renderer {
	return &renderer{
		reads:        reads,
		dc:           dc,
		roster:       opts.Roster,
		sendTimeout:  opts.DiscordSendTimeout,
		maxRetrySpan: opts.RendererMaxRetrySpan,
		now:          opts.Clock,
		log:          opts.Logger.With(slog.String("component", "renderer")),
		dirty:        make(map[attendance.SessionID]time.Time),
		notifyCh:     make(chan struct{}, 1),
		done:         make(chan struct{}),
	}
}

func (r *renderer) MarkDirty(id attendance.SessionID) {
	if id == "" {
		return
	}
	r.mu.Lock()
	r.dirty[id] = time.Time{}
	r.mu.Unlock()

	select {
	case r.notifyCh <- struct{}{}:
	default:
	}
}

func (r *renderer) Done() <-chan struct{} {
	return r.done
}

func (r *renderer) Run(workCtx context.Context, stopCh <-chan struct{}) {
	defer close(r.done)

	retryTimer := time.NewTimer(time.Hour)
	retryTimer.Stop()
	defer retryTimer.Stop()

	for {
		select {
		case <-stopCh:
			// Flush current dirty set at most once during drain.
			r.flushOnce(workCtx, true)
			return
		case <-r.notifyCh:
			if retryAfter := r.flushOnce(workCtx, false); retryAfter > 0 {
				retryTimer.Reset(retryAfter)
			}
		case <-retryTimer.C:
			if retryAfter := r.flushOnce(workCtx, false); retryAfter > 0 {
				retryTimer.Reset(retryAfter)
			}
		}
	}
}

type dirtyEntry struct {
	id        attendance.SessionID
	firstFail time.Time
}

func (r *renderer) flushOnce(workCtx context.Context, draining bool) (nextRetry time.Duration) {
	defer func() {
		if rec := recover(); rec != nil {
			r.log.ErrorContext(workCtx, "renderer panic recovered")
		}
	}()

	entries := r.takeDirtyBatch()
	for _, entry := range entries {
		if err := r.renderOne(workCtx, entry.id); err != nil {
			if draining || isPermanentEditError(err) {
				r.log.WarnContext(workCtx, "public message edit failed",
					slog.String("session_id", string(entry.id)),
					slog.Any("error", err),
				)
				continue
			}
			delay := r.scheduleRetry(entry.id, entry.firstFail)
			if delay > 0 && (nextRetry == 0 || delay < nextRetry) {
				nextRetry = delay
			}
		}
	}
	return nextRetry
}

func (r *renderer) takeDirtyBatch() []dirtyEntry {
	r.mu.Lock()
	defer r.mu.Unlock()

	entries := make([]dirtyEntry, 0, len(r.dirty))
	for id, firstFail := range r.dirty {
		entries = append(entries, dirtyEntry{id: id, firstFail: firstFail})
		delete(r.dirty, id)
	}
	return entries
}

func (r *renderer) scheduleRetry(id attendance.SessionID, prevFirstFail time.Time) time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()

	now := r.now()
	firstFail := prevFirstFail
	if firstFail.IsZero() {
		firstFail = now
	}
	if now.Sub(firstFail) >= r.maxRetrySpan {
		return 0
	}
	// Preserve a newer MarkDirty reset if another update arrived while editing.
	if existing, exists := r.dirty[id]; !exists || !existing.IsZero() {
		r.dirty[id] = firstFail
	}
	return JitteredBackoff(2*time.Second, 3*time.Minute, 1, 0)
}

func (r *renderer) renderOne(workCtx context.Context, id attendance.SessionID) error {
	view, ok, err := r.reads.LoadSessionView(workCtx, id)
	if err != nil || !ok || view.Session.AskMessageID == "" {
		return err
	}
	editCtx, cancel := context.WithTimeout(workCtx, r.sendTimeout)
	defer cancel()
	msg := ui.RenderAskMessage(view, r.roster)
	return r.dc.EditChannelMessage(editCtx, view.Session.AskMessageID, msg)
}

func isPermanentEditError(err error) bool {
	if dErr, ok := errors.AsType[*discord.Error](err); ok {
		return dErr.HTTPStatus == http.StatusForbidden ||
			dErr.HTTPStatus == http.StatusNotFound ||
			dErr.Kind == discord.ErrorKindPermanent
	}
	return false
}
