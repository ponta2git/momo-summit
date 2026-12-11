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

// Retry bounds for a failed public message edit. RendererMaxRetrySpan limits
// how long one session keeps being retried.
const (
	renderRetryInitial = 2 * time.Second
	renderRetryMax     = 3 * time.Minute
)

type renderer struct {
	reads        ReadStore
	dc           channelEditor
	roster       attendance.Roster
	sendTimeout  time.Duration
	maxRetrySpan time.Duration
	now          func() time.Time
	log          *slog.Logger

	mu       sync.Mutex
	dirty    map[attendance.SessionID]renderRetry
	notifyCh chan struct{}
	done     chan struct{}
}

func newRenderer(reads ReadStore, dc channelEditor, opts Options) *renderer {
	return &renderer{
		reads:        reads,
		dc:           dc,
		roster:       opts.Roster,
		sendTimeout:  opts.DiscordSendTimeout,
		maxRetrySpan: opts.RendererMaxRetrySpan,
		now:          opts.Clock,
		log:          opts.Logger.With(slog.String("component", "renderer")),
		dirty:        make(map[attendance.SessionID]renderRetry),
		notifyCh:     make(chan struct{}, 1),
		done:         make(chan struct{}),
	}
}

func (r *renderer) MarkDirty(id attendance.SessionID) {
	if r == nil || id == "" {
		return
	}
	r.mu.Lock()
	_, exists := r.dirty[id]
	if !exists {
		r.dirty[id] = renderRetry{}
	}
	r.mu.Unlock()

	if !exists {
		select {
		case r.notifyCh <- struct{}{}:
		default:
		}
	}
}

func (r *renderer) Done() <-chan struct{} {
	return r.done
}

func (r *renderer) Run(workCtx context.Context, stopCh, writerDone <-chan struct{}) {
	defer close(r.done)

	retryTimer := time.NewTimer(time.Hour)
	retryTimer.Stop()
	defer retryTimer.Stop()

	for !isClosed(stopCh) {
		select {
		case <-stopCh:
			continue
		case <-r.notifyCh:
		case <-retryTimer.C:
		}
		r.flushOnce(workCtx, false)
		if next := r.nextRetry(); !next.IsZero() {
			retryTimer.Reset(max(next.Sub(r.now()), 0))
		} else {
			retryTimer.Stop()
		}
	}

	// The last in-flight transaction can mark a session dirty after stopCh
	// closes. Flush once the writer has published all its redraw requests.
	select {
	case <-writerDone:
		r.flushOnce(workCtx, true)
	case <-workCtx.Done():
	}
}

type renderRetry struct {
	firstFail time.Time
	next      time.Time
	attempt   int
}

func (r *renderer) flushOnce(ctx context.Context, draining bool) {
	for id, retry := range r.takeDue(r.now(), draining) {
		err := r.renderOne(ctx, id)
		if err == nil {
			continue
		}
		r.log.WarnContext(ctx, "public message edit failed", slog.String("session_id", string(id)), slog.Any("error", err))
		if draining || isPermanentEditError(err) {
			continue
		}
		now := r.now()
		if retry.attempt == 0 {
			retry.firstFail = now
		}
		retry.attempt++
		var retryAfter time.Duration
		if de, ok := errors.AsType[*discord.Error](err); ok {
			retryAfter = de.RetryAfter
		}
		retry.next = now.Add(JitteredBackoff(renderRetryInitial, renderRetryMax, retry.attempt, retryAfter))
		if retry.next.Sub(retry.firstFail) <= r.maxRetrySpan {
			// An answer committed during PATCH shares this retry. renderOne
			// always reloads the current state, including that answer.
			r.mu.Lock()
			r.dirty[id] = retry
			r.mu.Unlock()
		}
	}
}

func (r *renderer) takeDue(now time.Time, draining bool) map[attendance.SessionID]renderRetry {
	r.mu.Lock()
	defer r.mu.Unlock()

	batch := make(map[attendance.SessionID]renderRetry, len(r.dirty))
	for id, retry := range r.dirty {
		if draining || !retry.next.After(now) {
			batch[id] = retry
			delete(r.dirty, id)
		}
	}
	return batch
}

func (r *renderer) nextRetry() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()

	var next time.Time
	for _, retry := range r.dirty {
		if !retry.next.IsZero() && (next.IsZero() || retry.next.Before(next)) {
			next = retry.next
		}
	}
	return next
}

func (r *renderer) renderOne(workCtx context.Context, id attendance.SessionID) (err error) {
	// Keep an adapter or rendering panic within this session's retry budget.
	defer func() {
		if recover() != nil {
			err = errors.New("public message render panicked")
		}
	}()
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
