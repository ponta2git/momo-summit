package attendance_test

import (
	"slices"
	"testing"
	"time"

	"momo-summit/internal/attendance"
)

func fourMembers() attendance.Roster {
	return attendance.Roster{Members: []attendance.Member{
		{UserID: "1", Index: 0},
		{UserID: "2", Index: 1},
		{UserID: "3", Index: 2},
		{UserID: "4", Index: 3},
	}}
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
}

func TestStartSlotExhaustive(t *testing.T) {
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

		// Reordering and surrounding outsider rows (absent or latest slot) must not affect the result.
		withOutsiders := make([]attendance.Response, 0, len(responses)+2)
		withOutsiders = append(withOutsiders, attendance.Response{MemberID: "8", Choice: attendance.ChoiceAbsent})
		for _, response := range slices.Backward(responses) {
			withOutsiders = append(withOutsiders, response)
		}
		withOutsiders = append(withOutsiders, attendance.Response{MemberID: "9", Choice: attendance.ChoiceT2330})
		if got, ok := attendance.StartSlot(roster, withOutsiders); got != want || ok != (want != "") {
			t.Fatalf("choices %q, reversed with outsiders: got (%q, %t), want (%q, %t)", choices, got, ok, want, want != "")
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

func TestSettleDueBoundaries(t *testing.T) {
	t.Parallel()
	roster := fourMembers()
	date, err := attendance.ParseDate("2026-11-27")
	if err != nil {
		t.Fatal(err)
	}
	const asking, decided, completed = attendance.StatusAsking, attendance.StatusDecided, attendance.StatusCompleted
	const decisionPost, reminderPost, cancelPost = attendance.NoticeKindDecided, attendance.NoticeKindReminder, attendance.NoticeKindCancelled
	deadline, start, reminder := date.AtTime(21, 30), date.AtTime(22, 0), date.AtTime(21, 45)
	for _, tc := range []struct {
		name       string
		status     attendance.Status
		now        time.Time
		missing    bool
		source     attendance.Source
		wantStatus attendance.Status
		notice     attendance.NoticeKind
		reason     attendance.CancelReason
	}{
		{"deadline just before", asking, deadline.Add(-time.Microsecond), false, attendance.SourceManual, asking, "", ""},
		{"deadline exact", asking, deadline, false, attendance.SourceManual, decided, decisionPost, ""},
		{"manual unanswered", asking, deadline, true, attendance.SourceManual, completed, cancelPost, attendance.CancelReasonDeadlineUnanswered},
		{"postponed unanswered", asking, deadline, true, attendance.SourcePostponed, completed, cancelPost, attendance.CancelReasonSaturdayCancelled},
		{"ten minutes to reminder", asking, date.AtTime(21, 35), false, attendance.SourceManual, decided, decisionPost, ""},
		{"less than ten minutes", asking, date.AtTime(21, 35).Add(time.Microsecond), false, attendance.SourceManual, completed, decisionPost, ""},
		{"reminder just before", decided, reminder.Add(-time.Microsecond), false, attendance.SourceManual, decided, "", ""},
		{"reminder exact", decided, reminder, false, attendance.SourceManual, completed, reminderPost, ""},
		{"start just before", decided, start.Add(-time.Microsecond), false, attendance.SourceManual, completed, reminderPost, ""},
		{"start exact", decided, start, false, attendance.SourceManual, completed, "", ""},
		{"already completed", completed, reminder, false, attendance.SourceManual, completed, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := attendance.Session{CandidateDate: date, Source: tc.source, Status: tc.status, DeadlineAt: deadline}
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
			next, notice := v.SettleDue(tc.now.UTC(), roster)
			if next.Status != tc.wantStatus || notice != tc.notice || next.CancelReason != tc.reason {
				t.Fatalf("status %s, notice %s, reason %s", next.Status, notice, next.CancelReason)
			}
			wantRecorded := tc.status != completed && tc.wantStatus == completed && tc.reason == ""
			if (next.ReminderSentAt != nil) != wantRecorded || (wantRecorded && !next.ReminderSentAt.Equal(tc.now)) {
				t.Fatalf("reminder_sent_at = %v, want recorded at snapshot: %t", next.ReminderSentAt, wantRecorded)
			}
		})
	}
}
