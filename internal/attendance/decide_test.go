package attendance_test

import (
	"cmp"
	"fmt"
	"slices"
	"testing"
	"time"

	"momo-summit/internal/attendance"
	"momo-summit/internal/fieldtest"
)

func BenchmarkFourTimedAnswers(b *testing.B) {
	roster := fourMembers()
	date := attendance.DateFromTime(time.Date(2026, time.November, 26, 0, 0, 0, 0, attendance.JST))
	deadline := attendance.DeadlineOf(date)
	view := attendance.SessionView{Session: attendance.Session{
		CandidateDate: date, DeadlineAt: deadline, Status: attendance.StatusAsking,
	}}
	for _, member := range roster.Members {
		view.Responses = append(view.Responses, attendance.Response{MemberID: member.UserID, Choice: attendance.ChoiceT2230})
	}
	b.Run("preview", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_, _ = attendance.StartSlot(roster, view.Responses)
		}
	})
	b.Run("deadline", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_, _ = view.SettleDue(deadline, roster)
		}
	})
}

func TestStartSlot(t *testing.T) {
	t.Parallel()

	roster := fourMembers()
	answers := func(choices ...attendance.Choice) []attendance.Response {
		out := make([]attendance.Response, 0, len(choices))
		for i, c := range choices {
			out = append(out, attendance.Response{MemberID: roster.Members[i].UserID, Choice: c})
		}
		return out
	}

	tests := []struct {
		name      string
		responses []attendance.Response
		want      attendance.Slot
		wantOK    bool
	}{
		{
			name:      "latest slot wins",
			responses: answers(attendance.ChoiceT2230, attendance.ChoiceT2300, attendance.ChoiceT2200, attendance.ChoiceT2230),
			want:      attendance.Slot2300,
			wantOK:    true,
		},
		{
			name:      "all earliest",
			responses: answers(attendance.ChoiceT2200, attendance.ChoiceT2200, attendance.ChoiceT2200, attendance.ChoiceT2200),
			want:      attendance.Slot2200,
			wantOK:    true,
		},
		{
			name:      "one at the last slot",
			responses: answers(attendance.ChoiceT2200, attendance.ChoiceT2330, attendance.ChoiceT2200, attendance.ChoiceT2300),
			want:      attendance.Slot2330,
			wantOK:    true,
		},
		{
			name:      "unanswered member",
			responses: answers(attendance.ChoiceT2200, attendance.ChoiceT2200, attendance.ChoiceT2200),
		},
		{
			name:      "absent member",
			responses: answers(attendance.ChoiceT2200, attendance.ChoiceAbsent, attendance.ChoiceT2200, attendance.ChoiceT2200),
		},
		{
			name: "answers from outside the roster do not count",
			responses: append(
				answers(attendance.ChoiceT2200, attendance.ChoiceT2200, attendance.ChoiceT2200),
				attendance.Response{MemberID: "9", Choice: attendance.ChoiceT2200},
			),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := attendance.StartSlot(roster, tc.responses)
			if got != tc.want || ok != tc.wantOK {
				t.Fatalf("StartSlot = (%q, %v), want (%q, %v)", got, ok, tc.want, tc.wantOK)
			}
		})
	}

	if _, ok := attendance.StartSlot(attendance.Roster{}, nil); ok {
		t.Error("StartSlot with an empty roster must not decide a slot")
	}
	partial := attendance.Roster{Members: roster.Members[:3]}
	if _, ok := attendance.StartSlot(partial, answers(attendance.ChoiceT2200, attendance.ChoiceT2200, attendance.ChoiceT2200)); ok {
		t.Error("three members cannot determine a four-person start time")
	}
}

