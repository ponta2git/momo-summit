package bot

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"momo-summit/internal/attendance"
	"momo-summit/internal/discord"
	"momo-summit/internal/fieldtest"
	"momo-summit/internal/postgres/pgtest"
	"momo-summit/internal/ui"
)

// Hold the settled result at the store boundary until the old renderer stops.
// The next Bot must recover from the committed rows alone.
type pauseAfterSettlement struct {
	*observedDeliveryStore
	committed chan struct{}
	release   chan struct{}
}

func (s *pauseAfterSettlement) ProcessDue(ctx context.Context, now time.Time, roster attendance.Roster) (attendance.DueOutcome, error) {
	out, err := s.Store.ProcessDue(ctx, now, roster)
	if err == nil && len(out.DirtySessionIDs) != 0 {
		close(s.committed)
		select {
		case <-s.release:
		case <-ctx.Done():
		}
	}
	return out, err
}

func sentPosts(dc *attendanceDiscord) []discord.Message {
	var posts []discord.Message
	for _, call := range dc.recorded() {
		if call.method == "SendChannelMessage" {
			posts = append(posts, call.msg)
		}
	}
	return posts
}

func TestFridayPostponementAcrossRestart(t *testing.T) {
	// The Friday subtest's cleanup drains the Bot and closes its connection
	// pool before a second Bot opens the same database.
	url := pgtest.NewDatabase(t)
	dc := newAttendanceDiscord()
	friday := time.Date(2027, time.December, 31, 8, 0, 0, 0, attendance.JST)
	var instant atomic.Int64
	instant.Store(friday.UnixNano())
	clock := func() time.Time { return time.Unix(0, instant.Load()).UTC() }
	var parent attendance.DeliveryConfirm

	if !t.Run("stop after Friday deadline commits", func(t *testing.T) {
		store := openAttendanceStore(t, url, clock())
		writes := &pauseAfterSettlement{
			observedDeliveryStore: &observedDeliveryStore{Store: store, delivered: make(chan attendance.DeliveryConfirm, 4)},
			committed:             make(chan struct{}), release: make(chan struct{}),
		}
		b, _, stop := startAttendanceBot(t, writes, store, dc, clock)
		parent = awaitValue(t, writes.delivered)
		if !parent.IsInitialAsk || len(sentPosts(dc)) != 1 {
			t.Fatalf("Friday recruitment: %+v", parent)
		}
		instant.Store(attendance.DateFromTime(friday).AtTime(21, 30).UnixNano())
		b.engine.Wake()
		awaitValue(t, writes.committed)
		stop()
		awaitValue(t, b.rend.Done())
		close(writes.release)
		awaitValue(t, b.engine.Done())
		if len(dc.edits) != 0 || len(sentPosts(dc)) != 1 {
			t.Fatal("parent edit or additional post escaped before restart")
		}
	}) {
		return
	}

	store := openAttendanceStore(t, url, clock())
	writes := &observedDeliveryStore{Store: store, delivered: make(chan attendance.DeliveryConfirm, 4)}
	b, gateway, _ := startAttendanceBot(t, writes, store, dc, clock)
	cancelled, child := awaitValue(t, writes.delivered), awaitValue(t, writes.delivered)
	if cancelled.SessionID != parent.SessionID || cancelled.IsInitialAsk || !child.IsInitialAsk || child.SessionID == parent.SessionID {
		t.Fatalf("recovered delivery order: %+v then %+v", cancelled, child)
	}
	parentEdit := awaitValue(t, dc.edits)
	assertShowsStoredState(t, store, parentEdit, parent.SessionID)
	if !strings.Contains(parentEdit.Content, "土曜回の出欠確認を送ります") {
		t.Fatalf("recovered parent edit does not announce Saturday: %s", parentEdit.Content)
	}
	posts := sentPosts(dc)
	mentions := discord.MentionUsers(testRoster().UserIDs()...)
	if len(posts) != 3 || posts[1].Content != "🛑 21:30 までに4人分の回答がそろわなかったため、今回はお流れです。" ||
		!reflect.DeepEqual(posts[1].Mentions, discord.MentionNone()) || !reflect.DeepEqual(posts[2].Mentions, mentions) ||
		!strings.Contains(posts[2].Content, "2028-01-01(土)") || len(posts[2].Buttons) != 5 {
		t.Fatalf("Friday cancellation and Saturday recruitment: %+v", posts)
	}
	// Saturday keeps Friday's ISO week, 2027-W52, though it falls in 2028.
	saturday := attendance.DateFromTime(friday).AddDays(1)
	fieldtest.Assert(t, "Saturday session", loadView(t, store, child.SessionID), attendance.SessionView{Session: attendance.Session{
		ID: child.SessionID, LegacyID: string(child.SessionID), WeekKey: attendance.WeekKeyFromTime(friday), CandidateDate: saturday,
		Source: attendance.SourcePostponed, ParentSessionID: parent.SessionID, PostponeCount: 1, Status: attendance.StatusAsking,
		ChannelID: testChannelID, AskMessageID: child.MessageID, DeadlineAt: attendance.DeadlineOf(saturday),
	}})
	if week := attendance.WeekKeyFromTime(friday).String(); week != "2027-W52" {
		t.Fatalf("Friday's week = %s, want 2027-W52", week)
	}
	for i, m := range testRoster().Members {
		in := button(posts[2].Buttons[i].CustomID)
		in.UserID, in.MessageID = string(m.UserID), child.MessageID
		gateway(t.Context(), in)
	}
	for {
		edit := awaitValue(t, dc.edits)
		if edit.messageID == child.MessageID && strings.Contains(edit.Content, "いまの見込み: 23:30 開始") {
			break
		}
	}
	advance := func(at time.Time) {
		instant.Store(at.UnixNano())
		b.engine.Wake()
		awaitValue(t, writes.delivered)
	}
	advance(saturday.AtTime(21, 30))
	advance(saturday.AtTime(23, 15))
	posts = sentPosts(dc)
	if len(posts) != 5 || !strings.Contains(posts[3].Content, "開催です！\n\n開始: 23:30") ||
		!strings.HasSuffix(posts[4].Content, "15分後に開始です（23:30 開始）") {
		t.Fatalf("decision and reminder: %+v", posts)
	}
	db := pgtest.Open(t, url)
	var sessions, events, participants, matchingChild int
	if err := db.QueryRowContext(t.Context(), `
SELECT (SELECT count(*) FROM public.sessions), (SELECT count(*) FROM public.held_events),
       (SELECT count(*) FROM public.held_event_participants),
       (SELECT count(*) FROM public.held_events e JOIN public.sessions s ON s.id=e.session_id
         WHERE s.id=$1::uuid AND s.parent_session_id=$2::uuid AND s.postpone_count=1 AND s.source='postponed'
           AND s.status='COMPLETED' AND e.held_date_iso='2028-01-01')`, string(child.SessionID), string(parent.SessionID)).
		Scan(&sessions, &events, &participants, &matchingChild); err != nil || sessions != 2 || events != 1 || participants != 4 || matchingChild != 1 {
		t.Fatalf("sessions %d, events %d, participants %d, Saturday events %d, err %v", sessions, events, participants, matchingChild, err)
	}
}

