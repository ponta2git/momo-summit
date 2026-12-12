package ui_test

import (
	"strings"
	"testing"
	"time"

	"momo-summit/internal/attendance"
	"momo-summit/internal/discord"
	"momo-summit/internal/ui"
)

func TestRenderStatus(t *testing.T) {
	t.Parallel()
	roster := testRoster()
	now := jst2026(time.November, 27, 10, 5).Add(42 * time.Second)
	week := attendance.WeekKeyFromTime(now)
	stoppedAt := jst2026(time.November, 24, 20, 0)
	friday := mustDate(t, "2026-11-27")
	saturday := mustDate(t, "2026-11-28")
	thursday := mustDate(t, "2026-11-26")
	start := jst2026(time.November, 26, 23, 0)
	reminder := start.Add(-attendance.ReminderLead)

	tests := []struct {
		name string
		snap attendance.StatusSnapshot
		want []string
	}{
		{
			name: "nothing this week",
			snap: attendance.StatusSnapshot{Week: week},
			want: []string{
				"📋 出欠確認の状態",
				"現在時刻: 2026-11-27(金) 10:05 JST",
				"今週（2026-W48）の金曜自動募集: 未作成",
				"進行中の募集: なし",
			},
		},
		{
			name: "stopped by a member",
			snap: attendance.StatusSnapshot{Week: week, WeeklySchedule: &attendance.WeeklySchedule{
				WeekKey: week, DisabledAt: &stoppedAt, DisabledBy: roster.Members[1].UserID,
			}},
			want: []string{
				"📋 出欠確認の状態",
				"現在時刻: 2026-11-27(金) 10:05 JST",
				"今週（2026-W48）の金曜自動募集: 停止済み（実行: メンバーB）",
				"進行中の募集: なし",
			},
		},
		{
			name: "stopped without a recorded actor",
			snap: attendance.StatusSnapshot{Week: week, WeeklySchedule: &attendance.WeeklySchedule{
				WeekKey: week, DisabledAt: &stoppedAt,
			}},
			want: []string{
				"📋 出欠確認の状態",
				"現在時刻: 2026-11-27(金) 10:05 JST",
				"今週（2026-W48）の金曜自動募集: 停止済み（実行者不明）",
				"進行中の募集: なし",
			},
		},
		{
			name: "unknown recruitment source and stop actor outside the current roster",
			snap: attendance.StatusSnapshot{
				Week: week,
				WeeklySchedule: &attendance.WeeklySchedule{
					WeekKey: week, DisabledAt: &stoppedAt, DisabledBy: "723456789012345678",
				},
				ActiveSession: &attendance.SessionView{
					Session: attendance.Session{
						CandidateDate: friday, Status: attendance.StatusAsking, DeadlineAt: attendance.DeadlineOf(friday),
					},
				},
			},
			want: []string{
				"📋 出欠確認の状態",
				"現在時刻: 2026-11-27(金) 10:05 JST",
				"今週（2026-W48）の金曜自動募集: 停止済み（実行者不明）",
				"進行中の募集: 2026-11-27(金) 起動経路不明・回答受付中（締切 21:30）",
				"回答状況",
				"- メンバーA : 未回答",
				"- メンバーB : 未回答",
				"- メンバーC : 未回答",
				"- メンバーD : 未回答",
			},
		},
		{
			name: "created and asking",
			snap: attendance.StatusSnapshot{
				Week:           week,
				WeeklySchedule: &attendance.WeeklySchedule{WeekKey: week, AutoSessionID: testSessionID},
				ActiveSession: &attendance.SessionView{
					Session: attendance.Session{
						ID: testSessionID, CandidateDate: friday, Source: attendance.SourceWeeklyAuto,
						Status: attendance.StatusAsking, DeadlineAt: attendance.DeadlineOf(friday),
					},
					Responses: answers(roster, attendance.ChoiceT2200, attendance.ChoiceAbsent),
				},
			},
			want: []string{
				"📋 出欠確認の状態",
				"現在時刻: 2026-11-27(金) 10:05 JST",
				"今週（2026-W48）の金曜自動募集: 作成済み",
				"進行中の募集: 2026-11-27(金) 金曜自動募集・回答受付中（締切 21:30）",
				"回答状況",
				"- メンバーA : 22:00",
				"- メンバーB : 今回は欠席",
				"- メンバーC : 未回答",
				"- メンバーD : 未回答",
			},
		},
		{
			name: "postponed Saturday session",
			snap: attendance.StatusSnapshot{
				Week:           week,
				WeeklySchedule: &attendance.WeeklySchedule{WeekKey: week, AutoSessionID: testSessionID},
				ActiveSession: &attendance.SessionView{
					Session: attendance.Session{
						CandidateDate: saturday, Source: attendance.SourcePostponed,
						Status: attendance.StatusAsking, DeadlineAt: attendance.DeadlineOf(saturday),
					},
				},
			},
			want: []string{
				"📋 出欠確認の状態",
				"現在時刻: 2026-11-27(金) 10:05 JST",
				"今週（2026-W48）の金曜自動募集: 作成済み",
				"進行中の募集: 2026-11-28(土) 土曜回（順延）・回答受付中（締切 21:30）",
				"回答状況",
				"- メンバーA : 未回答",
				"- メンバーB : 未回答",
				"- メンバーC : 未回答",
				"- メンバーD : 未回答",
			},
		},
		{
			name: "decided manual session",
			snap: attendance.StatusSnapshot{
				Week: week,
				ActiveSession: &attendance.SessionView{
					Session: attendance.Session{
						ID: testSessionID, CandidateDate: thursday, Source: attendance.SourceManual,
						Status: attendance.StatusDecided, DeadlineAt: attendance.DeadlineOf(thursday),
						DecidedStartAt: &start, ReminderAt: &reminder,
					},
					Responses: answers(roster, attendance.ChoiceT2200, attendance.ChoiceT2300, attendance.ChoiceT2230, attendance.ChoiceT2200),
				},
			},
			want: []string{
				"📋 出欠確認の状態",
				"現在時刻: 2026-11-27(金) 10:05 JST",
				"今週（2026-W48）の金曜自動募集: 未作成",
				"進行中の募集: 2026-11-26(木) 手動募集・開催確定 23:00 開始（リマインド 22:45）",
				"回答状況",
				"- メンバーA : 22:00",
				"- メンバーB : 23:00",
				"- メンバーC : 22:30",
				"- メンバーD : 22:00",
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// The reply is private plain text that pings nobody.
			assertMessage(t, ui.RenderStatus(now.UTC(), tc.snap, roster), discord.Message{Content: strings.Join(tc.want, "\n")})
		})
	}
}