// TestStartSlotIsEarliestCommonSlot proves, over all 6⁴ answer states of the
// four members, that StartSlot picks the earliest slot every member can make
// (model match), whatever the order of the responses and whatever rows from
// outside the roster surround them (order independence and isolation).
func TestStartSlotIsEarliestCommonSlot(t *testing.T) {
	t.Parallel()

	roster := fourMembers()
	orderedSlots := [...]attendance.Slot{"22:00", "22:30", "23:00", "23:30"}
	states := [...]struct {
		choice  attendance.Choice
		minSlot int // -1 when unavailable; 0..3 correspond to orderedSlots
	}{
		{minSlot: -1}, // No persisted response.
		{choice: attendance.ChoiceAbsent, minSlot: -1},
		{choice: attendance.ChoiceT2200, minSlot: 0},
		{choice: attendance.ChoiceT2230, minSlot: 1},
		{choice: attendance.ChoiceT2300, minSlot: 2},
		{choice: attendance.ChoiceT2330, minSlot: 3},
	}
	// Outsiders answer absent and at the latest slot, so counting either
	// would change the result.
	before := attendance.Response{MemberID: "8", Choice: attendance.ChoiceAbsent}
	after := attendance.Response{MemberID: "9", Choice: attendance.ChoiceT2330}

	const n = len(states)
	for combination := range n * n * n * n {
		var choices [4]attendance.Choice
		var minSlots [4]int
		responses := make([]attendance.Response, 0, len(choices))
		code := combination
		for i, member := range roster.Members {
			state := states[code%n]
			code /= n
			choices[i], minSlots[i] = state.choice, state.minSlot
			if state.choice != "" {
				responses = append(responses, attendance.Response{MemberID: member.UserID, Choice: state.choice})
			}
		}

		// Try each candidate in chronological order until all four can attend.
		var want attendance.Slot
		for slotIdx, candidate := range orderedSlots {
			if !slices.ContainsFunc(minSlots[:], func(m int) bool {
				return m < 0 || m > slotIdx
			}) {
				want = candidate
				break
			}
		}

		if got, ok := attendance.StartSlot(roster, responses); got != want || ok != (want != "") {
			t.Fatalf("choices %q: got (%q, %t), want (%q, %t)", choices, got, ok, want, want != "")
		}
		for order := range permutations(responses) {
			input := slices.Concat([]attendance.Response{before}, order, []attendance.Response{after})
			if got, ok := attendance.StartSlot(roster, input); got != want || ok != (want != "") {
				t.Fatalf("choices %q as %v: got (%q, %t), want (%q, %t)", choices, input, got, ok, want, want != "")
			}
		}
	}
}

func TestSessionCheckAnswer(t *testing.T) {
	t.Parallel()

	deadline := time.Date(2026, time.April, 24, 21, 30, 0, 0, attendance.JST)
	messages := []struct {
		bound, pressed string
		beforeDeadline attendance.OutcomeKind
	}{
		{"", "", attendance.OutcomeRejectedPendingMsg},
		{"", "1", attendance.OutcomeRejectedPendingMsg},
		{"1", "", attendance.OutcomeRejectedStaleMsg},
		{"1", "2", attendance.OutcomeRejectedStaleMsg},
		{"1", "1", attendance.OutcomeAccepted},
	}

	// Columns are just before, exactly at and just after the deadline.
	const closed, expired = attendance.OutcomeRejectedNotActive, attendance.OutcomeRejectedExpired
	inactive := [3]attendance.OutcomeKind{closed, closed, closed}
	for _, msg := range messages {
		for _, row := range []struct {
			status   attendance.Status
			outcomes [3]attendance.OutcomeKind
		}{
			{attendance.Status(""), inactive},
			{attendance.StatusAsking, [3]attendance.OutcomeKind{msg.beforeDeadline, expired, expired}},
			{attendance.StatusDecided, inactive},
			{attendance.StatusCompleted, inactive},
			{attendance.StatusPostponed, inactive},
			{attendance.StatusSkipped, inactive},
		} {
			s := attendance.Session{Status: row.status, DeadlineAt: deadline, AskMessageID: msg.bound}
			for i, delta := range [...]time.Duration{-time.Nanosecond, 0, time.Nanosecond} {
				want := row.outcomes[i]
				if got := s.CheckAnswer(deadline.Add(delta).UTC(), msg.pressed); got != want {
					t.Fatalf("status=%s deadline offset=%s bound=%q pressed=%q: got %s, want %s",
						row.status, delta, msg.bound, msg.pressed, got, want)
				}
			}
		}
	}
}

