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

func TestSessionCloseAbsentAndCancel(t *testing.T) {
	t.Parallel()
	friday, err := attendance.ParseDate("2027-12-31") // Year boundary: 2027-W52 -> 2028-01-01
	if err != nil {
		t.Fatal(err)
	}
	saturday, err := attendance.ParseDate("2026-11-28")
	if err != nil {
		t.Fatal(err)
	}
	parentWeek, err := attendance.ParseWeekKey("2027-W51") // Distinct from calendar week to verify inheritance.
	if err != nil {
		t.Fatal(err)
	}
	const (
		canonicalID = attendance.SessionID("11111111-2222-4333-8444-555555555555")
		migratedID  = "22222222-3333-4444-8555-666666666666"
		actor       = attendance.MemberID("323456789012345678")
		channelID   = "223456789012345678"
	)
	for _, date := range []attendance.Date{friday, saturday} {
		satCutoff := date.AddDays(1).AtTime(21, 30)
		for _, now := range []time.Time{date.AtTime(15, 0), satCutoff.Add(-time.Microsecond), satCutoff} {
			for _, legacyID := range []string{string(canonicalID), migratedID} {
				wantLegacyField := ""
				if legacyID != string(canonicalID) {
					wantLegacyField = legacyID
				}
				for _, source := range []attendance.Source{
					attendance.SourceManual,
					attendance.SourceWeeklyAuto,
					attendance.SourcePostponed,
					attendance.SourceLegacy,
				} {
					s := attendance.Session{
						ID: canonicalID, LegacyID: legacyID, WeekKey: parentWeek,
						CandidateDate: date, Source: source, ChannelID: channelID,
						Status: attendance.StatusAsking,
					}

					closed, notice := s.CloseAbsent(now.UTC())
					wantPostponed := source == attendance.SourceWeeklyAuto && date.Weekday() == time.Friday && now.Before(satCutoff)
					wantStatus := attendance.StatusCompleted
					wantKind := attendance.NoticeKindCancelled
					if wantPostponed {
						wantStatus, wantKind = attendance.StatusPostponed, attendance.NoticeKindPostponed
					}
					wantAbsentReason := attendance.CancelReasonAbsent
					if source == attendance.SourcePostponed {
						wantAbsentReason = attendance.CancelReasonSaturdayCancelled
					}
					if closed.Status != wantStatus || closed.CancelReason != wantAbsentReason {
						t.Fatalf("CloseAbsent(%s,%s,%v): session = (%s, %s), want (%s, %s)", date, source, now, closed.Status, closed.CancelReason, wantStatus, wantAbsentReason)
					}
					wantAbsentNotice := attendance.NoticePayload{
						Kind:         wantKind,
						SessionID:    canonicalID,
						LegacyID:     wantLegacyField,
						CancelReason: wantAbsentReason,
					}
					if notice.Kind != wantAbsentNotice.Kind || notice.SessionID != wantAbsentNotice.SessionID ||
						notice.LegacyID != wantAbsentNotice.LegacyID || notice.CancelReason != wantAbsentNotice.CancelReason ||
						notice.ActorUserID != "" || notice.CandidateDate != "" {
						t.Fatalf("CloseAbsent(%s,%s,legacy=%s): notice = %+v, want %+v", date, source, legacyID, notice, wantAbsentNotice)
					}
					child, hasChild := closed.PostponedChild()
					if hasChild != wantPostponed {
						t.Fatalf("PostponedChild(%s,%s,%v) = %t, want %t", date, source, now, hasChild, wantPostponed)
					}
					if hasChild {
						wantChildDate := date.AddDays(1)
						if child.WeekKey != parentWeek || child.CandidateDate != wantChildDate ||
							child.Source != attendance.SourcePostponed || child.ParentSessionID != canonicalID ||
							child.PostponeCount != attendance.MaxPostponeCount || child.ChannelID != channelID ||
							child.Status != attendance.StatusAsking || !child.DeadlineAt.Equal(attendance.DeadlineOf(wantChildDate)) {
							t.Fatalf("PostponedChild(%s) = %+v", date, child)
						}
					}

					cancelled, cancelNotice := s.CloseCancel(actor)
					if cancelled.Status != attendance.StatusCompleted || cancelled.CancelReason != attendance.CancelReasonManualCancelled {
						t.Fatalf("CloseCancel(%s): session = (%s, %s)", source, cancelled.Status, cancelled.CancelReason)
					}
					if _, hasChild := cancelled.PostponedChild(); hasChild {
						t.Fatalf("CloseCancel(%s) must never produce a postponed child", source)
					}
					if cancelNotice.Kind != attendance.NoticeKindManualCancelled || cancelNotice.SessionID != canonicalID ||
						cancelNotice.LegacyID != wantLegacyField || cancelNotice.CandidateDate != date.String() ||
						cancelNotice.ActorUserID != actor || cancelNotice.CancelReason != "" {
						t.Fatalf("CloseCancel(%s, legacy=%s): notice = %+v", source, legacyID, cancelNotice)
					}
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
	const sessionID = attendance.SessionID("11111111-2222-4333-8444-555555555555")
	const asking, decided, completed = attendance.StatusAsking, attendance.StatusDecided, attendance.StatusCompleted
	const decisionPost, reminderPost, cancelPost = attendance.NoticeKindDecided, attendance.NoticeKindReminder, attendance.NoticeKindCancelled
	deadline, start, reminder := date.AtTime(21, 30), date.AtTime(22, 0), date.AtTime(21, 45)
	for _, tc := range []struct {
		name       string
		status     attendance.Status
		now        time.Time
		missing    bool
		source     attendance.Source
		wantOK     bool
		wantStatus attendance.Status
		notice     attendance.NoticeKind
		reason     attendance.CancelReason
		wantHeld   bool
	}{
		{"deadline just before", asking, deadline.Add(-time.Microsecond), false, attendance.SourceManual, false, "", "", "", false},
		{"deadline exact", asking, deadline, false, attendance.SourceManual, true, decided, decisionPost, "", false},
		{"manual unanswered", asking, deadline, true, attendance.SourceManual, true, completed, cancelPost, attendance.CancelReasonDeadlineUnanswered, false},
		{"Friday recovered just before Saturday cutoff", asking, date.AddDays(1).AtTime(21, 30).Add(-time.Microsecond), true, attendance.SourceWeeklyAuto, true, attendance.StatusPostponed, attendance.NoticeKindPostponed, attendance.CancelReasonDeadlineUnanswered, false},
		{"Friday recovered at Saturday cutoff", asking, date.AddDays(1).AtTime(21, 30), true, attendance.SourceWeeklyAuto, true, completed, cancelPost, attendance.CancelReasonDeadlineUnanswered, false},
		{"postponed unanswered", asking, deadline, true, attendance.SourcePostponed, true, completed, cancelPost, attendance.CancelReasonSaturdayCancelled, false},
		{"ten minutes to reminder", asking, date.AtTime(21, 35), false, attendance.SourceManual, true, decided, decisionPost, "", false},
		{"less than ten minutes", asking, date.AtTime(21, 35).Add(time.Microsecond), false, attendance.SourceManual, true, completed, decisionPost, "", true},
		{"reminder just before", decided, reminder.Add(-time.Microsecond), false, attendance.SourceManual, false, "", "", "", false},
		{"reminder exact", decided, reminder, false, attendance.SourceManual, true, completed, reminderPost, "", true},
		{"start just before", decided, start.Add(-time.Microsecond), false, attendance.SourceManual, true, completed, reminderPost, "", true},
		{"start exact", decided, start, false, attendance.SourceManual, true, completed, "", "", true},
		{"already completed", completed, reminder, false, attendance.SourceManual, false, "", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := attendance.Session{ID: sessionID, LegacyID: string(sessionID), CandidateDate: date, Source: tc.source, Status: tc.status, DeadlineAt: deadline}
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
			if ok != tc.wantOK {
				t.Fatalf("ok = %t, want %t (transition %+v)", ok, tc.wantOK, tr)
			}
			if !ok {
				return
			}
			var gotKind attendance.NoticeKind
			if tr.Notice != nil {
				gotKind = tr.Notice.Kind
			}
			if tr.Session.Status != tc.wantStatus || gotKind != tc.notice || tr.Session.CancelReason != tc.reason {
				t.Fatalf("status %s, notice %s, reason %s", tr.Session.Status, gotKind, tr.Session.CancelReason)
			}
			if (len(tr.HeldParticipants) == attendance.FixedMemberCount) != tc.wantHeld {
				t.Fatalf("held participants = %v, wantHeld=%t", tr.HeldParticipants, tc.wantHeld)
			}
			if (tr.Session.ReminderSentAt != nil) != tc.wantHeld ||
				(tc.wantHeld && (!tr.Session.ReminderSentAt.Equal(tc.now) || tr.Session.ReminderSentAt.Location() != attendance.JST)) {
				t.Fatalf("reminder_sent_at = %v, want JST snapshot: %t", tr.Session.ReminderSentAt, tc.wantHeld)
			}
			if tr.Notice != nil && tr.Notice.LegacyID != "" {
				t.Fatalf("canonical session should omit legacy_id, got %q", tr.Notice.LegacyID)
			}
		})
	}
}

// TestSettleDueExhaustive proves specification equivalence across the product
// of session states, sources, answer completeness, all four start slots, and
// critical deadline/reminder/start boundary instants using an independent oracle.
func TestSettleDueExhaustive(t *testing.T) {
	t.Parallel()
	roster := fourMembers()
	friday, err := attendance.ParseDate("2026-11-27")
	if err != nil {
		t.Fatal(err)
	}
	saturday, err := attendance.ParseDate("2026-11-28")
	if err != nil {
		t.Fatal(err)
	}
	const sessionID = attendance.SessionID("11111111-2222-4333-8444-555555555555")
	const legacyID = "22222222-3333-4444-8555-666666666666"

	statuses := []attendance.Status{"", attendance.StatusAsking, attendance.StatusDecided, attendance.StatusCompleted, attendance.StatusPostponed, attendance.StatusSkipped}
	sources := []attendance.Source{attendance.SourceManual, attendance.SourceWeeklyAuto, attendance.SourcePostponed, attendance.SourceLegacy}
	slots := []struct {
		choice   attendance.Choice
		hour     int
		minute   int
		remHour  int
		remMin   int
		omitHour int
		omitMin  int
	}{
		{attendance.ChoiceT2200, 22, 0, 21, 45, 21, 35},
		{attendance.ChoiceT2230, 22, 30, 22, 15, 22, 5},
		{attendance.ChoiceT2300, 23, 0, 22, 45, 22, 35},
		{attendance.ChoiceT2330, 23, 30, 23, 15, 23, 5},
	}
	const (
		answersAllTimed = iota
		answersMissingOne
		answersOneAbsent
	)

	for _, date := range []attendance.Date{friday, saturday} {
		deadline := date.AtTime(21, 30)
		nextDayCutoff := date.AddDays(1).AtTime(21, 30)
		for _, status := range statuses {
			for _, source := range sources {
				for _, slot := range slots {
					startAt := date.AtTime(slot.hour, slot.minute)
					remAt := date.AtTime(slot.remHour, slot.remMin)
					omitBoundary := date.AtTime(slot.omitHour, slot.omitMin)
					instants := []time.Time{
						deadline.Add(-time.Microsecond),
						deadline,
						omitBoundary,
						omitBoundary.Add(time.Microsecond),
						remAt.Add(-time.Microsecond),
						remAt,
						startAt.Add(-time.Microsecond),
						startAt,
						nextDayCutoff.Add(-time.Microsecond),
						nextDayCutoff,
					}
					for _, answerCase := range []int{answersAllTimed, answersMissingOne, answersOneAbsent} {
						if status == attendance.StatusDecided && answerCase != answersAllTimed {
							continue
						}
						responses := []attendance.Response{
							{MemberID: roster.Members[0].UserID, Choice: attendance.ChoiceT2200},
							{MemberID: roster.Members[1].UserID, Choice: slot.choice},
							{MemberID: roster.Members[2].UserID, Choice: attendance.ChoiceT2200},
							{MemberID: roster.Members[3].UserID, Choice: attendance.ChoiceT2200},
						}
						switch answerCase {
						case answersMissingOne:
							responses = responses[:3]
						case answersOneAbsent:
							responses[2].Choice = attendance.ChoiceAbsent
						}
						for _, now := range instants {
							s := attendance.Session{
								ID: sessionID, LegacyID: legacyID, CandidateDate: date,
								Source: source, Status: status, DeadlineAt: deadline,
							}
							if status == attendance.StatusDecided {
								s.DecidedStartAt = new(startAt.UTC())
								s.ReminderAt = new(remAt.UTC())
							}
							tr, ok := attendance.SessionView{Session: s, Responses: responses}.SettleDue(now.UTC(), roster)

							// Independent oracle derived directly from docs/requirements.md.
							var (
								wantOK     bool
								wantStatus attendance.Status
								wantReason attendance.CancelReason
								wantHeld   bool
								wantNotice attendance.NoticeKind
							)
							switch status {
							case attendance.StatusAsking:
								if !now.Before(deadline) {
									wantOK = true
									switch {
									case answerCase != answersAllTimed:
										wantStatus = attendance.StatusCompleted
										wantNotice = attendance.NoticeKindCancelled
										wantReason = attendance.CancelReasonDeadlineUnanswered
										if source == attendance.SourceWeeklyAuto && date.Weekday() == time.Friday && now.Before(nextDayCutoff) {
											wantStatus, wantNotice = attendance.StatusPostponed, attendance.NoticeKindPostponed
										}
										if source == attendance.SourcePostponed {
											wantReason = attendance.CancelReasonSaturdayCancelled
										}
									case now.After(omitBoundary):
										wantStatus = attendance.StatusCompleted
										wantHeld = true
										wantNotice = attendance.NoticeKindDecided
									default:
										wantStatus = attendance.StatusDecided
										wantNotice = attendance.NoticeKindDecided
									}
								}
							case attendance.StatusDecided:
								if !now.Before(remAt) {
									wantOK = true
									wantStatus = attendance.StatusCompleted
									wantHeld = true
									if now.Before(startAt) {
										wantNotice = attendance.NoticeKindReminder
									}
								}
							case "", attendance.StatusCompleted, attendance.StatusPostponed, attendance.StatusSkipped:
							}

							if ok != wantOK {
								t.Fatalf("date=%s status=%s source=%s slot=%s answers=%d now=%s: ok=%t want %t",
									date, status, source, slot.choice, answerCase, now.Format(time.RFC3339Nano), ok, wantOK)
							}
							if !ok {
								continue
							}
							var gotNotice attendance.NoticeKind
							if tr.Notice != nil {
								gotNotice = tr.Notice.Kind
							}
							if tr.Session.Status != wantStatus || tr.Session.CancelReason != wantReason ||
								gotNotice != wantNotice || (len(tr.HeldParticipants) == 4) != wantHeld {
								t.Fatalf("date=%s status=%s source=%s slot=%s answers=%d now=%s: got (%s,%s,%s,held=%d) want (%s,%s,%s,held=%t)",
									date, status, source, slot.choice, answerCase, now.Format(time.RFC3339Nano),
									tr.Session.Status, tr.Session.CancelReason, gotNotice, len(tr.HeldParticipants),
									wantStatus, wantReason, wantNotice, wantHeld)
							}
							if tr.Notice != nil {
								if tr.Notice.LegacyID != legacyID || tr.Notice.DedupeKey() != legacyID+":"+string(wantNotice) {
									t.Fatalf("notice legacy key mismatch: %+v", tr.Notice)
								}
								if wantNotice == attendance.NoticeKindDecided && (tr.Notice.StartAt == nil || !tr.Notice.StartAt.Equal(startAt) || tr.Notice.StartAt.Location() != attendance.JST) {
									t.Fatalf("decided notice start_at = %v, want %v in JST", tr.Notice.StartAt, startAt)
								}
								if wantNotice == attendance.NoticeKindReminder {
									if tr.Notice.StartAt == nil || !tr.Notice.StartAt.Equal(startAt) || tr.Notice.StartAt.Location() != attendance.JST {
										t.Fatalf("reminder notice start_at = %v, want %v in JST", tr.Notice.StartAt, startAt)
									}
									for _, p := range tr.Notice.Participants {
										if p.Choice != "" {
											t.Fatalf("reminder participant should omit choice: %+v", p)
										}
									}
								}
							}
							if wantHeld && (tr.Session.ReminderSentAt == nil || !tr.Session.ReminderSentAt.Equal(now) || tr.Session.ReminderSentAt.Location() != attendance.JST) {
								t.Fatalf("reminder_sent_at = %v, want %v in JST", tr.Session.ReminderSentAt, now)
							}
						}
					}
				}
			}
		}
	}
}

func TestSettleDueParticipantResolution(t *testing.T) {
	t.Parallel()
	date, err := attendance.ParseDate("2026-11-27")
	if err != nil {
		t.Fatal(err)
	}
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
