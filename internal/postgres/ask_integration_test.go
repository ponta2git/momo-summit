package postgres

import (
	"cmp"
	"fmt"
	"slices"
	"testing"
	"time"

	"momo-summit/internal/attendance"
	"momo-summit/internal/fieldtest"
)

func TestAskDateAndActiveSlot(t *testing.T) {
	t.Parallel()
	store, db := newIntegrationStore(t)
	now := nov2026(26, 0, 1).UTC() // previous day in both UTC and the DB session zone
	date := attendance.DateFromTime(now)
	// A historical weekly stop occupies no date slot.
	stop := insertSessionFixture(t, db, sessionFixture{
		source: "legacy", status: "SKIPPED", cancelReason: "manual_skip", date: date.String(), createdAt: now.Add(-time.Hour),
	})
	mustExec(t, db, "UPDATE public.sessions SET occupies_date = false WHERE id = $1::uuid", stop)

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
	var results []attendance.CommandOutcome
	for range 2 {
		res := <-done
		if res.err != nil {
			t.Fatal(res.err)
		}
		results = append(results, res.out)
	}
	// An accepted /ask redraws nothing: its post is new.
	slices.SortFunc(results, func(a, b attendance.CommandOutcome) int { return cmp.Compare(a.Kind, b.Kind) })
	fieldtest.Assert(t, "concurrent /ask results", results, []attendance.CommandOutcome{
		outcome(attendance.OutcomeAccepted), outcome(attendance.OutcomeRejectedConflict),
	})
	week := attendance.WeekKeyFromTime(now)
	snap, err := store.LoadStatusSnapshot(t.Context(), week)
	if err != nil || snap.ActiveSession == nil {
		t.Fatalf("load created session: %v, %v", snap, err)
	}
	session := snap.ActiveSession.Session
	fieldtest.Assert(t, "snapshot", snap, attendance.StatusSnapshot{
		Week: week,
		ActiveSession: &attendance.SessionView{Session: attendance.Session{
			ID: session.ID, LegacyID: string(session.ID), WeekKey: week, CandidateDate: date,
			Source: attendance.SourceManual, Status: attendance.StatusAsking, ChannelID: testChannelID,
			DeadlineAt: nov2026(26, 21, 30),
		}},
	})
	if got := len(snapshotNotifications(t, db)); got != 1 {
		t.Fatalf("notifications after racing /ask = %d", got)
	}
	ask := func(at time.Time, want attendance.OutcomeKind) {
		t.Helper()
		out, err := store.Ask(t.Context(), at, testChannelID)
		assertResult(t, fmt.Sprintf("Ask(%v)", at), out, err, outcome(want))
	}
	tomorrow := now.AddDate(0, 0, 1)
	ask(tomorrow, attendance.OutcomeRejectedConflict)
	mustExec(t, db, "UPDATE public.sessions SET status = 'COMPLETED' WHERE id = $1::uuid", string(session.ID))
	ask(now, attendance.OutcomeRejectedConflict)
	ask(nov2026(27, 21, 30), attendance.OutcomeRejectedExpired)
	ask(tomorrow, attendance.OutcomeAccepted)
}

func TestAnswerLocksByExternalIDAndChecksMessageAndDeadline(t *testing.T) {
	t.Parallel()
	store, db := newIntegrationStore(t)
	now := nov2026(26, 21, 29)
	id := insertSessionFixture(t, db, sessionFixture{status: attendance.StatusAsking, date: "2026-11-26", createdAt: now})
	const legacyID = "11111111-2222-4333-8444-555555555555"
	mustExec(t, db, "UPDATE public.sessions SET legacy_id = $1::text", legacyID)
	roster := testRoster()
	insertRosterMembers(t, db, roster)
	answer := func(at time.Time, target, message string, want attendance.CommandOutcome) {
		t.Helper()
		out, err := store.Answer(t.Context(), at, attendance.AnswerInput{
			SessionLegacyID: target, MessageID: message, Actor: roster.Members[0].UserID, Choice: attendance.ChoiceT2330,
		})
		assertResult(t, fmt.Sprintf("Answer(%v, %s, %s)", at, target, message), out, err, want)
	}
	answer(now, id, "", outcome(attendance.OutcomeRejectedNotFound))
	answer(now.Add(time.Minute), legacyID, "old", outcome(attendance.OutcomeRejectedExpired))
	answer(now, legacyID, "old", outcome(attendance.OutcomeRejectedPendingMsg))
	mustExec(t, db, "UPDATE public.sessions SET ask_message_id = $1::text", testAskMessageID)
	answer(now, legacyID, "old", outcome(attendance.OutcomeRejectedStaleMsg))
	answer(now, legacyID, testAskMessageID, outcome(attendance.OutcomeAccepted, attendance.SessionID(id)))
	mustExec(t, db, "UPDATE public.sessions SET status = 'COMPLETED', ask_message_id = NULL")
	answer(now.Add(time.Minute), legacyID, "old", outcome(attendance.OutcomeRejectedNotActive))
	if _, err := store.Answer(t.Context(), now, attendance.AnswerInput{
		SessionLegacyID: legacyID, MessageID: testAskMessageID, Actor: roster.Members[0].UserID, Choice: attendance.ChoiceAbsent,
	}); err == nil {
		t.Fatal("Answer accepted ChoiceAbsent")
	}
	view, ok, err := store.LoadSessionView(t.Context(), attendance.SessionID(id))
	if !ok {
		t.Fatal("session not found")
	}
	assertResult(t, "persisted responses", view.Responses, err, []attendance.Response{
		{MemberID: roster.Members[0].UserID, Choice: attendance.ChoiceT2330, AnsweredAt: now},
	})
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
	assertResult(t, "Ask after the rolled back attempt", out, err, outcome(attendance.OutcomeAccepted))
	snap, err := store.LoadStatusSnapshot(ctx, attendance.WeekKeyFromTime(now))
	if err != nil || snap.ActiveSession == nil {
		t.Fatalf("read created session: %+v, %v", snap, err)
	}
	work, err := store.LoadWorkSchedule(ctx)
	if err != nil || work.Head == nil {
		t.Fatalf("no pending ask: %+v, %v", work, err)
	}
	item := work.Head
	confirm := attendance.DeliveryConfirm{NotificationID: item.ID, SessionID: snap.ActiveSession.Session.ID, IsInitialAsk: true, MessageID: testAskMessageID}
	mustExec(t, db, "ALTER TABLE public.sessions ADD CONSTRAINT test_unbound CHECK (ask_message_id IS NULL)")
	if _, err := store.CompleteDelivery(ctx, now, confirm); err == nil {
		t.Fatal("expected message binding failure")
	}
	mustExec(t, db, "ALTER TABLE public.sessions DROP CONSTRAINT test_unbound")
	complete := func(want attendance.DeliveryConfirmKind) {
		t.Helper()
		got, err := store.CompleteDelivery(ctx, now, confirm)
		assertResult(t, "CompleteDelivery("+confirm.MessageID+")", got, err, attendance.DeliveryConfirmOutcome{Kind: want})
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