func TestSessionCheckAskingAndCancel(t *testing.T) {
	t.Parallel()
	deadline := time.Date(2026, time.November, 27, 21, 30, 0, 0, attendance.JST)
	reminder := deadline.Add(time.Hour)
	instants := []time.Time{
		deadline.Add(-time.Nanosecond),
		deadline,
		reminder.Add(-time.Nanosecond),
		reminder,
		reminder.Add(time.Nanosecond),
	}
	const (
		ok        = attendance.OutcomeAccepted
		expired   = attendance.OutcomeRejectedExpired
		notActive = attendance.OutcomeRejectedNotActive
	)
	for _, tc := range []struct {
		status     attendance.Status
		reminder   *time.Time
		wantAsking [5]attendance.OutcomeKind
		wantCancel [5]attendance.OutcomeKind
	}{
		{
			status:     attendance.Status(""),
			wantAsking: [5]attendance.OutcomeKind{notActive, notActive, notActive, notActive, notActive},
			wantCancel: [5]attendance.OutcomeKind{notActive, notActive, notActive, notActive, notActive},
		},
		{
			status:     attendance.StatusAsking,
			wantAsking: [5]attendance.OutcomeKind{ok, expired, expired, expired, expired},
			wantCancel: [5]attendance.OutcomeKind{ok, expired, expired, expired, expired},
		},
		{
			status:     attendance.StatusDecided,
			reminder:   &reminder,
			wantAsking: [5]attendance.OutcomeKind{notActive, notActive, notActive, notActive, notActive},
			wantCancel: [5]attendance.OutcomeKind{ok, ok, ok, expired, expired},
		},
		{
			status:     attendance.StatusDecided,
			wantAsking: [5]attendance.OutcomeKind{notActive, notActive, notActive, notActive, notActive},
			wantCancel: [5]attendance.OutcomeKind{expired, expired, expired, expired, expired},
		},
		{
			status:     attendance.StatusCompleted,
			reminder:   &reminder,
			wantAsking: [5]attendance.OutcomeKind{notActive, notActive, notActive, notActive, notActive},
			wantCancel: [5]attendance.OutcomeKind{notActive, notActive, notActive, notActive, notActive},
		},
		{
			status:     attendance.StatusPostponed,
			wantAsking: [5]attendance.OutcomeKind{notActive, notActive, notActive, notActive, notActive},
			wantCancel: [5]attendance.OutcomeKind{notActive, notActive, notActive, notActive, notActive},
		},
		{
			status:     attendance.StatusSkipped,
			wantAsking: [5]attendance.OutcomeKind{notActive, notActive, notActive, notActive, notActive},
			wantCancel: [5]attendance.OutcomeKind{notActive, notActive, notActive, notActive, notActive},
		},
	} {
		s := attendance.Session{Status: tc.status, DeadlineAt: deadline, ReminderAt: tc.reminder}
		for i, at := range instants {
			if got := s.CheckAsking(at.UTC()); got != tc.wantAsking[i] {
				t.Fatalf("CheckAsking(%s, reminder=%v, at=%v) = %s, want %s", tc.status, tc.reminder, at, got, tc.wantAsking[i])
			}
			if got := s.CheckCancel(at.UTC()); got != tc.wantCancel[i] {
				t.Fatalf("CheckCancel(%s, reminder=%v, at=%v) = %s, want %s", tc.status, tc.reminder, at, got, tc.wantCancel[i])
			}
		}
	}
}

func TestWeeklyScheduleCheckCancelWeek(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.November, 24, 20, 0, 0, 0, attendance.JST)
	tests := []struct {
		name     string
		schedule *attendance.WeeklySchedule
		want     attendance.OutcomeKind
	}{
		{"nil schedule", nil, attendance.OutcomeAccepted},
		{"empty schedule", &attendance.WeeklySchedule{}, attendance.OutcomeAccepted},
		{"already disabled", &attendance.WeeklySchedule{DisabledAt: &now}, attendance.OutcomeRejectedAlreadySet},
		{"already created", &attendance.WeeklySchedule{AutoSessionID: "11111111-2222-4333-8444-555555555555"}, attendance.OutcomeRejectedConflict},
		{"created takes precedence over disabled", &attendance.WeeklySchedule{AutoSessionID: "11111111-2222-4333-8444-555555555555", DisabledAt: &now}, attendance.OutcomeRejectedConflict},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.schedule.CheckCancelWeek(); got != tc.want {
				t.Fatalf("CheckCancelWeek() = %s, want %s", got, tc.want)
			}
		})
	}
}

