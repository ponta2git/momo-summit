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
	before := deadline.Add(-time.Microsecond)

	tests := []struct {
		name      string
		session   attendance.Session
		now       time.Time
		messageID string
		want      attendance.OutcomeKind
	}{
		{
			name:      "non-asking wins over expired and missing message",
			session:   attendance.Session{Status: attendance.StatusCompleted, DeadlineAt: deadline},
			now:       deadline,
			messageID: "old",
			want:      attendance.OutcomeRejectedNotActive,
		},
		{
			name:      "exact deadline is expired before checking message",
			session:   attendance.Session{Status: attendance.StatusAsking, DeadlineAt: deadline},
			now:       deadline,
			messageID: "old",
			want:      attendance.OutcomeRejectedExpired,
		},
		{
			name:      "unbound ask_message_id is pending",
			session:   attendance.Session{Status: attendance.StatusAsking, DeadlineAt: deadline},
			now:       before,
			messageID: "1",
			want:      attendance.OutcomeRejectedPendingMsg,
		},
		{
			name:      "different message id is stale",
			session:   attendance.Session{Status: attendance.StatusAsking, DeadlineAt: deadline, AskMessageID: "2"},
			now:       before,
			messageID: "1",
			want:      attendance.OutcomeRejectedStaleMsg,
		},
		{
			name:      "matching active session before deadline is accepted",
			session:   attendance.Session{Status: attendance.StatusAsking, DeadlineAt: deadline, AskMessageID: "2"},
			now:       before,
			messageID: "2",
			want:      attendance.OutcomeAccepted,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.session.CheckAnswer(tc.now, tc.messageID); got != tc.want {
				t.Errorf("CheckAnswer = %s, want %s", got, tc.want)
			}
		})
	}
}
