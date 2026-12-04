package bot

import (
	"bytes"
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
	"momo-summit/internal/ui"
)

const (
	testGuildID   = "123456789012345678"
	testChannelID = "223456789012345678"
	testSessionID = "11111111-2222-4333-8444-555555555555"
)

var testNow = time.Date(2026, time.November, 27, 10, 5, 0, 0, attendance.JST)

func testRoster() attendance.Roster {
	return attendance.Roster{Members: []attendance.Member{
		{UserID: "323456789012345678", DisplayName: "メンバーA", Index: 0},
		{UserID: "423456789012345678", DisplayName: "メンバーB", Index: 1},
		{UserID: "523456789012345678", DisplayName: "メンバーC", Index: 2},
		{UserID: "623456789012345678", DisplayName: "メンバーD", Index: 3},
	}}
}

type dcCall struct {
	method string
	msg    discord.Message
}

// fakeDiscord records the interaction responses in call order.
type fakeDiscord struct {
	mu              sync.Mutex
	calls           []dcCall
	ackErr          error
	afterDeferReply func()
}

func (f *fakeDiscord) record(method string, msg discord.Message) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, dcCall{method: method, msg: msg})
}

func (f *fakeDiscord) recorded() []dcCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]dcCall(nil), f.calls...)
}

func (*fakeDiscord) SyncCommands(context.Context, string, []discord.CommandDef) error { return nil }
func (*fakeDiscord) OpenGateway(context.Context, discord.EventHandler, func(error)) error {
	return nil
}
func (*fakeDiscord) StopIdentify(context.Context) {}
func (*fakeDiscord) CloseGateway(context.Context) {}
func (f *fakeDiscord) SendChannelMessage(_ context.Context, msg discord.Message) (string, error) {
	f.record("SendChannelMessage", msg)
	return "1", nil
}

func (f *fakeDiscord) EditChannelMessage(_ context.Context, _ string, msg discord.Message) error {
	f.record("EditChannelMessage", msg)
	return nil
}

func (f *fakeDiscord) DeferUpdate(context.Context, discord.Interaction) error {
	f.record("DeferUpdate", discord.Message{})
	return f.ackErr
}

func (f *fakeDiscord) DeferReplyEphemeral(context.Context, discord.Interaction) error {
	f.record("DeferReplyEphemeral", discord.Message{})
	if f.afterDeferReply != nil {
		f.afterDeferReply()
	}
	return f.ackErr
}

func (f *fakeDiscord) ReplyEphemeral(_ context.Context, _ discord.Interaction, msg discord.Message) error {
	f.record("ReplyEphemeral", msg)
	return f.ackErr
}

func (f *fakeDiscord) EditReply(_ context.Context, _ discord.Interaction, msg discord.Message) error {
	f.record("EditReply", msg)
	return nil
}

func (f *fakeDiscord) FollowupEphemeral(_ context.Context, _ discord.Interaction, msg discord.Message) error {
	f.record("FollowupEphemeral", msg)
	return nil
}

// fakeReads counts every DB read so tests can assert that none happened.
type fakeReads struct {
	reads    atomic.Int32
	weeks    []attendance.WeekKey
	snapshot attendance.StatusSnapshot
	err      error
}

func (f *fakeReads) LoadWeeklySchedule(_ context.Context, week attendance.WeekKey) (*attendance.WeeklySchedule, error) {
	f.reads.Add(1)
	f.weeks = append(f.weeks, week)
	return f.snapshot.WeeklySchedule, f.err
}

func (f *fakeReads) LoadStatusSnapshot(_ context.Context, week attendance.WeekKey) (attendance.StatusSnapshot, error) {
	f.reads.Add(1)
	f.weeks = append(f.weeks, week)
	return f.snapshot, f.err
}

func (f *fakeReads) LoadActiveSession(context.Context) (*attendance.Session, error) {
	f.reads.Add(1)
	if f.snapshot.ActiveSession == nil {
		return nil, f.err
	}
	return &f.snapshot.ActiveSession.Session, f.err
}

func (f *fakeReads) LoadSessionView(context.Context, attendance.SessionID) (attendance.SessionView, bool, error) {
	f.reads.Add(1)
	return attendance.SessionView{}, false, nil
}

func (*fakeReads) Stats() sql.DBStats { return sql.DBStats{} }

func newTestRouter(phase runtimePhase, reads *fakeReads, dc *fakeDiscord) *router {
	opts := Options{
		GuildID:            testGuildID,
		ChannelID:          testChannelID,
		Roster:             testRoster(),
		Logger:             slog.New(slog.DiscardHandler),
		Clock:              testNow.UTC,
		DiscordAckTimeout:  time.Second,
		DiscordSendTimeout: time.Second,
	}
	var p atomic.Int32
	p.Store(int32(phase))
	return newRouter(reads, newEngine(nil, dc, nil, opts), dc, &p, opts)
}