// TestSessionCloseAbsentAndCancel compares every field of the closed session,
// its notice and any postponed child with the outcome docs/requirements.md
// gives, over Friday and Saturday dates, instants around the Saturday cutoff,
// canonical and migrated IDs and every source.
func TestSessionCloseAbsentAndCancel(t *testing.T) {
	t.Parallel()
	friday := mustDate(t, "2027-12-31") // Year boundary: 2027-W52 -> 2028-01-01
	saturday := mustDate(t, "2026-11-28")
	parentWeek := mustWeekKey(t, "2027-W51") // Distinct from calendar week to verify inheritance.
	const (
		canonicalID = attendance.SessionID("11111111-2222-4333-8444-555555555555")
		migratedID  = "22222222-3333-4444-8555-666666666666"
		actor       = attendance.MemberID("323456789012345678")
		channelID   = "223456789012345678"
	)
	for _, date := range []attendance.Date{friday, saturday} {
		for _, legacyID := range []string{string(canonicalID), migratedID} {
			// Notices carry the legacy ID only for a migrated session.
			wantLegacyField := ""
			if legacyID != string(canonicalID) {
				wantLegacyField = legacyID
			}
			for _, source := range allSources {
				s := attendance.Session{
					ID: canonicalID, LegacyID: legacyID, WeekKey: parentWeek,
					CandidateDate: date, Source: source, ChannelID: channelID,
					Status: attendance.StatusAsking,
				}
				name := fmt.Sprintf("date=%s legacy=%s source=%s", date, legacyID, source)

				// /cancel ends any session for good, without a postponement.
				cancelled, cancelNotice := s.CloseCancel(actor)
				wantCancelled := s
				wantCancelled.Status, wantCancelled.CancelReason = attendance.StatusCompleted, attendance.CancelReasonManualCancelled
				fieldtest.Assert(t, name+": CloseCancel session", cancelled, wantCancelled)
				fieldtest.Assert(t, name+": CloseCancel notice", cancelNotice, attendance.NoticePayload{
					Kind:          attendance.NoticeKindManualCancelled,
					SessionID:     canonicalID,
					LegacyID:      wantLegacyField,
					CandidateDate: date.String(),
					ActorUserID:   actor,
				})
				if _, hasChild := cancelled.PostponedChild(); hasChild {
					t.Fatalf("%s: CloseCancel must never produce a postponed child", name)
				}

				saturdayCutoff := date.AddDays(1).AtTime(21, 30)
				for _, now := range []time.Time{date.AtTime(15, 0), saturdayCutoff.Add(-time.Microsecond), saturdayCutoff} {
					name := fmt.Sprintf("%s now=%s", name, now.Format(time.RFC3339Nano))

					// A Friday weekly auto session is postponed to Saturday
					// while Saturday 21:30 is still ahead. A Saturday session
					// ends with its own reason.
					postponed := source == attendance.SourceWeeklyAuto && date.Weekday() == time.Friday && now.Before(saturdayCutoff)
					wantClosed := s
					wantClosed.Status, wantClosed.CancelReason = attendance.StatusCompleted, attendance.CancelReasonAbsent
					if source == attendance.SourcePostponed {
						wantClosed.CancelReason = attendance.CancelReasonSaturdayCancelled
					}
					wantNotice := attendance.NoticePayload{
						Kind:         attendance.NoticeKindCancelled,
						SessionID:    canonicalID,
						LegacyID:     wantLegacyField,
						CancelReason: wantClosed.CancelReason,
					}
					var wantChild attendance.Session
					if postponed {
						wantClosed.Status, wantNotice.Kind = attendance.StatusPostponed, attendance.NoticeKindPostponed
						childDate := date.AddDays(1)
						wantChild = attendance.Session{
							WeekKey:         parentWeek, // Inherited, not recomputed from Saturday.
							CandidateDate:   childDate,
							Source:          attendance.SourcePostponed,
							ParentSessionID: canonicalID,
							PostponeCount:   1,
							ChannelID:       channelID,
							Status:          attendance.StatusAsking,
							DeadlineAt:      childDate.AtTime(21, 30),
						}
					}

					closed, notice := s.CloseAbsent(now.UTC())
					fieldtest.Assert(t, name+": CloseAbsent session", closed, wantClosed)
					fieldtest.Assert(t, name+": CloseAbsent notice", notice, wantNotice)
					child, hasChild := closed.PostponedChild()
					if hasChild != postponed {
						t.Fatalf("%s: PostponedChild ok = %t, want %t", name, hasChild, postponed)
					}
					fieldtest.Assert(t, name+": PostponedChild", child, wantChild)
				}
			}
		}
	}
}

