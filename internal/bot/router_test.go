package bot

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"momo-summit/internal/attendance"
	"momo-summit/internal/discord"
	"momo-summit/internal/ui"
)

// routerOptions configures a router for the test guild, channel and roster at
// testNow, with an engine queue of one command.
func routerOptions() Options {
	return Options{
		GuildID:                testGuildID,
		ChannelID:              testChannelID,
		Roster:                 testRoster(),
		Logger:                 slog.New(slog.DiscardHandler),
		Clock:                  testNow.UTC,
		CommandQueueCap:        1,
		CommandEnqueueDeadline: time.Second,
		InteractionWaitTimeout: 2 * time.Second,
		DiscordAckTimeout:      time.Second,
		DiscordSendTimeout:     time.Second,
		LoopBackoffInitial:     time.Millisecond,
		LoopBackoffMax:         time.Second,
		MaxSleep:               time.Hour,
	}
}

// newTestRouter returns a router in phase whose engine never runs, for
// paths that must not reach the write store.
func newTestRouter(phase runtimePhase, reads *fakeReads, dc *fakeDiscord) *router {
	opts := routerOptions()
	var p atomicPhase
	p.Store(phase)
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
	friday := mustDate(t, "2026-11-27")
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
			// The nonce is random; the rest of the dialog is fixed by the week.
			confirm, err := ui.ParseCustomID(calls[1].msg.Buttons[0].CustomID)
			if err != nil {
				t.Fatalf("dialog confirm custom_id: %v", err)
			}
			if want := ui.CancelWeekConfirmDialog(week, confirm.Nonce); !reflect.DeepEqual(calls[1].msg, want) {
				t.Fatalf("dialog = %+v, want %+v", calls[1].msg, want)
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
	dc.afterDeferReply = func() { r.phase.Store(phaseDraining) }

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
	friday := mustDate(t, "2026-11-27")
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
}

// TestRouterStatusReportsReadFailure checks that a failed read is reported to
// the caller instead of a stale state.
func TestRouterStatusReportsReadFailure(t *testing.T) {
	t.Parallel()
	dc := &fakeDiscord{}
	r := newTestRouter(phaseReady, &fakeReads{err: errors.New("db down")}, dc)
	r.HandleInteraction(t.Context(), command("status"))
	assertCalls(t, dc,
		dcCall{method: "DeferReplyEphemeral"},
		dcCall{method: "EditReply", msg: ui.ReadFailedMessage()},
	)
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
			opts := routerOptions()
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

			var p atomicPhase
			p.Store(phaseReady)
			r := newRouter(reads, eng, dc, &p, opts)
			r.HandleInteraction(t.Context(), tc.in)

			assertCalls(t, dc, tc.want...)
		})
	}
}

// TestRouterEntryChecksRunInContractOrder proves, over every combination of
// interaction kind, guild (right, other or a DM), channel, member and input,
// that the first failing check in the docs/contracts.md order decides the
// refusal: guild, then channel, then fixed member, then custom_id or
// command syntax. No refused interaction reads the database.
func TestRouterEntryChecksRunInContractOrder(t *testing.T) {
	t.Parallel()
	member, outsider := string(testRoster().Members[0].UserID), "999999999999999999"
	// A valid input that is answered without writing: closing a private
	// dialog, or /status, which reads once.
	abort := ui.FormatCancelCustomID(testSessionID, ui.ConfirmDecisionAbort)

	for _, kind := range []discord.InteractionKind{discord.InteractionKindComponent, discord.InteractionKindCommand} {
		for _, guild := range []string{testGuildID, "1", ""} {
			for _, channel := range []string{testChannelID, "1"} {
				for _, user := range []string{member, outsider} {
					for _, validInput := range []bool{true, false} {
						in := command("status")
						ack, invalid := "DeferReplyEphemeral", ui.RejectUnknownCommand
						if !validInput {
							in.CommandName = "skip"
						}
						if kind == discord.InteractionKindComponent {
							in = button(abort)
							in.MessageEphemeral = true
							ack, invalid = "DeferUpdate", ui.RejectInvalidButton
							if !validInput {
								in.CustomID = "bogus"
							}
						}
						in.GuildID, in.ChannelID, in.UserID = guild, channel, user

						var want discord.Message
						wantReads := int32(0)
						switch {
						case guild != testGuildID:
							want = ui.RejectMessage(ui.RejectWrongGuild)
						case channel != testChannelID:
							want = ui.RejectMessage(ui.RejectWrongChannel)
						case user != member:
							want = ui.RejectMessage(ui.RejectNotMember)
						case !validInput:
							want = ui.RejectMessage(invalid)
						case kind == discord.InteractionKindComponent:
							want = ui.ConfirmationAborted()
						default:
							want, wantReads = ui.RenderStatus(testNow, attendance.StatusSnapshot{}, testRoster()), 1
						}

						reads := &fakeReads{}
						dc := &fakeDiscord{}
						newTestRouter(phaseReady, reads, dc).HandleInteraction(t.Context(), in)
						got := dc.recorded()
						if len(got) != 2 || got[0].method != ack || got[1].method != "EditReply" || !reflect.DeepEqual(got[1].msg, want) {
							t.Fatalf("%+v: calls %+v, want %s then EditReply %+v", in, got, ack, want)
						}
						if n := reads.reads.Load(); n != wantReads {
							t.Fatalf("%+v: DB reads = %d, want %d", in, n, wantReads)
						}
					}
				}
			}
		}
	}
}