func button(customID string) discord.Interaction {
	return discord.Interaction{
		ID:        "1",
		Kind:      discord.InteractionKindComponent,
		GuildID:   testGuildID,
		ChannelID: testChannelID,
		UserID:    "323456789012345678",
		MessageID: "723456789012345678",
		CustomID:  customID,
	}
}

func command(name string) discord.Interaction {
	return discord.Interaction{
		ID:          "2",
		Kind:        discord.InteractionKindCommand,
		GuildID:     testGuildID,
		ChannelID:   testChannelID,
		UserID:      "423456789012345678",
		CommandName: name,
	}
}

func assertCalls(t *testing.T, dc *fakeDiscord, want ...dcCall) {
	t.Helper()
	got := dc.recorded()
	if len(got) != len(want) {
		t.Fatalf("discord calls = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i].method != want[i].method || !reflect.DeepEqual(got[i].msg, want[i].msg) {
			t.Errorf("call %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestRouterButtonsAckFirstAndRefuseWithoutDB(t *testing.T) {
	t.Parallel()
	validCustomID := ui.FormatAskCustomID(testSessionID, attendance.ChoiceT2200)
	week := attendance.WeekKeyFromTime(testNow)
	ack := dcCall{method: "DeferUpdate"}
	followup := func(msg discord.Message) dcCall { return dcCall{method: "FollowupEphemeral", msg: msg} }
	edit := func(msg discord.Message) dcCall { return dcCall{method: "EditReply", msg: msg} }
	ephemeralBtn := func(customID string) discord.Interaction {
		in := button(customID)
		in.MessageEphemeral = true
		return in
	}
	with := func(mod func(*discord.Interaction)) discord.Interaction {
		in := button(validCustomID)
		mod(&in)
		return in
	}

	tests := []struct {
		name   string
		phase  runtimePhase
		in     discord.Interaction
		ackErr error
		want   []dcCall
	}{
		{
			name:  "starting",
			phase: phaseStarting,
			in:    button(validCustomID),
			want:  []dcCall{ack, followup(ui.TryAgainLaterMessage())},
		},
		{
			name:  "draining",
			phase: phaseDraining,
			in:    button(validCustomID),
			want:  []dcCall{ack, followup(ui.TryAgainLaterMessage())},
		},
		{
			name:   "ack failed",
			phase:  phaseReady,
			in:     button(validCustomID),
			ackErr: errors.New("ack failed"),
			want:   []dcCall{ack},
		},
		{
			name:  "other guild comes first",
			phase: phaseReady,
			in: with(func(in *discord.Interaction) {
				in.GuildID, in.ChannelID, in.UserID, in.CustomID = "1", "1", "1", "bogus"
			}),
			want: []dcCall{ack, followup(ui.RejectMessage(ui.RejectWrongGuild))},
		},
		{
			name:  "direct message",
			phase: phaseReady,
			in:    with(func(in *discord.Interaction) { in.GuildID = "" }),
			want:  []dcCall{ack, followup(ui.RejectMessage(ui.RejectWrongGuild))},
		},
		{
			name:  "other channel before the member",
			phase: phaseReady,
			in:    with(func(in *discord.Interaction) { in.ChannelID, in.UserID, in.CustomID = "1", "1", "bogus" }),
			want:  []dcCall{ack, followup(ui.RejectMessage(ui.RejectWrongChannel))},
		},
		{
			name:  "not a member before the custom_id",
			phase: phaseReady,
			in:    with(func(in *discord.Interaction) { in.UserID, in.CustomID = "999999999999999999", "bogus" }),
			want:  []dcCall{ack, followup(ui.RejectMessage(ui.RejectNotMember))},
		},
		{
			name:  "malformed custom_id",
			phase: phaseReady,
			in:    with(func(in *discord.Interaction) { in.CustomID = "ask:" + testSessionID + ":t2100" }),
			want:  []dcCall{ack, followup(ui.RejectMessage(ui.RejectInvalidButton))},
		},
		{
			name:  "confirmation button on a public message",
			phase: phaseReady,
			in:    button(ui.FormatAskAbsentCustomID(testSessionID, ui.ConfirmDecisionConfirm)),
			want:  []dcCall{ack, followup(ui.RejectMessage(ui.RejectInvalidButton))},
		},
		{
			name:  "cancel confirmation button on a public message",
			phase: phaseReady,
			in:    button(ui.FormatCancelCustomID(testSessionID, ui.ConfirmDecisionConfirm)),
			want:  []dcCall{ack, followup(ui.RejectMessage(ui.RejectInvalidButton))},
		},
		{
			name:  "cancel_week confirmation button on a public message",
			phase: phaseReady,
			in:    button(ui.FormatCancelWeekCustomID(week, testSessionID, ui.ConfirmDecisionConfirm)),
			want:  []dcCall{ack, followup(ui.RejectMessage(ui.RejectInvalidButton))},
		},
		{
			name:  "ephemeral confirmation button while draining edits dialog",
			phase: phaseDraining,
			in:    ephemeralBtn(ui.FormatCancelCustomID(testSessionID, ui.ConfirmDecisionConfirm)),
			want:  []dcCall{ack, edit(ui.TryAgainLaterMessage())},
		},
		{
			name:  "abort absence dialog edits dialog without DB",
			phase: phaseReady,
			in:    ephemeralBtn(ui.FormatAskAbsentCustomID(testSessionID, ui.ConfirmDecisionAbort)),
			want:  []dcCall{ack, edit(ui.ConfirmationAborted())},
		},
		{
			name:  "abort cancel dialog edits dialog without DB",
			phase: phaseReady,
			in:    ephemeralBtn(ui.FormatCancelCustomID(testSessionID, ui.ConfirmDecisionAbort)),
			want:  []dcCall{ack, edit(ui.ConfirmationAborted())},
		},
		{
			name:  "abort cancel_week dialog edits dialog without DB",
			phase: phaseReady,
			in:    ephemeralBtn(ui.FormatCancelWeekCustomID(week, testSessionID, ui.ConfirmDecisionAbort)),
			want:  []dcCall{ack, edit(ui.ConfirmationAborted())},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reads := &fakeReads{}
			dc := &fakeDiscord{ackErr: tc.ackErr}
			r := newTestRouter(tc.phase, reads, dc)

			r.HandleInteraction(t.Context(), tc.in)

			assertCalls(t, dc, tc.want...)
			if n := reads.reads.Load(); n != 0 {
				t.Errorf("DB reads = %d, want 0", n)
			}
		})
	}
}

func TestConfirmationPreview(t *testing.T) {
	t.Parallel()
	const absent, cancel = ui.CustomActionAskAbsent, ui.CustomActionCancel
	friday, _ := attendance.ParseDate("2026-11-27")
	asking := attendance.Session{
		LegacyID: testSessionID, CandidateDate: friday, Status: attendance.StatusAsking,
		DeadlineAt: testNow.Add(time.Hour), AskMessageID: "723456789012345678",
	}
	decided := attendance.Session{
		LegacyID: testSessionID, CandidateDate: friday, Status: attendance.StatusDecided,
		DeadlineAt: testNow.Add(-time.Hour), ReminderAt: new(testNow.Add(time.Hour)),
	}
	for _, tc := range []struct {
		name    string
		action  ui.CustomActionKind
		session *attendance.Session
		readErr error
		want    discord.Message
	}{
		{"absent opens dialog", absent, &asking, nil, ui.AbsentConfirmDialog(asking)},
		{"cancel asking opens dialog", cancel, &asking, nil, ui.CancelConfirmDialog(asking)},
		{"cancel decided opens dialog", cancel, &decided, nil, ui.CancelConfirmDialog(decided)},
		{"read failure reports read error", cancel, nil, errors.New("db down"), ui.ReadFailedMessage()},
		{"no active recruitment", cancel, nil, nil, ui.CancelOutcomeMessage(attendance.OutcomeRejectedNotFound)},
		{"old recruitment", absent, &attendance.Session{LegacyID: "other"}, nil, ui.AbsentOutcomeMessage(attendance.OutcomeRejectedNotFound)},
		{"unbound post", absent, &attendance.Session{LegacyID: testSessionID, Status: attendance.StatusAsking, DeadlineAt: testNow.Add(time.Hour)}, nil, ui.AbsentOutcomeMessage(attendance.OutcomeRejectedPendingMsg)},
		{"duplicate public post", absent, &attendance.Session{LegacyID: testSessionID, Status: attendance.StatusAsking, DeadlineAt: testNow.Add(time.Hour), AskMessageID: "another"}, nil, ui.AbsentOutcomeMessage(attendance.OutcomeRejectedStaleMsg)},
		{"deadline before message check", absent, &attendance.Session{LegacyID: testSessionID, Status: attendance.StatusAsking, DeadlineAt: testNow}, nil, ui.AbsentOutcomeMessage(attendance.OutcomeRejectedExpired)},
		{"cancel at answer deadline", cancel, &attendance.Session{Status: attendance.StatusAsking, DeadlineAt: testNow}, nil, ui.CancelOutcomeMessage(attendance.OutcomeRejectedExpired)},
		{"cancel at reminder", cancel, &attendance.Session{Status: attendance.StatusDecided, ReminderAt: new(testNow)}, nil, ui.CancelOutcomeMessage(attendance.OutcomeRejectedExpired)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reads := &fakeReads{err: tc.readErr}
			if tc.session != nil {
				reads.snapshot.ActiveSession = &attendance.SessionView{Session: *tc.session}
			}
			dc := &fakeDiscord{}
			r := newTestRouter(phaseReady, reads, dc)
			in, ack, method := command("cancel"), "DeferReplyEphemeral", "EditReply"
			if tc.action == absent {
				in, ack, method = button(ui.FormatAskCustomID(testSessionID, attendance.ChoiceAbsent)), "DeferUpdate", "FollowupEphemeral"
			}
			r.HandleInteraction(t.Context(), in)
			assertCalls(t, dc, dcCall{method: ack}, dcCall{method: method, msg: tc.want})
			if reads.reads.Load() != 1 || len(r.engine.cmdCh) != 0 {
				t.Fatal("preview must use one read and no write")
			}
		})
	}
}

func TestCancelWeekPreview(t *testing.T) {
	t.Parallel()
	week := attendance.WeekKeyFromTime(testNow)
	stoppedAt := testNow.Add(-time.Hour)
	for _, tc := range []struct {
		name     string
		schedule *attendance.WeeklySchedule
		readErr  error
		want     *discord.Message // nil expects a confirmation dialog for week
	}{
		{"uncreated opens dialog", nil, nil, nil},
		{"already created reports conflict", &attendance.WeeklySchedule{WeekKey: week, AutoSessionID: testSessionID}, nil, new(ui.CancelWeekOutcomeMessage(attendance.OutcomeRejectedConflict))},
		{"already disabled reports already set", &attendance.WeeklySchedule{WeekKey: week, DisabledAt: &stoppedAt}, nil, new(ui.CancelWeekOutcomeMessage(attendance.OutcomeRejectedAlreadySet))},
		{"read failure reports read error", nil, errors.New("db down"), new(ui.ReadFailedMessage())},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reads := &fakeReads{err: tc.readErr, snapshot: attendance.StatusSnapshot{WeeklySchedule: tc.schedule}}
			dc := &fakeDiscord{}
			r := newTestRouter(phaseReady, reads, dc)
			r.HandleInteraction(t.Context(), command("cancel_week"))
			if reads.reads.Load() != 1 || len(reads.weeks) != 1 || reads.weeks[0] != week || len(r.engine.cmdCh) != 0 {
				t.Fatalf("reads=%d weeks=%v queued=%d", reads.reads.Load(), reads.weeks, len(r.engine.cmdCh))
			}
			calls := dc.recorded()
			if len(calls) != 2 || calls[0].method != "DeferReplyEphemeral" || calls[1].method != "EditReply" {
				t.Fatalf("discord calls = %+v", calls)
			}
			if tc.want != nil {
				if !reflect.DeepEqual(calls[1].msg, *tc.want) {
					t.Fatalf("reply = %+v, want %+v", calls[1].msg, *tc.want)
				}
				return
			}
			dialog := calls[1].msg
			if !strings.Contains(dialog.Content, week.String()) || len(dialog.Buttons) != 2 {
				t.Fatalf("unexpected weekly dialog: %+v", dialog)
			}
			confirm, err := ui.ParseCustomID(dialog.Buttons[0].CustomID)
			abort, abortErr := ui.ParseCustomID(dialog.Buttons[1].CustomID)
			if err != nil || abortErr != nil || confirm.Kind != ui.CustomActionCancelWeek || abort.Kind != ui.CustomActionCancelWeek ||
				confirm.WeekKey != week || abort.WeekKey != week || confirm.Nonce == "" || confirm.Nonce != abort.Nonce ||
				confirm.Decision != ui.ConfirmDecisionConfirm || abort.Decision != ui.ConfirmDecisionAbort {
				t.Fatalf("dialog custom IDs: confirm=(%+v, %v) abort=(%+v, %v)", confirm, err, abort, abortErr)
			}
		})
	}
}