// TestSettleDueBoundaries pins the instants where settlement changes, one
// named example each.
func TestSettleDueBoundaries(t *testing.T) {
	t.Parallel()
	roster := fourMembers()
	date := mustDate(t, "2026-11-27")
	const sessionID = attendance.SessionID("11111111-2222-4333-8444-555555555555")
	const asking, decided, completed = attendance.StatusAsking, attendance.StatusDecided, attendance.StatusCompleted
	const decisionPost, reminderPost, cancelPost = attendance.NoticeKindDecided, attendance.NoticeKindReminder, attendance.NoticeKindCancelled
	deadline, start, reminder := date.AtTime(21, 30), date.AtTime(22, 0), date.AtTime(21, 45)
	saturdayCutoff := date.AddDays(1).AtTime(21, 30)

	type settled struct {
		status attendance.Status
		notice attendance.NoticeKind
		reason attendance.CancelReason
		held   bool
	}
	tests := []struct {
		name    string
		status  attendance.Status
		source  attendance.Source // Manual when empty.
		missing bool              // One member has not answered.
		now     time.Time
		want    *settled // Nil when nothing is due yet.
	}{
		{name: "deadline just before", status: asking, now: deadline.Add(-time.Microsecond)},
		{name: "deadline exact", status: asking, now: deadline, want: &settled{status: decided, notice: decisionPost}},
		{
			name: "manual unanswered", status: asking, missing: true, now: deadline,
			want: &settled{status: completed, notice: cancelPost, reason: attendance.CancelReasonDeadlineUnanswered},
		},
		{
			name: "Friday recovered just before Saturday cutoff", status: asking, source: attendance.SourceWeeklyAuto, missing: true, now: saturdayCutoff.Add(-time.Microsecond),
			want: &settled{status: attendance.StatusPostponed, notice: attendance.NoticeKindPostponed, reason: attendance.CancelReasonDeadlineUnanswered},
		},
		{
			name: "Friday recovered at Saturday cutoff", status: asking, source: attendance.SourceWeeklyAuto, missing: true, now: saturdayCutoff,
			want: &settled{status: completed, notice: cancelPost, reason: attendance.CancelReasonDeadlineUnanswered},
		},
		{
			name: "postponed unanswered", status: asking, source: attendance.SourcePostponed, missing: true, now: deadline,
			want: &settled{status: completed, notice: cancelPost, reason: attendance.CancelReasonSaturdayCancelled},
		},
		{name: "ten minutes to reminder", status: asking, now: date.AtTime(21, 35), want: &settled{status: decided, notice: decisionPost}},
		{name: "less than ten minutes", status: asking, now: date.AtTime(21, 35).Add(time.Microsecond), want: &settled{status: completed, notice: decisionPost, held: true}},
		{name: "reminder just before", status: decided, now: reminder.Add(-time.Microsecond)},
		{name: "reminder exact", status: decided, now: reminder, want: &settled{status: completed, notice: reminderPost, held: true}},
		{name: "start just before", status: decided, now: start.Add(-time.Microsecond), want: &settled{status: completed, notice: reminderPost, held: true}},
		{name: "start exact", status: decided, now: start, want: &settled{status: completed, held: true}},
		{name: "already completed", status: completed, now: reminder},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := attendance.Session{
				ID: sessionID, LegacyID: string(sessionID), CandidateDate: date,
				Source: cmp.Or(tc.source, attendance.SourceManual), Status: tc.status, DeadlineAt: deadline,
			}
			if tc.status == decided {
				s.DecidedStartAt, s.ReminderAt = &start, &reminder
			}
			v := attendance.SessionView{Session: s}
			for _, m := range roster.Members {
				v.Responses = append(v.Responses, attendance.Response{MemberID: m.UserID, Choice: attendance.ChoiceT2200})
			}
			if tc.missing {
				v.Responses = v.Responses[:3]
			}
			tr, ok := v.SettleDue(tc.now.UTC(), roster)
			if ok != (tc.want != nil) {
				t.Fatalf("ok = %t, want %t (transition %+v)", ok, tc.want != nil, tr)
			}
			if !ok {
				return
			}
			var gotKind attendance.NoticeKind
			if tr.Notice != nil {
				gotKind = tr.Notice.Kind
			}
			if tr.Session.Status != tc.want.status || gotKind != tc.want.notice || tr.Session.CancelReason != tc.want.reason {
				t.Fatalf("status %s, notice %s, reason %s; want %+v", tr.Session.Status, gotKind, tr.Session.CancelReason, *tc.want)
			}
			if (len(tr.HeldParticipants) == attendance.FixedMemberCount) != tc.want.held {
				t.Fatalf("held participants = %v, want held=%t", tr.HeldParticipants, tc.want.held)
			}
			if (tr.Session.ReminderSentAt != nil) != tc.want.held ||
				(tc.want.held && (!tr.Session.ReminderSentAt.Equal(tc.now) || tr.Session.ReminderSentAt.Location() != attendance.JST)) {
				t.Fatalf("reminder_sent_at = %v, want JST snapshot: %t", tr.Session.ReminderSentAt, tc.want.held)
			}
			if tr.Notice != nil && tr.Notice.LegacyID != "" {
				t.Fatalf("canonical session should omit legacy_id, got %q", tr.Notice.LegacyID)
			}
		})
	}
}

