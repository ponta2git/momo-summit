package bot

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"momo-summit/internal/attendance"
	"momo-summit/internal/discord"
)

type renderReads struct {
	fakeReads
	view attendance.SessionView
}

func (s *renderReads) LoadSessionView(context.Context, attendance.SessionID) (attendance.SessionView, bool, error) {
	s.reads.Add(1)
	return s.view, true, nil
}

type panicFirstRenderReads struct {
	renderReads
	requests []attendance.SessionID
}

func (s *panicFirstRenderReads) LoadSessionView(ctx context.Context, id attendance.SessionID) (attendance.SessionView, bool, error) {
	s.requests = append(s.requests, id)
	if len(s.requests) == 1 {
		panic("private-fake-value")
	}
	return s.renderReads.LoadSessionView(ctx, id)
}

func TestRendererRetriesOnlyPanickedSession(t *testing.T) {
	t.Parallel()
	now := testNow
	var logs bytes.Buffer
	dc := &fakeDiscord{}
	reads := &panicFirstRenderReads{}
	reads.view.Session = attendance.Session{
		AskMessageID: "1", LegacyID: testSessionID, Status: attendance.StatusCompleted,
		CandidateDate: attendance.DateFromTime(now),
	}
	r := newRenderer(reads, dc, Options{
		Roster: testRoster(), Logger: slog.New(slog.NewTextHandler(&logs, nil)), Clock: func() time.Time { return now },
		DiscordSendTimeout: time.Second, RendererMaxRetrySpan: time.Minute,
	})
	r.MarkDirty(testSessionID)
	r.MarkDirty("22222222-3333-4444-8555-666666666666")
	r.flushOnce(t.Context(), false)
	if len(reads.requests) != 2 || reads.requests[0] == reads.requests[1] || len(dc.recorded()) != 1 {
		t.Fatalf("one panic must allow the other edit to finish: reads=%v edits=%d", reads.requests, len(dc.recorded()))
	}
	if strings.Contains(logs.String(), "private-fake-value") {
		t.Fatal("log exposed the panic value")
	}
	next := r.nextRetry()
	if !next.After(now) {
		t.Fatalf("expected a scheduled retry, got %v", next)
	}
	now = next
	r.flushOnce(t.Context(), false)
	if len(reads.requests) != 3 || reads.requests[2] != reads.requests[0] || len(dc.recorded()) != 2 || !r.nextRetry().IsZero() {
		t.Fatalf("expected only the failed session to be retried: reads=%v edits=%d next=%v", reads.requests, len(dc.recorded()), r.nextRetry())
	}
}

type editFailure struct {
	fakeDiscord
	err error
}

func (d *editFailure) EditChannelMessage(_ context.Context, _ string, msg discord.Message) error {
	d.record("edit", msg)
	return d.err
}

func TestRendererForcedDrainReleasesWaitForWriter(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRenderer(&fakeReads{}, &fakeDiscord{}, Options{Logger: slog.New(slog.DiscardHandler), Clock: time.Now})
		stop, writerDone := make(chan struct{}), make(chan struct{})
		close(stop)
		workCtx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go r.Run(workCtx, stop, writerDone)
		synctest.Wait()
		if isClosed(r.Done()) {
			t.Fatal("renderer exited before the writer finished")
		}
		cancel()
		<-r.Done()
	})
}

func TestRendererCoalescesChangesAcrossBackoff(t *testing.T) {
	t.Parallel()
	now := testNow
	reads := &renderReads{view: attendance.SessionView{Session: attendance.Session{
		AskMessageID: "1", Status: attendance.StatusAsking, LegacyID: testSessionID, CandidateDate: attendance.DateFromTime(now),
	}}}
	dc := &editFailure{err: &discord.Error{Kind: discord.ErrorKindRateLimited, RetryAfter: time.Minute}}
	r := newRenderer(reads, dc, Options{
		Roster: testRoster(), Clock: func() time.Time { return now }, Logger: slog.New(slog.DiscardHandler),
		RendererMaxRetrySpan: 3 * time.Minute, DiscordSendTimeout: time.Second,
	})
	r.MarkDirty(testSessionID)
	r.flushOnce(t.Context(), false)
	next := r.nextRetry()
	if !next.Equal(now.Add(time.Minute)) {
		t.Fatalf("retry = %v, want delay from Discord", next)
	}
	r.MarkDirty(testSessionID)
	r.MarkDirty(testSessionID)
	r.flushOnce(t.Context(), false)
	if reads.reads.Load() != 1 {
		t.Fatal("redraw bypassed backoff")
	}
	now = next
	reads.view.Session.Status = attendance.StatusCompleted
	dc.err = nil
	r.flushOnce(t.Context(), false)
	calls := dc.recorded()
	if len(calls) != 2 || !calls[1].msg.Buttons[0].Disabled || !r.nextRetry().IsZero() {
		t.Fatalf("retry failed to render latest state once: %+v", calls)
	}

	for _, err := range []*discord.Error{
		{Kind: discord.ErrorKindRateLimited, RetryAfter: 10 * time.Minute},
		{Kind: discord.ErrorKindPermanent, HTTPStatus: http.StatusNotFound},
	} {
		dc.err = err
		r.MarkDirty(testSessionID)
		r.flushOnce(t.Context(), false)
		if !r.nextRetry().IsZero() {
			t.Fatalf("unexpected retry after %v", err)
		}
	}
}
