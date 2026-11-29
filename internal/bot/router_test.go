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

func (f *fakeReads) LoadStatusSnapshot(_ context.Context, week attendance.WeekKey) (attendance.StatusSnapshot, error) {
	f.reads.Add(1)
	f.weeks = append(f.weeks, week)
	return f.snapshot, f.err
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
	ack := dcCall{method: "DeferUpdate"}
	followup := func(msg discord.Message) dcCall { return dcCall{method: "FollowupEphemeral", msg: msg} }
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
			name:  "valid button not handled yet",
			phase: phaseReady,
			in:    button(validCustomID),
			want:  []dcCall{ack, followup(ui.RejectMessage(ui.RejectUnavailable))},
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
		{
			name:  "ask not handled yet",
			phase: phaseReady,
			in:    command("ask"),
			want:  []dcCall{deferReply, edit(ui.RejectMessage(ui.RejectUnavailable))},
		},
		{
			name:  "cancel not handled yet",
			phase: phaseReady,
			in:    command("cancel"),
			want:  []dcCall{deferReply, edit(ui.RejectMessage(ui.RejectUnavailable))},
		},
		{
			name:  "cancel_week not handled yet",
			phase: phaseReady,
			in:    command("cancel_week"),
			want:  []dcCall{deferReply, edit(ui.RejectMessage(ui.RejectUnavailable))},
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