// answerSet is how the four members answered a session at its deadline.
type answerSet int

const (
	allTimed  answerSet = iota // Every member chose a time.
	oneMissed                  // One member never answered.
	oneAbsent                  // One member chose absent.
)

func (a answerSet) String() string {
	return [...]string{"all timed", "one missed", "one absent"}[a]
}

// dueCase is one point of the settlement input space. Every case is a
// migrated session, so its notices must carry the legacy ID.
type dueCase struct {
	date    attendance.Date
	status  attendance.Status
	source  attendance.Source
	latest  attendance.Choice // The latest time chosen; the others chose 22:00.
	answers answerSet
	now     time.Time
}

const (
	dueSessionID = attendance.SessionID("11111111-2222-4333-8444-555555555555")
	dueLegacyID  = "22222222-3333-4444-8555-666666666666"
)

func (c dueCase) String() string {
	return fmt.Sprintf("date=%s status=%s source=%s latest=%s answers=%s now=%s",
		c.date, c.status, c.source, c.latest, c.answers, c.now.Format(time.RFC3339Nano))
}

// startAt is the start the four answers lead to: the latest chosen time.
func (c dueCase) startAt() time.Time {
	clock := map[attendance.Choice]struct{ hour, minute int }{
		attendance.ChoiceT2200: {22, 0},
		attendance.ChoiceT2230: {22, 30},
		attendance.ChoiceT2300: {23, 0},
		attendance.ChoiceT2330: {23, 30},
	}[c.latest]
	return c.date.AtTime(clock.hour, clock.minute)
}

func (c dueCase) view(roster attendance.Roster) attendance.SessionView {
	s := attendance.Session{
		ID: dueSessionID, LegacyID: dueLegacyID, CandidateDate: c.date,
		Source: c.source, Status: c.status, DeadlineAt: c.date.AtTime(21, 30),
	}
	if c.status == attendance.StatusDecided {
		start := c.startAt()
		s.DecidedStartAt = new(start.UTC())
		s.ReminderAt = new(start.Add(-15 * time.Minute).UTC())
	}
	responses := []attendance.Response{
		{MemberID: roster.Members[0].UserID, Choice: attendance.ChoiceT2200},
		{MemberID: roster.Members[1].UserID, Choice: c.latest},
		{MemberID: roster.Members[2].UserID, Choice: attendance.ChoiceT2200},
		{MemberID: roster.Members[3].UserID, Choice: attendance.ChoiceT2200},
	}
	switch c.answers {
	case allTimed:
	case oneMissed:
		responses = responses[:3]
	case oneAbsent:
		responses[2].Choice = attendance.ChoiceAbsent
	}
	return attendance.SessionView{Session: s, Responses: responses}
}