func TestFridayRecoveryRechecksWeeklyAfterClosingOlderSession(t *testing.T) {
	t.Parallel()
	store, _ := integrationStore(t)
	ctx := t.Context()
	if out, err := store.Ask(ctx, testNow.AddDate(0, 0, -1), testChannelID); err != nil || out.Kind != attendance.OutcomeAccepted {
		t.Fatalf("Thursday manual: %+v, %v", out, err)
	}
	dc := newAttendanceDiscord()
	writes := &observedDeliveryStore{Store: store, delivered: make(chan attendance.DeliveryConfirm, 2)}
	startAttendanceBot(t, writes, store, dc, func() time.Time { return testNow })
	cancelled, ask := awaitValue(t, writes.delivered), awaitValue(t, writes.delivered)
	if cancelled.IsInitialAsk || !ask.IsInitialAsk {
		t.Fatalf("Friday recovery delivered %+v, then %+v; want Thursday's closure, then Friday's recruitment", cancelled, ask)
	}
	week, friday := attendance.WeekKeyFromTime(testNow), attendance.DateFromTime(testNow)
	snap, err := store.LoadStatusSnapshot(ctx, week)
	if err != nil {
		t.Fatalf("LoadStatusSnapshot: %v", err)
	}
	fieldtest.Assert(t, "snapshot after Friday recovery", snap, attendance.StatusSnapshot{
		Week:           week,
		WeeklySchedule: &attendance.WeeklySchedule{WeekKey: week, AutoSessionID: ask.SessionID},
		ActiveSession: &attendance.SessionView{Session: attendance.Session{
			ID: ask.SessionID, LegacyID: string(ask.SessionID), WeekKey: week, CandidateDate: friday,
			Source: attendance.SourceWeeklyAuto, Status: attendance.StatusAsking, ChannelID: testChannelID,
			AskMessageID: ask.MessageID, DeadlineAt: attendance.DeadlineOf(friday),
		}},
	})
}