func TestRouterCommandsAckFirstAndRefuseWithoutDB(t *testing.T) {
	t.Parallel()
	deferReply := dcCall{method: "DeferReplyEphemeral"}
	edit := func(msg discord.Message) dcCall { return dcCall{method: "EditReply", msg: msg} }
	with := func(mod func(*discord.Interaction)) discord.Interaction {
		in := command("status")
		mod(&in)
		return in
	}

	tests := []struct {
		name   string
		phase  runtimePhase
		in     discord.Interaction
		ackErr error
		want   []dcCall
	}{
		{
			name:  "starting replies at once",
			phase: phaseStarting,
			in:    command("status"),
			want:  []dcCall{{method: "ReplyEphemeral", msg: ui.TryAgainLaterMessage()}},
		},
		{
			name:  "draining replies at once",
			phase: phaseDraining,
			in:    command("ask"),
			want:  []dcCall{{method: "ReplyEphemeral", msg: ui.TryAgainLaterMessage()}},
		},
		{
			name:   "deferral failed",
			phase:  phaseReady,
			in:     command("status"),
			ackErr: errors.New("ack failed"),
			want:   []dcCall{deferReply},
		},
		{
			name:  "other guild",
			phase: phaseReady,
			in:    with(func(in *discord.Interaction) { in.GuildID, in.ChannelID, in.UserID = "1", "1", "1" }),
			want:  []dcCall{deferReply, edit(ui.RejectMessage(ui.RejectWrongGuild))},
		},
		{
			name:  "other channel",
			phase: phaseReady,
			in:    with(func(in *discord.Interaction) { in.ChannelID, in.UserID = "1", "1" }),
			want:  []dcCall{deferReply, edit(ui.RejectMessage(ui.RejectWrongChannel))},
		},
		{
			name:  "not a member",
			phase: phaseReady,
			in:    with(func(in *discord.Interaction) { in.UserID, in.CommandName = "999999999999999999", "unknown" }),
			want:  []dcCall{deferReply, edit(ui.RejectMessage(ui.RejectNotMember))},
		},
		{
			name:  "unknown command",
			phase: phaseReady,
			in:    command("skip"),
			want:  []dcCall{deferReply, edit(ui.RejectMessage(ui.RejectUnknownCommand))},
		},
		{
			name:  "status with unexpected options",
			phase: phaseReady,
			in:    with(func(in *discord.Interaction) { in.HasCommandOptions = true }),
			want:  []dcCall{deferReply, edit(ui.RejectMessage(ui.RejectUnknownCommand))},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reads := &fakeReads{}
			dc := &fakeDiscord{ackErr: tc.ackErr}
			r := newTestRouter(tc.phase, reads, dc)

			r.HandleInteraction(t.Context(), tc.in)

			assertCalls(t, dc, tc.want...)
			if n := reads.reads.Load(); n != 0 {
				t.Errorf("DB reads = %d, want 0", n)
			}
		})
	}
}