// want is the independent oracle: the settlement docs/requirements.md
// specifies for c, from the clock times it states rather than the package's
// slot, deadline and reminder helpers.
func (c dueCase) want(v attendance.SessionView) (attendance.DueTransition, bool) {
	s := v.Session
	start := c.startAt()
	reminder := start.Add(-15 * time.Minute) // The reminder goes 15 minutes before the start.
	notice := attendance.NoticePayload{SessionID: dueSessionID, LegacyID: dueLegacyID}

	switch c.status {
	case attendance.StatusAsking:
		if c.now.Before(c.date.AtTime(21, 30)) {
			return attendance.DueTransition{}, false
		}
		if c.answers != allTimed {
			// Cancelled at 21:30. A Friday weekly auto session moves to
			// Saturday while Saturday 21:30 is still ahead. A Saturday
			// session reports its own reason.
			s.Status, s.CancelReason, notice.Kind = attendance.StatusCompleted, attendance.CancelReasonDeadlineUnanswered, attendance.NoticeKindCancelled
			if c.source == attendance.SourceWeeklyAuto && c.date.Weekday() == time.Friday && c.now.Before(c.date.AddDays(1).AtTime(21, 30)) {
				s.Status, notice.Kind = attendance.StatusPostponed, attendance.NoticeKindPostponed
			}
			if c.source == attendance.SourcePostponed {
				s.CancelReason = attendance.CancelReasonSaturdayCancelled
			}
			notice.CancelReason = s.CancelReason
			return attendance.DueTransition{Session: s, Notice: &notice}, true
		}
		// Held at the latest chosen time. With less than ten minutes left
		// before the reminder, the reminder is skipped and the event is
		// recorded at once.
		s.Status, s.DecidedStartAt, s.ReminderAt = attendance.StatusDecided, &start, &reminder
		notice.Kind, notice.StartAt = attendance.NoticeKindDecided, &start
		for _, r := range v.Responses {
			notice.Participants = append(notice.Participants, attendance.NoticeParticipant{MemberID: r.MemberID, Choice: r.Choice})
		}
		var held []attendance.MemberID
		if reminder.Sub(c.now) < 10*time.Minute {
			s.Status, s.ReminderSentAt = attendance.StatusCompleted, &c.now
			held = c.memberIDs(v)
		}
		return attendance.DueTransition{Session: s, HeldParticipants: held, Notice: &notice}, true
	case attendance.StatusDecided:
		if c.now.Before(reminder) {
			return attendance.DueTransition{}, false
		}
		// Completed at the reminder. The reminder itself is sent only while
		// the start is still ahead.
		s.Status, s.ReminderSentAt = attendance.StatusCompleted, &c.now
		tr := attendance.DueTransition{Session: s, HeldParticipants: c.memberIDs(v)}
		if c.now.Before(start) {
			notice.Kind, notice.StartAt = attendance.NoticeKindReminder, &start
			for _, id := range tr.HeldParticipants {
				notice.Participants = append(notice.Participants, attendance.NoticeParticipant{MemberID: id})
			}
			tr.Notice = &notice
		}
		return tr, true
	case "", attendance.StatusCompleted, attendance.StatusPostponed, attendance.StatusSkipped:
		// No timer runs in these states.
	}
	return attendance.DueTransition{}, false
}

func (dueCase) memberIDs(v attendance.SessionView) []attendance.MemberID {
	ids := make([]attendance.MemberID, len(v.Responses))
	for i, r := range v.Responses {
		ids[i] = r.MemberID
	}
	return ids
}

// dueCases enumerates the product of dates, statuses, sources, latest
// choices, answer sets and the instants around every boundary of a case.
func dueCases(t *testing.T) []dueCase {
	t.Helper()
	var cases []dueCase
	for _, date := range []attendance.Date{mustDate(t, "2026-11-27"), mustDate(t, "2026-11-28")} {
		deadline, saturdayCutoff := date.AtTime(21, 30), date.AddDays(1).AtTime(21, 30)
		for _, status := range allStatuses {
			for _, source := range allSources {
				for _, latest := range timeChoices {
					for _, answers := range []answerSet{allTimed, oneMissed, oneAbsent} {
						// Only a session whose four members all chose a time is DECIDED.
						if status == attendance.StatusDecided && answers != allTimed {
							continue
						}
						c := dueCase{date: date, status: status, source: source, latest: latest, answers: answers}
						start := c.startAt()
						reminder := start.Add(-15 * time.Minute)
						skipFrom := reminder.Add(-10 * time.Minute)
						for _, now := range []time.Time{
							deadline.Add(-time.Microsecond), deadline,
							skipFrom, skipFrom.Add(time.Microsecond),
							reminder.Add(-time.Microsecond), reminder,
							start.Add(-time.Microsecond), start,
							saturdayCutoff.Add(-time.Microsecond), saturdayCutoff,
						} {
							c.now = now
							cases = append(cases, c)
						}
					}
				}
			}
		}
	}
	return cases
}

