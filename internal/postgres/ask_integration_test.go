package postgres

import (
	"slices"
	"testing"
	"time"

	"momo-summit/internal/attendance"
)

func TestAskDateAndActiveSlot(t *testing.T) {
	t.Parallel()
	store, db := newIntegrationStore(t)
	now := nov2026(26, 0, 1).UTC() // previous day in both UTC and the DB session zone
	date := attendance.DateFromTime(now)
	insertSession(t, db, attendance.StatusSkipped, date.String(), attendance.DeadlineOf(date))
	mustExec(t, db, "UPDATE public.sessions SET occupies_date = false, cancel_reason = 'manual_skip'")

	type result struct {
		out attendance.CommandOutcome
		err error
	}
	done := make(chan result, 2)
	for range 2 {
		go func() {
			out, err := store.Ask(t.Context(), now, testChannelID)
			done <- result{out, err}
		}()
	}
	results := []attendance.OutcomeKind{}
	for range 2 {
		res := <-done
		if res.err != nil {
			t.Fatal(res.err)
		}
		results = append(results, res.out.Kind)
	}
	if !slices.Contains(results, attendance.OutcomeAccepted) || !slices.Contains(results, attendance.OutcomeRejectedConflict) {
		t.Fatalf("concurrent /ask results = %v", results)
	}
	week := attendance.WeekKeyFromTime(now)
	snap, err := store.LoadStatusSnapshot(t.Context(), week)
	if err != nil || snap.ActiveSession == nil {
		t.Fatalf("load created session: %v, %v", snap, err)
	}
	session := snap.ActiveSession.Session
	if session.CandidateDate.String() != "2026-11-26" || !session.DeadlineAt.Equal(nov2026(26, 21, 30)) ||
		session.WeekKey != week || session.Source != attendance.SourceManual || session.LegacyID != string(session.ID) ||
		session.ChannelID != testChannelID || snap.WeeklySchedule != nil {
		t.Fatalf("manual session = %+v, weekly = %+v", session, snap.WeeklySchedule)
	}
	if got := len(snapshotNotifications(t, db)); got != 1 {
		t.Fatalf("notifications after racing /ask = %d", got)
	}
	ask := func(at time.Time, want attendance.OutcomeKind) {
		t.Helper()
		out, err := store.Ask(t.Context(), at, testChannelID)
		if err != nil || out.Kind != want {
			t.Fatalf("Ask(%v) = %s, %v, want %s", at, out.Kind, err, want)
		}
	}
	tomorrow := now.AddDate(0, 0, 1)
	ask(tomorrow, attendance.OutcomeRejectedConflict)
	mustExec(t, db, "UPDATE public.sessions SET status = 'COMPLETED' WHERE id = $1::uuid", string(session.ID))
	ask(now, attendance.OutcomeRejectedConflict)
	ask(nov2026(27, 21, 30), attendance.OutcomeRejectedExpired)
	ask(tomorrow, attendance.OutcomeAccepted)
}