func TestRouterStopsBeforeStatusReadWhenDrainStartsDuringAck(t *testing.T) {
	t.Parallel()
	reads := &fakeReads{}
	dc := &fakeDiscord{}
	r := newTestRouter(phaseReady, reads, dc)
	dc.afterDeferReply = func() { r.phase.Store(int32(phaseDraining)) }

	r.HandleInteraction(t.Context(), command("status"))

	assertCalls(t, dc,
		dcCall{method: "DeferReplyEphemeral"},
		dcCall{method: "EditReply", msg: ui.TryAgainLaterMessage()},
	)
	if got := reads.reads.Load(); got != 0 {
		t.Errorf("DB reads = %d, want 0", got)
	}
}

func TestRouterStatusRepliesOnlyToCaller(t *testing.T) {
	t.Parallel()
	friday, _ := attendance.ParseDate("2026-11-27")
	week := attendance.WeekKeyFromTime(testNow)
	snap := attendance.StatusSnapshot{
		Week:           week,
		WeeklySchedule: &attendance.WeeklySchedule{WeekKey: week, AutoSessionID: testSessionID},
		ActiveSession: &attendance.SessionView{Session: attendance.Session{
			ID: testSessionID, CandidateDate: friday, Source: attendance.SourceWeeklyAuto,
			Status: attendance.StatusAsking, DeadlineAt: attendance.DeadlineOf(friday),
		}},
	}

	reads := &fakeReads{snapshot: snap}
	dc := &fakeDiscord{}
	var logBuf bytes.Buffer
	r := newTestRouter(phaseReady, reads, dc)
	r.log = slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	r.HandleInteraction(t.Context(), command("status"))

	assertCalls(t, dc,
		dcCall{method: "DeferReplyEphemeral"},
		dcCall{method: "EditReply", msg: ui.RenderStatus(testNow, snap, testRoster())},
	)
	if len(reads.weeks) != 1 || reads.weeks[0] != week {
		t.Errorf("snapshot weeks = %v, want [%s]", reads.weeks, week)
	}
	logged := logBuf.String()
	if !strings.Contains(logged, `"msg":"status served"`) || !strings.Contains(logged, `"member_no":1`) {
		t.Errorf("status log = %s, want status served with member_no=1", logged)
	}
	for _, secret := range []string{"423456789012345678", "メンバーB"} {
		if strings.Contains(logged, secret) {
			t.Errorf("status log leaked %q: %s", secret, logged)
		}
	}

	// A failed read is reported to the caller instead of a stale state.
	reads = &fakeReads{err: errors.New("db down")}
	dc = &fakeDiscord{}
	r = newTestRouter(phaseReady, reads, dc)
	r.HandleInteraction(t.Context(), command("status"))
	assertCalls(t, dc,
		dcCall{method: "DeferReplyEphemeral"},
		dcCall{method: "EditReply", msg: ui.ReadFailedMessage()},
	)
}

