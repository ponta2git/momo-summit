package bot

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"momo-summit/internal/attendance"
	"momo-summit/internal/discord"
	"momo-summit/internal/postgres"
	"momo-summit/internal/postgres/pgtest"
	"momo-summit/internal/ui"
)

func integrationStore(t *testing.T) (*postgres.Store, *sql.DB) {
	t.Helper()
	url := pgtest.NewDatabase(t)
	store, err := postgres.Open(url, postgres.Options{
		MaxOpenConns: 4, ReadConcurrency: 2, StatementTimeout: 5 * time.Second,
		LockTimeout: 2 * time.Second, IdleInTxTimeout: 5 * time.Second, PeekTimeout: 2 * time.Second, TxTimeout: 8 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if _, err := store.RecoverStartup(t.Context(), testRoster(), testNow); err != nil {
		t.Fatal(err)
	}
	return store, pgtest.Open(t, url)
}

// observedDeliveryStore reports committed posts and can fail the first DB confirmation.
type observedDeliveryStore struct {
	*postgres.Store
	failFirst     bool
	confirmations int
	delivered     chan attendance.DeliveryConfirm
}

func (s *observedDeliveryStore) CompleteDelivery(ctx context.Context, now time.Time, in attendance.DeliveryConfirm) (attendance.DeliveryConfirmOutcome, error) {
	s.confirmations++
	if s.failFirst && s.confirmations == 1 {
		return attendance.DeliveryConfirmOutcome{}, errors.New("temporary DB failure")
	}
	out, err := s.Store.CompleteDelivery(ctx, now, in)
	if err == nil && out.Kind == attendance.DeliveryConfirmed {
		s.delivered <- in
	}
	return out, err
}

type attendanceDiscord struct {
	fakeDiscord
	gateway chan discord.EventHandler
	edits   chan discord.Message
}

func (f *attendanceDiscord) OpenGateway(ctx context.Context, handle discord.EventHandler, _ func(error)) error {
	f.gateway <- handle
	<-ctx.Done()
	return nil
}

func (f *attendanceDiscord) EditChannelMessage(ctx context.Context, id string, msg discord.Message) error {
	if id != "1" {
		return errors.New("edit addressed to wrong post")
	}
	select {
	case f.edits <- msg:
		return f.fakeDiscord.EditChannelMessage(ctx, id, msg)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func awaitValue[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for bot")
		var zero T
		return zero
	}
}

func TestManualAskThroughGateway(t *testing.T) {
	t.Parallel()
	store, db := integrationStore(t)
	retries := &observedDeliveryStore{Store: store, failFirst: true, delivered: make(chan attendance.DeliveryConfirm, 3)}
	dc := &attendanceDiscord{gateway: make(chan discord.EventHandler, 1), edits: make(chan discord.Message, 16)}
	// Advance from a fixed JST instant so real timers reach their scheduled retries.
	started := time.Now()
	var clockAdvance atomic.Int64
	opts := Options{
		GuildID: testGuildID, ChannelID: testChannelID, Roster: testRoster(),
		Clock: func() time.Time { return testNow.Add(time.Since(started) + time.Duration(clockAdvance.Load())) }, Logger: slog.New(slog.DiscardHandler),
		CommandEnqueueDeadline: 5 * time.Second, InteractionWaitTimeout: 6 * time.Second, DiscordAckTimeout: time.Second,
		DiscordSendTimeout: time.Second, MaxSleep: time.Hour, LoopBackoffInitial: time.Millisecond,
		LoopBackoffMax: time.Second, ShutdownGrace: 5 * time.Second, ShutdownCancelWait: time.Second,
	}
	b := New(retries, store, dc, opts)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- b.Run(ctx, nil) }()
	defer func() {
		cancel()
		if err := awaitValue(t, done); err != nil {
			t.Error(err)
		}
	}()
	handle := awaitValue(t, dc.gateway)
	deadline := time.Now().Add(5 * time.Second)
	for runtimePhase(b.phase.Load()) != phaseReady {
		if time.Now().After(deadline) {
			t.Fatal("bot did not become ready")
		}
		time.Sleep(time.Millisecond)
	}
	handle(ctx, command("ask"))
	awaitValue(t, retries.delivered)

	snap, err := store.LoadStatusSnapshot(ctx, attendance.WeekKeyFromTime(testNow))
	if err != nil || snap.ActiveSession == nil || snap.ActiveSession.Session.AskMessageID != "1" {
		t.Fatalf("missing bound post: %+v, %v", snap, err)
	}
	view := *snap.ActiveSession
	var posts []discord.Message
	for _, call := range dc.recorded() {
		if call.method == "SendChannelMessage" {
			posts = append(posts, call.msg)
		}
	}
	want := ui.RenderAskMessage(view, opts.Roster)
	var noticeID string
	var attempts int
	if err := db.QueryRowContext(ctx, `SELECT id, attempt_count FROM public.discord_notifications
 WHERE family = 'attendance' AND status = 'DELIVERED' AND delivered_at = terminal_at`).Scan(&noticeID, &attempts); err != nil {
		t.Fatal(err)
	}
	want.Nonce = attendance.DiscordNonce(noticeID)
	if !reflect.DeepEqual(posts, []discord.Message{want}) || attempts != 1 || retries.confirmations != 2 {
		t.Fatalf("sent %+v, attempts %d, DB confirmations %d", posts, attempts, retries.confirmations)
	}

	answer := func(i int, choice attendance.Choice) {
		in := button(ui.FormatAskCustomID(view.Session.LegacyID, choice))
		in.UserID, in.MessageID = string(opts.Roster.Members[i].UserID), view.Session.AskMessageID
		handle(ctx, in)
	}
	waitFooter := func(footer string) {
		t.Helper()
		for {
			if msg := awaitValue(t, dc.edits); strings.Contains(msg.Content, "いまの見込み: "+footer+" 開始") {
				return
			}
		}
	}

	var wg sync.WaitGroup
	for i, choice := range []attendance.Choice{attendance.ChoiceT2200, attendance.ChoiceT2230, attendance.ChoiceT2300, attendance.ChoiceT2330} {
		wg.Go(func() { answer(i, choice) })
	}
	wg.Wait()
	waitFooter("23:30")
	answer(3, attendance.ChoiceT2200)
	waitFooter("23:00")
	view, ok, err := store.LoadSessionView(ctx, view.Session.ID)
	if err != nil || !ok || view.Session.Status != attendance.StatusAsking || len(view.Responses) != 4 ||
		attendance.MemberChoice(view.Responses, opts.Roster.Members[3].UserID) != attendance.ChoiceT2200 {
		t.Fatalf("after overwrite: %+v, %v", view, err)
	}
	for _, call := range dc.recorded() {
		if call.method == "FollowupEphemeral" {
			t.Fatalf("successful time button sent a private reply: %+v", call)
		}
	}

	advanceTo := func(at time.Time) {
		clockAdvance.Store(int64(at.Sub(testNow)))
		b.engine.Wake()
	}
	advanceTo(view.Session.DeadlineAt)
	for {
		msg := awaitValue(t, dc.edits)
		if strings.Contains(msg.Content, "✅ みんなの回答がそろいました。23:00 開始で確定です") {
			if len(msg.Buttons) != 5 {
				t.Fatalf("closed post has %d buttons", len(msg.Buttons))
			}
			for _, button := range msg.Buttons {
				if !button.Disabled {
					t.Fatalf("closed post still accepts %s", button.Label)
				}
			}
			break
		}
	}
	if in := awaitValue(t, retries.delivered); in.IsInitialAsk {
		t.Fatal("decision bound as a recruitment post")
	}
	advanceTo(view.Session.CandidateDate.AtTime(22, 45))
	if in := awaitValue(t, retries.delivered); in.IsInitialAsk {
		t.Fatal("reminder bound as a recruitment post")
	}
	posts = nil
	for _, call := range dc.recorded() {
		if call.method == "SendChannelMessage" {
			posts = append(posts, call.msg)
		}
	}
	if len(posts) != 3 || !strings.Contains(posts[1].Content, "開催です！\n\n開始: 23:00\n回答内訳:") ||
		!strings.HasSuffix(posts[2].Content, "⏰ 15分後に開始です（23:00 開始）") {
		t.Fatalf("public posts: %+v", posts)
	}
	var heldEvents, participants int
	err = db.QueryRowContext(ctx, `
SELECT count(DISTINCT e.id), count(p.member_id)
  FROM public.held_events AS e
  JOIN public.held_event_participants AS p ON p.held_event_id = e.id
 WHERE e.session_id = $1::uuid`, string(view.Session.ID)).Scan(&heldEvents, &participants)
	if err != nil || heldEvents != 1 || participants != attendance.FixedMemberCount {
		t.Fatalf("held_events=%d participants=%d err=%v", heldEvents, participants, err)
	}
}

func TestStartupSettlesOverdueAskBeforeDelivery(t *testing.T) {
	t.Parallel()
	store, db := integrationStore(t)
	if out, err := store.Ask(t.Context(), testNow, testChannelID); err != nil || out.Kind != attendance.OutcomeAccepted {
		t.Fatalf("ask = %+v, %v", out, err)
	}
	now := attendance.DateFromTime(testNow).AtTime(21, 30)
	opts := Options{
		Roster: testRoster(), Clock: func() time.Time { return now }, Logger: slog.New(slog.DiscardHandler),
		DiscordSendTimeout: time.Second, MaxSleep: time.Hour, LoopBackoffInitial: time.Second, LoopBackoffMax: time.Second,
	}
	dc := &fakeDiscord{}
	s := &observedDeliveryStore{Store: store, delivered: make(chan attendance.DeliveryConfirm, 1)}
	e := newEngine(s, dc, newRenderer(store, dc, opts), opts)
	ready := make(chan error, 1)
	var status, reason, askStatus string
	go e.Run(t.Context(), func() {
		ready <- db.QueryRowContext(t.Context(), `
SELECT s.status, s.cancel_reason, n.status
 FROM public.sessions AS s JOIN public.discord_notifications AS n ON n.dedupe_key=s.legacy_id||':ask'`).Scan(&status, &reason, &askStatus)
	})
	defer func() {
		close(e.stopCh)
		awaitValue(t, e.Done())
	}()
	err := awaitValue(t, ready)
	if err != nil || status != "COMPLETED" || reason != "deadline_unanswered" || askStatus != "CANCELLED" {
		t.Fatalf("at ready: session %s, reason %s, ask %s, %v", status, reason, askStatus, err)
	}
	awaitValue(t, s.delivered)
	if calls := dc.recorded(); len(calls) != 1 || !strings.Contains(calls[0].msg.Content, "21:30 までに4人分の回答がそろわなかったため") {
		t.Fatalf("startup posts: %+v", calls)
	}
}