func TestAnswerValidatesLockedLegacySession(t *testing.T) {
	t.Parallel()
	store, db := newIntegrationStore(t)
	now := nov2026(26, 21, 29)
	id := insertSessionFixture(t, db, sessionFixture{status: attendance.StatusAsking, date: "2026-11-26", createdAt: now})
	const legacyID = "11111111-2222-4333-8444-555555555555"
	mustExec(t, db, "UPDATE public.sessions SET legacy_id = $1::text", legacyID)
	roster := testRoster()
	insertRosterMembers(t, db, roster)
	answer := func(at time.Time, target, message string, want attendance.OutcomeKind) {
		t.Helper()
		out, err := store.Answer(t.Context(), at, attendance.AnswerInput{
			SessionLegacyID: target, MessageID: message, Actor: roster.Members[0].UserID, Choice: attendance.ChoiceT2330,
		})
		if err != nil || out.Kind != want {
			t.Fatalf("answer(%s, %s) = %+v, %v, want %s", target, message, out, err, want)
		}
	}
	answer(now, id, "", attendance.OutcomeRejectedNotFound)
	answer(now.Add(time.Minute), legacyID, "old", attendance.OutcomeRejectedExpired)
	answer(now, legacyID, "old", attendance.OutcomeRejectedPendingMsg)
	mustExec(t, db, "UPDATE public.sessions SET ask_message_id = $1::text", testAskMessageID)
	answer(now, legacyID, "old", attendance.OutcomeRejectedStaleMsg)
	answer(now, legacyID, testAskMessageID, attendance.OutcomeAccepted)
	mustExec(t, db, "UPDATE public.sessions SET status = 'COMPLETED', ask_message_id = NULL")
	answer(now.Add(time.Minute), legacyID, "old", attendance.OutcomeRejectedNotActive)
	if _, err := store.Answer(t.Context(), now, attendance.AnswerInput{
		SessionLegacyID: legacyID, MessageID: testAskMessageID, Actor: roster.Members[0].UserID, Choice: attendance.ChoiceAbsent,
	}); err == nil {
		t.Fatal("Answer accepted ChoiceAbsent")
	}
	view, ok, err := store.LoadSessionView(t.Context(), attendance.SessionID(id))
	if err != nil || !ok || len(view.Responses) != 1 || !view.Responses[0].AnsweredAt.Equal(now) {
		t.Fatalf("persisted responses = %+v, %v", view.Responses, err)
	}
}

func TestAskAndDeliveryRollback(t *testing.T) {
	t.Parallel()
	store, db := newIntegrationStore(t)
	ctx := t.Context()
	now := nov2026(26, 10, 0)
	mustExec(t, db, "ALTER TABLE public.discord_notifications ADD CONSTRAINT test_block CHECK (family <> 'attendance')")
	if _, err := store.Ask(ctx, now, testChannelID); err == nil {
		t.Fatal("expected enqueue failure")
	}
	mustExec(t, db, "ALTER TABLE public.discord_notifications DROP CONSTRAINT test_block")
	out, err := store.Ask(ctx, now, testChannelID)
	if err != nil || out.Kind != attendance.OutcomeAccepted {
		t.Fatalf("slot was not rolled back: %+v, %v", out, err)
	}
	snap, err := store.LoadStatusSnapshot(ctx, attendance.WeekKeyFromTime(now))
	if err != nil || snap.ActiveSession == nil {
		t.Fatalf("read created session: %+v, %v", snap, err)
	}
	work, err := store.LoadWorkSchedule(ctx)
	item := work.Head
	if err != nil || item == nil {
		t.Fatalf("no pending ask: %v", err)
	}
	confirm := attendance.DeliveryConfirm{NotificationID: item.ID, SessionID: snap.ActiveSession.Session.ID, IsInitialAsk: true, MessageID: testAskMessageID}
	mustExec(t, db, "ALTER TABLE public.sessions ADD CONSTRAINT test_unbound CHECK (ask_message_id IS NULL)")
	if _, err := store.CompleteDelivery(ctx, now, confirm); err == nil {
		t.Fatal("expected message binding failure")
	}
	mustExec(t, db, "ALTER TABLE public.sessions DROP CONSTRAINT test_unbound")
	complete := func(want attendance.DeliveryConfirmKind) {
		t.Helper()
		got, err := store.CompleteDelivery(ctx, now, confirm)
		if err != nil || got.Kind != want {
			t.Fatalf("complete = %+v, %v, want %s", got, err, want)
		}
	}
	complete(attendance.DeliveryConfirmed)
	complete(attendance.DeliveryAlreadyDeliveredSameMsg)
	confirm.MessageID = "duplicate"
	complete(attendance.DeliveryAlreadyTerminal)
	view, ok, err := store.LoadSessionView(ctx, confirm.SessionID)
	if err != nil || !ok || view.Session.AskMessageID != testAskMessageID {
		t.Fatalf("canonical post = %q, %v", view.Session.AskMessageID, err)
	}
}
