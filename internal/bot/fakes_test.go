package bot

import (
	"context"
	"database/sql"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"momo-summit/internal/attendance"
	"momo-summit/internal/discord"
)

const (
	testGuildID   = "123456789012345678"
	testChannelID = "223456789012345678"
	testSessionID = "11111111-2222-4333-8444-555555555555"
)

var testNow = time.Date(2026, time.November, 27, 10, 5, 0, 0, attendance.JST)

// mustDate parses a YYYY-MM-DD literal that the test knows to be valid.
func mustDate(t *testing.T, s string) attendance.Date {
	t.Helper()
	d, err := attendance.ParseDate(s)
	if err != nil {
		t.Fatalf("ParseDate(%q): %v", s, err)
	}
	return d
}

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

type failingPost struct {
	fakeDiscord
	err error
}

func (d *failingPost) SendChannelMessage(_ context.Context, msg discord.Message) (string, error) {
	d.record("post", msg)
	return "", d.err
}