type fakeEngineStore struct {
	weeklyFn            func(context.Context, time.Time, string) (attendance.WeeklyAskOutcome, error)
	askFn               func(ctx context.Context, now time.Time, channelID string) (attendance.CommandOutcome, error)
	answerFn            func(ctx context.Context, now time.Time, in attendance.AnswerInput) (attendance.CommandOutcome, error)
	confirmAbsentFn     func(ctx context.Context, now time.Time, in attendance.ConfirmAbsentInput) (attendance.CommandOutcome, error)
	confirmCancelFn     func(ctx context.Context, now time.Time, in attendance.ConfirmCancelInput) (attendance.CommandOutcome, error)
	confirmCancelWeekFn func(ctx context.Context, now time.Time, in attendance.ConfirmCancelWeekInput) (attendance.CommandOutcome, error)
	processDueFn        func(ctx context.Context, now time.Time, roster attendance.Roster) (attendance.DueOutcome, error)
	cancelExpiredFn     func(ctx context.Context, now time.Time, id string) error
	scheduleFn          func(ctx context.Context) (attendance.WorkSchedule, error)
	completeFn          func(ctx context.Context, now time.Time, in attendance.DeliveryConfirm) (attendance.DeliveryConfirmOutcome, error)
	failFn              func(ctx context.Context, now time.Time, in attendance.DeliveryFailure) error
}