func TestCancelWeekWithActiveManualRecruitment(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, _ := integrationStore(t)
	writes := &observedDeliveryStore{Store: store, delivered: make(chan attendance.DeliveryConfirm, 4)}
	dc := newAttendanceDiscord()
	thursday := testNow.AddDate(0, 0, -1)
	b, _, _ := startAttendanceBot(t, writes, store, dc, func() time.Time { return thursday })
	reply := func(in discord.Interaction) discord.Message {
		t.Helper()
		before := len(dc.recorded())
		b.router.HandleInteraction(ctx, in)
		for _, call := range dc.recorded()[before:] {
			if call.method == "EditReply" {
				return call.msg
			}
		}
		t.Fatal("missing private response")
		return discord.Message{}
	}
	reply(command("ask"))
	ask := awaitValue(t, writes.delivered)
	open := command("cancel_week")
	weeklyDialog := func() discord.Message {
		t.Helper()
		dialog := reply(open)
		if len(dialog.Buttons) != 2 {
			t.Fatalf("weekly dialog: %+v", dialog)
		}
		// The nonce is random; the rest of the dialog is fixed by the week.
		confirm, err := ui.ParseCustomID(dialog.Buttons[0].CustomID)
		if want := ui.CancelWeekConfirmDialog(attendance.WeekKeyFromTime(thursday), confirm.Nonce); err != nil || !reflect.DeepEqual(dialog, want) || !strings.Contains(dialog.Content, "2026-W48") {
			t.Fatalf("weekly dialog = %+v (%v), want %+v", dialog, err, want)
		}
		return dialog
	}
	dialog := weeklyDialog()
	press := func(id string) discord.Message {
		in := button(id)
		in.MessageEphemeral, in.UserID = true, open.UserID
		return reply(in)
	}
	if msg := press(dialog.Buttons[1].CustomID); !reflect.DeepEqual(msg, ui.ConfirmationAborted()) {
		t.Fatalf("abort: %+v", msg)
	}
	dialog = weeklyDialog()
	if msg := press(dialog.Buttons[0].CustomID); !reflect.DeepEqual(msg, ui.CancelWeekOutcomeMessage(attendance.OutcomeAccepted)) {
		t.Fatalf("stop: %+v", msg)
	}
	awaitValue(t, writes.delivered)
	if msg := press(dialog.Buttons[0].CustomID); !reflect.DeepEqual(msg, ui.CancelWeekOutcomeMessage(attendance.OutcomeRejectedAlreadySet)) {
		t.Fatalf("replay: %+v", msg)
	}
	status := reply(command("status")).Content
	if !strings.Contains(status, "停止済み（実行: メンバーB）") || !strings.Contains(status, "手動募集・回答受付中") {
		t.Fatal(status)
	}
	posts := sentPosts(dc)
	if len(posts) != 2 || !reflect.DeepEqual(posts[1].Mentions, discord.MentionUsers(open.UserID)) || !strings.Contains(posts[1].Content, "手動募集は利用できます。") {
		t.Fatalf("weekly stop notice: %+v", posts)
	}
	in := button(posts[0].Buttons[0].CustomID)
	in.MessageID = ask.MessageID
	b.router.HandleInteraction(ctx, in)
	if edit := awaitValue(t, dc.edits); edit.messageID != ask.MessageID || !strings.Contains(edit.Content, "メンバーA : 22:00") || slices.ContainsFunc(edit.Buttons, func(b discord.Button) bool { return b.Disabled }) {
		t.Fatalf("manual recruitment after stop: %+v", edit)
	}
}
