package bot

import (
	"context"
	"log/slog"
	"net/http"
	"testing"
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

type editFailure struct {
	fakeDiscord
	err error
}

func (d *editFailure) EditChannelMessage(_ context.Context, _ string, msg discord.Message) error {
	d.record("edit", msg)
	return d.err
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