func (f *fakeEngineStore) Ask(ctx context.Context, now time.Time, channelID string) (attendance.CommandOutcome, error) {
	if f.askFn != nil {
		return f.askFn(ctx, now, channelID)
	}
	return attendance.CommandOutcome{}, nil
}

func (f *fakeEngineStore) Answer(ctx context.Context, now time.Time, in attendance.AnswerInput) (attendance.CommandOutcome, error) {
	if f.answerFn != nil {
		return f.answerFn(ctx, now, in)
	}
	return attendance.CommandOutcome{}, nil
}

func (f *fakeEngineStore) ConfirmAbsent(ctx context.Context, now time.Time, in attendance.ConfirmAbsentInput) (attendance.CommandOutcome, error) {
	if f.confirmAbsentFn != nil {
		return f.confirmAbsentFn(ctx, now, in)
	}
	panic("unexpected absence confirmation")
}

func (f *fakeEngineStore) ConfirmCancel(ctx context.Context, now time.Time, in attendance.ConfirmCancelInput) (attendance.CommandOutcome, error) {
	if f.confirmCancelFn != nil {
		return f.confirmCancelFn(ctx, now, in)
	}
	panic("unexpected cancel confirmation")
}

func (f *fakeEngineStore) ConfirmCancelWeek(ctx context.Context, now time.Time, in attendance.ConfirmCancelWeekInput) (attendance.CommandOutcome, error) {
	if f.confirmCancelWeekFn != nil {
		return f.confirmCancelWeekFn(ctx, now, in)
	}
	panic("unexpected weekly stop")
}

func (f *fakeEngineStore) EnsureWeeklyAsk(ctx context.Context, now time.Time, channelID string) (attendance.WeeklyAskOutcome, error) {
	if f.weeklyFn != nil {
		return f.weeklyFn(ctx, now, channelID)
	}
	return attendance.WeeklyAskOutcome{Kind: attendance.WeeklyAskSkippedAlreadyExists}, nil
}

func (f *fakeEngineStore) ProcessDue(ctx context.Context, now time.Time, roster attendance.Roster) (attendance.DueOutcome, error) {
	if f.processDueFn != nil {
		return f.processDueFn(ctx, now, roster)
	}
	return attendance.DueOutcome{}, nil
}

func (f *fakeEngineStore) CancelExpiredNotification(ctx context.Context, now time.Time, id string) error {
	if f.cancelExpiredFn != nil {
		return f.cancelExpiredFn(ctx, now, id)
	}
	return nil
}

func (f *fakeEngineStore) LoadWorkSchedule(ctx context.Context) (attendance.WorkSchedule, error) {
	if f.scheduleFn != nil {
		return f.scheduleFn(ctx)
	}
	return attendance.WorkSchedule{}, nil
}

func (f *fakeEngineStore) CompleteDelivery(ctx context.Context, now time.Time, in attendance.DeliveryConfirm) (attendance.DeliveryConfirmOutcome, error) {
	if f.completeFn != nil {
		return f.completeFn(ctx, now, in)
	}
	return attendance.DeliveryConfirmOutcome{Kind: attendance.DeliveryConfirmed}, nil
}

