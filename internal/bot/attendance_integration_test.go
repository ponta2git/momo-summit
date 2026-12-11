package bot

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"momo-summit/internal/attendance"
	"momo-summit/internal/discord"
	"momo-summit/internal/fieldtest"
	"momo-summit/internal/postgres"
	"momo-summit/internal/postgres/pgtest"
	"momo-summit/internal/ui"
)

func integrationStore(t *testing.T) (*postgres.Store, *sql.DB) {
	t.Helper()
	url := pgtest.NewDatabase(t)
	return openAttendanceStore(t, url, testNow), pgtest.Open(t, url)
}

func openAttendanceStore(t *testing.T, url string, now time.Time) *postgres.Store {
	t.Helper()
	store, err := postgres.Open(url, postgres.Options{
		MaxOpenConns: 4, ReadConcurrency: 2, StatementTimeout: 5 * time.Second,
		LockTimeout: 2 * time.Second, IdleInTxTimeout: 5 * time.Second, PeekTimeout: 2 * time.Second, TxTimeout: 8 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if _, err := store.RecoverStartup(t.Context(), testRoster(), now); err != nil {
		t.Fatal(err)
	}
	return store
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

type publicEdit struct {
	discord.Message
	messageID string
}

type attendanceDiscord struct {
	fakeDiscord
	gateway   chan discord.EventHandler
	edits     chan publicEdit
	postCount atomic.Int64
}

func (f *attendanceDiscord) OpenGateway(ctx context.Context, handle discord.EventHandler, _ func(error)) error {
	f.gateway <- handle
	<-ctx.Done()
	return nil
}

func (f *attendanceDiscord) SendChannelMessage(_ context.Context, msg discord.Message) (string, error) {
	f.record("SendChannelMessage", msg)
	return strconv.FormatInt(f.postCount.Add(1), 10), nil
}

func (f *attendanceDiscord) EditChannelMessage(ctx context.Context, id string, msg discord.Message) error {
	select {
	case f.edits <- publicEdit{Message: msg, messageID: id}:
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

// loadView loads the view of the session id, which must exist.
func loadView(t *testing.T, store *postgres.Store, id attendance.SessionID) attendance.SessionView {
	t.Helper()
	view, found, err := store.LoadSessionView(t.Context(), id)
	if err != nil || !found {
		t.Fatalf("LoadSessionView(%s) = found %t, %v", id, found, err)
	}
	return view
}

// assertShowsStoredState fails unless edit replaced the session's bound post
// with exactly what the stored session renders to, and no button on it still
// accepts answers.
func assertShowsStoredState(t *testing.T, store *postgres.Store, edit publicEdit, id attendance.SessionID) {
	t.Helper()
	view := loadView(t, store, id)
	if want := ui.RenderAskMessage(view, testRoster()); edit.messageID != view.Session.AskMessageID || !reflect.DeepEqual(edit.Message, want) {
		t.Fatalf("public edit of %s = %+v, want %s = %+v", edit.messageID, edit.Message, view.Session.AskMessageID, want)
	}
	for _, button := range edit.Buttons {
		if !button.Disabled {
			t.Fatalf("closed post still accepts %s", button.Label)
		}
	}
}

func newAttendanceDiscord() *attendanceDiscord {
	return &attendanceDiscord{gateway: make(chan discord.EventHandler, 1), edits: make(chan publicEdit, 16)}
}

func startAttendanceBot(t *testing.T, writes EngineStore, store *postgres.Store, dc *attendanceDiscord, clock func() time.Time) (*Bot, discord.EventHandler, context.CancelFunc) {
	t.Helper()
	opts := Options{
		GuildID: testGuildID, ChannelID: testChannelID, Roster: testRoster(),
		Clock: clock, Logger: slog.New(slog.DiscardHandler),
		CommandEnqueueDeadline: 5 * time.Second, InteractionWaitTimeout: 6 * time.Second, DiscordAckTimeout: time.Second,
		DiscordSendTimeout: time.Second, MaxSleep: time.Hour, LoopBackoffInitial: time.Millisecond,
		LoopBackoffMax: time.Second, ShutdownGrace: 5 * time.Second, ShutdownCancelWait: time.Second,
	}
	b := New(writes, store, dc, opts)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	targets, err := store.LoadStartupRenderTargets(t.Context())
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	go func() { done <- b.Run(ctx, targets) }()
	t.Cleanup(func() {
		cancel()
		if err := awaitValue(t, done); err != nil {
			t.Error(err)
		}
	})
	handle := awaitValue(t, dc.gateway)
	deadline := time.Now().Add(5 * time.Second)
	for b.phase.Load() != phaseReady {
		if time.Now().After(deadline) {
			t.Fatal("bot did not become ready")
		}
		time.Sleep(time.Millisecond)
	}
	return b, handle, cancel
}

func TestManualAskThroughGateway(t *testing.T) {
	t.Parallel()
	store, db := integrationStore(t)
	retries := &observedDeliveryStore{Store: store, failFirst: true, delivered: make(chan attendance.DeliveryConfirm, 3)}
	// Advance from a fixed JST instant so real timers reach their scheduled retries.
	manualStart := attendance.DateFromTime(testNow).AtTime(7, 0)
	started := time.Now()
	var clockAdvance atomic.Int64
	dc := newAttendanceDiscord()
	b, handle, _ := startAttendanceBot(t, retries, store, dc, func() time.Time {
		return manualStart.Add(time.Since(started) + time.Duration(clockAdvance.Load()))
	})
	ctx, opts := t.Context(), b.opts
	handle(ctx, command("ask"))
	awaitValue(t, retries.delivered)

	snap, err := store.LoadStatusSnapshot(ctx, attendance.WeekKeyFromTime(testNow))
	if err != nil || snap.ActiveSession == nil || snap.ActiveSession.Session.AskMessageID != "1" {
		t.Fatalf("missing bound post: %+v, %v", snap, err)
	}
	view := *snap.ActiveSession
	posts := sentPosts(dc)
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
		clockAdvance.Store(int64(at.Sub(manualStart)))
		b.engine.Wake()
	}
	advanceTo(view.Session.DeadlineAt)
	for {
		msg := awaitValue(t, dc.edits)
		if strings.Contains(msg.Content, "✅ みんなの回答がそろいました。23:00 開始で確定です") {
			assertShowsStoredState(t, store, msg, view.Session.ID)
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
	posts = sentPosts(dc)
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

func TestConfirmationClosesPublicRecruitment(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, confirmPrefix, footer, publicNotice string
		wantResult, wantReplay                    discord.Message
	}{
		{
			name:          "absence",
			confirmPrefix: "ask_absent:",
			footer:        "🛑 今回はお流れです。回答は締め切りました",
			publicNotice:  "🛑 今回は予定がそろわなかったため、お流れです。",
			wantResult:    ui.AbsentOutcomeMessage(attendance.OutcomeAccepted),
			wantReplay:    ui.AbsentOutcomeMessage(attendance.OutcomeRejectedNotActive),
		},
		{
			name:          "cancel",
			confirmPrefix: "cancel:",
			footer:        "🛑 この募集はキャンセルされました",
			publicNotice:  "🛑 2026-11-27(金) の募集をキャンセルしました（実行: メンバーB）",
			wantResult:    ui.CancelOutcomeMessage(attendance.OutcomeAccepted),
			wantReplay:    ui.CancelOutcomeMessage(attendance.OutcomeRejectedNotActive),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			store, _ := integrationStore(t)
			writes := &observedDeliveryStore{Store: store, delivered: make(chan attendance.DeliveryConfirm, 2)}
			dc := newAttendanceDiscord()
			b, _, _ := startAttendanceBot(t, writes, store, dc, func() time.Time { return attendance.DateFromTime(testNow).AtTime(7, 0) })
			b.router.HandleInteraction(ctx, command("ask"))
			ask := awaitValue(t, writes.delivered)
			session, err := store.LoadActiveSession(ctx)
			if err != nil || session == nil || session.ID != ask.SessionID {
				t.Fatalf("active session = %+v, %v", session, err)
			}

			// Both entry points produce a private dialog.
			open := command("cancel")
			privateRoute := "EditReply"
			if tc.name == "absence" {
				open = button(ui.FormatAskCustomID(session.LegacyID, attendance.ChoiceAbsent))
				open.MessageID = ask.MessageID
				privateRoute = "FollowupEphemeral"
			}
			reply := func(in discord.Interaction, method string) discord.Message {
				t.Helper()
				before := len(dc.recorded())
				b.router.HandleInteraction(ctx, in)
				for _, call := range dc.recorded()[before:] {
					if call.method == method {
						return call.msg
					}
				}
				t.Fatalf("missing %s for %+v", method, in)
				return discord.Message{}
			}
			wantDialog := ui.CancelConfirmDialog(*session)
			if tc.name == "absence" {
				wantDialog = ui.AbsentConfirmDialog(*session)
			}
			dialog := func() discord.Message {
				t.Helper()
				msg := reply(open, privateRoute)
				if !reflect.DeepEqual(msg, wantDialog) || !strings.Contains(msg.Content, "2026-11-27(金)") ||
					msg.Buttons[0].CustomID != tc.confirmPrefix+session.LegacyID+":confirm" ||
					msg.Buttons[1].CustomID != tc.confirmPrefix+session.LegacyID+":abort" {
					t.Fatalf("private dialog = %+v, want %+v", msg, wantDialog)
				}
				return msg
			}
			press := func(id string) discord.Message {
				in := button(id)
				in.MessageEphemeral, in.UserID, in.MessageID = true, open.UserID, "987654321"
				return reply(in, "EditReply")
			}
			asking := loadView(t, store, session.ID)
			if msg := press(dialog().Buttons[1].CustomID); !reflect.DeepEqual(msg, ui.ConfirmationAborted()) {
				t.Fatalf("abort: %+v", msg)
			}
			fieldtest.Assert(t, "recruitment after abort", loadView(t, store, session.ID), asking)

			confirm := dialog().Buttons[0].CustomID
			result := press(confirm)
			if !reflect.DeepEqual(result, tc.wantResult) {
				t.Fatalf("confirmation reply = %+v, want %+v", result, tc.wantResult)
			}
			notice := awaitValue(t, writes.delivered)
			if notice.IsInitialAsk || notice.SessionID != session.ID {
				t.Fatalf("unexpected delivery: %+v", notice)
			}
			msg := awaitValue(t, dc.edits)
			assertShowsStoredState(t, store, msg, session.ID)
			if !strings.HasSuffix(msg.Content, tc.footer) {
				t.Fatalf("public edit ends %q, want %q", msg.Content, tc.footer)
			}
			if tc.name == "absence" && !strings.Contains(msg.Content, "メンバーA : 今回は欠席") {
				t.Fatalf("missing response: %s", msg.Content)
			}
			replay := press(confirm)
			if !reflect.DeepEqual(replay, tc.wantReplay) {
				t.Fatalf("repeat confirmation = %+v, want %+v", replay, tc.wantReplay)
			}

			posts := sentPosts(dc)
			if len(posts) != 2 || !strings.HasSuffix(posts[1].Content, tc.publicNotice) ||
				!reflect.DeepEqual(posts[1].Mentions, discord.MentionUsers(testRoster().UserIDs()...)) {
				t.Fatalf("public posts: %+v", posts)
			}
		})
	}
}