// TestSettleDueMatchesSpecification proves, over every dueCase, that
// SettleDue returns exactly the transition the independent oracle derives from
// docs/requirements.md: every field of the session, the held members and the
// notice. The instants that are snapshots must be in JST.
func TestSettleDueMatchesSpecification(t *testing.T) {
	t.Parallel()
	roster := fourMembers()
	for _, c := range dueCases(t) {
		v := c.view(roster)
		got, ok := v.SettleDue(c.now.UTC(), roster)
		want, wantOK := c.want(v)
		if ok != wantOK {
			t.Fatalf("%v: ok = %t, want %t", c, ok, wantOK)
		}
		if !ok {
			continue
		}
		fieldtest.Assert(t, c.String(), got, want)
		if at := got.Session.ReminderSentAt; at != nil && at.Location() != attendance.JST {
			t.Fatalf("%v: reminder_sent_at = %v, want JST", c, at)
		}
		if got.Notice != nil {
			if at := got.Notice.StartAt; at != nil && at.Location() != attendance.JST {
				t.Fatalf("%v: notice start_at = %v, want JST", c, at)
			}
			if key, want := got.Notice.DedupeKey(), dueLegacyID+":"+string(got.Notice.Kind); key != want {
				t.Fatalf("%v: notice dedupe key = %q, want %q", c, key, want)
			}
		}
	}
}

func TestSettleDueParticipantResolution(t *testing.T) {
	t.Parallel()
	date := mustDate(t, "2026-11-27")
	start := date.AtTime(22, 0)
	reminder := date.AtTime(21, 45)
	// Intentionally non-alphabetical user IDs to verify roster order is kept.
	roster := attendance.Roster{Members: []attendance.Member{
		{UserID: "60", Index: 0},
		{UserID: "30", Index: 1},
		{UserID: "50", Index: 2},
		{UserID: "40", Index: 3},
	}}
	// Simulated ORDER BY m.user_id plus an unrelated migrated response.
	responses := []attendance.Response{
		{MemberID: "30", Choice: attendance.ChoiceT2200},
		{MemberID: "40", Choice: attendance.ChoiceT2200},
		{MemberID: "50", Choice: attendance.ChoiceT2200},
		{MemberID: "60", Choice: attendance.ChoiceT2200},
		{MemberID: "99", Choice: attendance.ChoiceT2330},
	}
	decided := attendance.Session{
		ID: "11111111-2222-4333-8444-555555555555", CandidateDate: date,
		Status: attendance.StatusDecided, DecidedStartAt: &start, ReminderAt: &reminder,
	}

	// Matching roster preserves config order and excludes extra response rows.
	tr, ok := attendance.SessionView{Session: decided, Responses: responses}.SettleDue(reminder, roster)
	wantOrder := []attendance.MemberID{"60", "30", "50", "40"}
	if !ok || !slices.Equal(tr.HeldParticipants, wantOrder) {
		t.Fatalf("roster order: ok=%t held=%v want %v", ok, tr.HeldParticipants, wantOrder)
	}
	if tr.Notice == nil || len(tr.Notice.Participants) != 4 || tr.Notice.Participants[0].MemberID != "60" {
		t.Fatalf("reminder participants did not keep roster order: %+v", tr.Notice)
	}

	// If the roster changed while DECIDED, the 4 frozen responders are preserved.
	rotated := attendance.Roster{Members: []attendance.Member{
		{UserID: "70", Index: 0},
		{UserID: "30", Index: 1},
		{UserID: "50", Index: 2},
		{UserID: "40", Index: 3},
	}}
	tr, ok = attendance.SessionView{Session: decided, Responses: responses[:4]}.SettleDue(reminder, rotated)
	wantFrozen := []attendance.MemberID{"30", "40", "50", "60"}
	if !ok || !slices.Equal(tr.HeldParticipants, wantFrozen) {
		t.Fatalf("rotated roster: ok=%t held=%v want %v", ok, tr.HeldParticipants, wantFrozen)
	}

	// Corrupted DECIDED rows (missing timestamps or fewer than 4 timed responders) fail cleanly.
	for name, bad := range map[string]attendance.SessionView{
		"nil reminder_at":      {Session: attendance.Session{Status: attendance.StatusDecided, DecidedStartAt: &start}, Responses: responses[:4]},
		"nil decided_start_at": {Session: attendance.Session{Status: attendance.StatusDecided, ReminderAt: &reminder}, Responses: responses[:4]},
		"only three timed":     {Session: decided, Responses: responses[:3]},
	} {
		if _, ok := bad.SettleDue(reminder, roster); ok {
			t.Errorf("%s: expected ok=false", name)
		}
	}
}