func (f *fakeEngineStore) FailDelivery(ctx context.Context, now time.Time, in attendance.DeliveryFailure) error {
	if f.failFn != nil {
		return f.failFn(ctx, now, in)
	}
	return nil
}

func TestRouterMutationsAndReplies(t *testing.T) {
	t.Parallel()

	deferReply := dcCall{method: "DeferReplyEphemeral"}
	deferUpdate := dcCall{method: "DeferUpdate"}
	edit := func(msg discord.Message) dcCall { return dcCall{method: "EditReply", msg: msg} }
	followup := func(msg discord.Message) dcCall { return dcCall{method: "FollowupEphemeral", msg: msg} }
	timeBtn := button(ui.FormatAskCustomID(testSessionID, attendance.ChoiceT2230))
	week := attendance.WeekKeyFromTime(testNow)
	confirmBtn := func(customID string) discord.Interaction {
		in := button(customID)
		in.MessageEphemeral = true
		return in
	}

	tests := []struct {
		name      string
		in        discord.Interaction
		store     *fakeEngineStore
		queueFull bool
		stopped   bool
		want      []dcCall
	}{
		{
			name: "ask accepted",
			in:   command("ask"),
			store: &fakeEngineStore{askFn: func(context.Context, time.Time, string) (attendance.CommandOutcome, error) {
				return attendance.CommandOutcome{Kind: attendance.OutcomeAccepted}, nil
			}},
			want: []dcCall{deferReply, edit(ui.CommandOutcomeMessage(attendance.OutcomeAccepted))},
		},
		{
			name: "ask conflict",
			in:   command("ask"),
			store: &fakeEngineStore{askFn: func(context.Context, time.Time, string) (attendance.CommandOutcome, error) {
				return attendance.CommandOutcome{Kind: attendance.OutcomeRejectedConflict}, nil
			}},
			want: []dcCall{deferReply, edit(ui.CommandOutcomeMessage(attendance.OutcomeRejectedConflict))},
		},
		{
			name: "time button accepted sends no private followup",
			in:   timeBtn,
			store: &fakeEngineStore{answerFn: func(context.Context, time.Time, attendance.AnswerInput) (attendance.CommandOutcome, error) {
				return attendance.CommandOutcome{Kind: attendance.OutcomeAccepted, DirtySessionIDs: []attendance.SessionID{testSessionID}}, nil
			}},
			want: []dcCall{deferUpdate},
		},
		{
			name: "stale time button sends private refusal",
			in:   timeBtn,
			store: &fakeEngineStore{answerFn: func(context.Context, time.Time, attendance.AnswerInput) (attendance.CommandOutcome, error) {
				return attendance.CommandOutcome{Kind: attendance.OutcomeRejectedStaleMsg}, nil
			}},
			want: []dcCall{deferUpdate, followup(ui.CommandOutcomeMessage(attendance.OutcomeRejectedStaleMsg))},
		},
		{
			name: "absence confirmation edits private dialog",
			in:   confirmBtn(ui.FormatAskAbsentCustomID(testSessionID, ui.ConfirmDecisionConfirm)),
			store: &fakeEngineStore{confirmAbsentFn: func(_ context.Context, _ time.Time, in attendance.ConfirmAbsentInput) (attendance.CommandOutcome, error) {
				if in.SessionLegacyID != testSessionID || in.Actor != testRoster().Members[0].UserID {
					t.Errorf("ConfirmAbsent input = %+v", in)
				}
				return attendance.CommandOutcome{Kind: attendance.OutcomeAccepted, DirtySessionIDs: []attendance.SessionID{testSessionID}}, nil
			}},
			want: []dcCall{deferUpdate, edit(ui.AbsentOutcomeMessage(attendance.OutcomeAccepted))},
		},
		{
			name: "expired absence confirmation reports refusal",
			in:   confirmBtn(ui.FormatAskAbsentCustomID(testSessionID, ui.ConfirmDecisionConfirm)),
			store: &fakeEngineStore{confirmAbsentFn: func(context.Context, time.Time, attendance.ConfirmAbsentInput) (attendance.CommandOutcome, error) {
				return attendance.CommandOutcome{Kind: attendance.OutcomeRejectedExpired}, nil
			}},
			want: []dcCall{deferUpdate, edit(ui.AbsentOutcomeMessage(attendance.OutcomeRejectedExpired))},
		},
		{
			name: "cancel confirmation edits private dialog",
			in:   confirmBtn(ui.FormatCancelCustomID(testSessionID, ui.ConfirmDecisionConfirm)),
			store: &fakeEngineStore{confirmCancelFn: func(_ context.Context, _ time.Time, in attendance.ConfirmCancelInput) (attendance.CommandOutcome, error) {
				if in.SessionLegacyID != testSessionID || in.Actor != testRoster().Members[0].UserID {
					t.Errorf("ConfirmCancel input = %+v", in)
				}
				return attendance.CommandOutcome{Kind: attendance.OutcomeAccepted, DirtySessionIDs: []attendance.SessionID{testSessionID}}, nil
			}},
			want: []dcCall{deferUpdate, edit(ui.CancelOutcomeMessage(attendance.OutcomeAccepted))},
		},
		{
			name: "inactive cancel confirmation reports cancel refusal",
			in:   confirmBtn(ui.FormatCancelCustomID(testSessionID, ui.ConfirmDecisionConfirm)),
			store: &fakeEngineStore{confirmCancelFn: func(context.Context, time.Time, attendance.ConfirmCancelInput) (attendance.CommandOutcome, error) {
				return attendance.CommandOutcome{Kind: attendance.OutcomeRejectedNotActive}, nil
			}},
			want: []dcCall{deferUpdate, edit(ui.CancelOutcomeMessage(attendance.OutcomeRejectedNotActive))},
		},
		{
			name: "cancel_week confirmation edits private dialog",
			in:   confirmBtn(ui.FormatCancelWeekCustomID(week, testSessionID, ui.ConfirmDecisionConfirm)),
			store: &fakeEngineStore{confirmCancelWeekFn: func(_ context.Context, _ time.Time, in attendance.ConfirmCancelWeekInput) (attendance.CommandOutcome, error) {
				if in.WeekKey != week || in.Actor != testRoster().Members[0].UserID {
					t.Errorf("ConfirmCancelWeek input = %+v", in)
				}
				return attendance.CommandOutcome{Kind: attendance.OutcomeAccepted}, nil
			}},
			want: []dcCall{deferUpdate, edit(ui.CancelWeekOutcomeMessage(attendance.OutcomeAccepted))},
		},
		{
			name: "stale week confirmation reports week change",
			in:   confirmBtn(ui.FormatCancelWeekCustomID(week, testSessionID, ui.ConfirmDecisionConfirm)),
			store: &fakeEngineStore{confirmCancelWeekFn: func(context.Context, time.Time, attendance.ConfirmCancelWeekInput) (attendance.CommandOutcome, error) {
				return attendance.CommandOutcome{Kind: attendance.OutcomeRejectedExpired}, nil
			}},
			want: []dcCall{deferUpdate, edit(ui.CancelWeekOutcomeMessage(attendance.OutcomeRejectedExpired))},
		},
		{
			name: "db error reports uncertain outcome",
			in:   command("ask"),
			store: &fakeEngineStore{askFn: func(context.Context, time.Time, string) (attendance.CommandOutcome, error) {
				return attendance.CommandOutcome{}, errors.New("db down")
			}},
			want: []dcCall{deferReply, edit(ui.UncertainOutcomeMessage())},
		},
		{
			name:      "full queue reports busy",
			in:        command("ask"),
			store:     &fakeEngineStore{},
			queueFull: true,
			want:      []dcCall{deferReply, edit(ui.BusyMessage())},
		},
		{
			name:    "stopped engine reports restarting",
			in:      command("ask"),
			store:   &fakeEngineStore{},
			stopped: true,
			want:    []dcCall{deferReply, edit(ui.TryAgainLaterMessage())},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reads := &fakeReads{}
			dc := &fakeDiscord{}
			opts := Options{
				GuildID:                testGuildID,
				ChannelID:              testChannelID,
				Roster:                 testRoster(),
				Logger:                 slog.New(slog.DiscardHandler),
				Clock:                  func() time.Time { return testNow },
				CommandQueueCap:        1,
				CommandEnqueueDeadline: time.Second,
				InteractionWaitTimeout: 2 * time.Second,
				DiscordAckTimeout:      time.Second,
				DiscordSendTimeout:     time.Second,
				LoopBackoffInitial:     time.Millisecond,
				LoopBackoffMax:         time.Second,
				MaxSleep:               time.Hour,
			}
			rend := newRenderer(reads, dc, opts)
			eng := newEngine(tc.store, dc, rend, opts)
			if tc.queueFull {
				eng.cmdCh <- engineCommand{}
			}
			if tc.stopped {
				close(eng.stopCh)
			}
			if !tc.queueFull && !tc.stopped {
				go eng.Run(t.Context(), nil)
				t.Cleanup(func() {
					close(eng.stopCh)
					<-eng.Done()
				})
			}

			var p atomic.Int32
			p.Store(int32(phaseReady))
			r := newRouter(reads, eng, dc, &p, opts)
			r.HandleInteraction(t.Context(), tc.in)

			assertCalls(t, dc, tc.want...)
		})
	}
}
