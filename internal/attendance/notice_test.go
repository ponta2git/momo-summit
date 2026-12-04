package attendance_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"momo-summit/internal/attendance"
)

func TestNoticePayloadDedupeKey(t *testing.T) {
	t.Parallel()

	const (
		canonicalID = "00000000-0000-4000-8000-000000000001"
		migratedID  = "00000000-0000-4000-8000-000000000002"
	)
	tests := []struct {
		name    string
		payload attendance.NoticePayload
		want    string
	}{
		{
			name:    "canonical session",
			payload: attendance.NoticePayload{Kind: attendance.NoticeKindAsk, SessionID: canonicalID},
			want:    canonicalID + ":ask",
		},
		{
			name:    "migrated session is addressed by its legacy ID",
			payload: attendance.NoticePayload{Kind: attendance.NoticeKindAsk, SessionID: canonicalID, LegacyID: migratedID},
			want:    migratedID + ":ask",
		},
		{
			name:    "weekly stop is addressed by its week",
			payload: attendance.NoticePayload{Kind: attendance.NoticeKindWeeklyAskDisabled, WeekKey: "2026-W48"},
			want:    "2026-W48:weekly_ask_disabled",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.payload.DedupeKey(); got != tc.want {
				t.Fatalf("DedupeKey() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestMarshalPayload(t *testing.T) {
	t.Parallel()

	p := attendance.NoticePayload{
		Kind:      attendance.NoticeKindAsk,
		SessionID: "00000000-0000-4000-8000-000000000001",
		LegacyID:  "00000000-0000-4000-8000-000000000002",
	}
	raw, hash, err := p.MarshalPayload()
	if err != nil {
		t.Fatalf("MarshalPayload: %v", err)
	}
	const wantRaw = `{"kind":"ask","session_id":"00000000-0000-4000-8000-000000000001","legacy_id":"00000000-0000-4000-8000-000000000002"}`
	if raw != wantRaw {
		t.Errorf("payload = %s, want %s", raw, wantRaw)
	}
	if len(hash) != 64 {
		t.Errorf("payload_hash length = %d, want 64", len(hash))
	}
}

// TestMarshalPayloadRoundTripsAndHashesItsText checks, over generated
// payloads, that the stored JSON decodes back to the same payload and that
// payload_hash is the 64-digit lowercase hex SHA-256 of exactly that text, as
// docs/contracts.md requires.
func TestMarshalPayloadRoundTripsAndHashesItsText(t *testing.T) {
	t.Parallel()

	rng := rand.New(rand.NewPCG(0x6d6f6d6f, 1))
	for i := range 1000 {
		want := randomNoticePayload(rng)
		raw, hash, err := want.MarshalPayload()
		if err != nil {
			t.Fatalf("case %d: MarshalPayload(%+v): %v", i, want, err)
		}
		var got attendance.NoticePayload
		if err := json.Unmarshal([]byte(raw), &got); err != nil {
			t.Fatalf("case %d: payload %s does not decode: %v", i, raw, err)
		}
		if !sameNoticePayload(got, want) {
			t.Fatalf("case %d: payload %s decodes to %+v, want %+v", i, raw, got, want)
		}
		sum := sha256.Sum256([]byte(raw))
		if wantHash := hex.EncodeToString(sum[:]); hash != wantHash {
			t.Fatalf("case %d: payload_hash = %s, want SHA-256 %s of %s", i, hash, wantHash, raw)
		}
	}
}

// randomNoticePayload fills each field independently, including values a
// real notice never combines, since encoding must not depend on the kind.
func randomNoticePayload(rng *rand.Rand) attendance.NoticePayload {
	kinds := []attendance.NoticeKind{
		attendance.NoticeKindAsk, attendance.NoticeKindDecided, attendance.NoticeKindReminder,
		attendance.NoticeKindCancelled, attendance.NoticeKindPostponed, attendance.NoticeKindManualCancelled,
		attendance.NoticeKindWeeklyAskDisabled,
	}
	reasons := []attendance.CancelReason{
		attendance.CancelReasonNone, attendance.CancelReasonAbsent, attendance.CancelReasonDeadlineUnanswered,
		attendance.CancelReasonSaturdayCancelled, attendance.CancelReasonManualCancelled,
	}
	choices := []attendance.Choice{
		"", attendance.ChoiceT2200, attendance.ChoiceT2230, attendance.ChoiceT2300, attendance.ChoiceT2330, attendance.ChoiceAbsent,
	}
	// Text that JSON must escape sits next to the usual UUIDs and snowflakes.
	text := func() string {
		switch rng.IntN(4) {
		case 0:
			return ""
		case 1:
			return randomUUID(rng)
		case 2:
			return strconv.FormatUint(rng.Uint64N(1<<62)+1<<60, 10)
		default:
			return [...]string{`quote " and \ backslash`, "<tag> & amp", "改行\n\t", "\u2028"}[rng.IntN(4)]
		}
	}

	p := attendance.NoticePayload{
		Kind:          kinds[rng.IntN(len(kinds))],
		SessionID:     attendance.SessionID(text()),
		LegacyID:      text(),
		WeekKey:       text(),
		CandidateDate: text(),
		CancelReason:  reasons[rng.IntN(len(reasons))],
		ActorUserID:   attendance.MemberID(text()),
	}
	if rng.IntN(2) == 0 {
		p.StartAt = new(time.Unix(rng.Int64N(4_000_000_000), rng.Int64N(1_000_000_000)).In(attendance.JST))
	}
	for range rng.IntN(5) {
		p.Participants = append(p.Participants, attendance.NoticeParticipant{
			MemberID: attendance.MemberID(text()),
			Choice:   choices[rng.IntN(len(choices))],
		})
	}
	return p
}

// sameNoticePayload compares StartAt as an instant, since JSON keeps the
// offset but not the *time.Location, and every other field exactly.
func sameNoticePayload(a, b attendance.NoticePayload) bool {
	if (a.StartAt == nil) != (b.StartAt == nil) || (a.StartAt != nil && !a.StartAt.Equal(*b.StartAt)) {
		return false
	}
	a.StartAt, b.StartAt = nil, nil
	return reflect.DeepEqual(a, b)
}

func randomUUID(rng *rand.Rand) string {
	return fmt.Sprintf("%08x-%04x-4%03x-8%03x-%012x",
		rng.Uint32(), rng.Uint32N(1<<16), rng.Uint32N(1<<12), rng.Uint32N(1<<12), rng.Uint64N(1<<48))
}

// TestDiscordNonce pins the derivation with values computed outside Go
// (`printf %s <id> | shasum -a 256 | cut -c1-25`) and checks, over generated
// notification IDs, that each nonce is a stable 25-character lowercase hex
// string within Discord's limit and that distinct IDs get distinct nonces.
func TestDiscordNonce(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ id, want string }{
		{"0190a6f2-7b3c-7def-8123-456789abcdef", "599a7e6f1c218f698d2b92668"},
		{"att_0001777000000000000_000_deadbeef", "c7b86b2debde6e0399de93d8e"},
	} {
		if got := attendance.DiscordNonce(tc.id); got != tc.want {
			t.Errorf("DiscordNonce(%q) = %q, want %q", tc.id, got, tc.want)
		}
	}

	rng := rand.New(rand.NewPCG(0x6e6f6e63, 2))
	owners := make(map[string]string)
	for range 2000 {
		id := randomUUID(rng)
		nonce := attendance.DiscordNonce(id)
		if len(nonce) != 25 || strings.Trim(nonce, "0123456789abcdef") != "" {
			t.Fatalf("DiscordNonce(%q) = %q, want 25 lowercase hex digits", id, nonce)
		}
		if again := attendance.DiscordNonce(id); again != nonce {
			t.Fatalf("DiscordNonce(%q) is not stable: %q then %q", id, nonce, again)
		}
		if owner, seen := owners[nonce]; seen && owner != id {
			t.Fatalf("DiscordNonce collides for %q and %q", owner, id)
		}
		owners[nonce] = id
	}
}

func TestSessionNoticeKinds(t *testing.T) {
	t.Parallel()

	want := []attendance.NoticeKind{
		attendance.NoticeKindAsk,
		attendance.NoticeKindCancelled,
		attendance.NoticeKindDecided,
		attendance.NoticeKindManualCancelled,
		attendance.NoticeKindPostponed,
		attendance.NoticeKindReminder,
	}
	// Every kind addressed by a session, and none addressed by a week.
	if got := slices.Sorted(slices.Values(attendance.SessionNoticeKinds())); !slices.Equal(got, want) {
		t.Fatalf("SessionNoticeKinds() = %v, want %v", got, want)
	}
}

func TestWorkScheduleNextWake(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.April, 23, 12, 0, 0, 0, attendance.JST) // Thursday
	friday := time.Date(2026, time.April, 24, 8, 0, 0, 0, attendance.JST)
	deadline := time.Date(2026, time.April, 23, 21, 30, 0, 0, attendance.JST)
	headAt := now.Add(5 * time.Minute).UTC()
	overdue := now.Add(-time.Minute).UTC()

	tests := []struct {
		name string
		work attendance.WorkSchedule
		want time.Time
	}{
		{name: "idle defaults to next Friday", work: attendance.WorkSchedule{}, want: friday},
		{name: "session deadline before Friday", work: attendance.WorkSchedule{SessionAt: deadline}, want: deadline},
		{name: "head retry before session deadline", work: attendance.WorkSchedule{SessionAt: deadline, Head: &attendance.OutboxItem{NextAttemptAt: headAt}}, want: headAt},
		{name: "overdue head is returned directly", work: attendance.WorkSchedule{SessionAt: deadline, Head: &attendance.OutboxItem{NextAttemptAt: overdue}}, want: overdue},
		{name: "Friday before later retry", work: attendance.WorkSchedule{Head: &attendance.OutboxItem{NextAttemptAt: friday.Add(time.Hour)}}, want: friday},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := tc.work.NextWake(now)
			if !got.Equal(tc.want) || got.Location() != attendance.JST {
				t.Errorf("NextWake = %v, want %v in JST", got, tc.want)
			}
		})
	}
}

// TestNextWakeIsEarliestAvailableCandidate checks, over every pairing of
// session and retry instants around now and Friday, that NextWake is the
// earliest of the candidates that exist.
func TestNextWakeIsEarliestAvailableCandidate(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.December, 31, 22, 0, 0, 0, time.UTC)
	friday := now.Add(time.Hour) // January 1 at 08:00 JST.
	candidates := []time.Time{{}, now.Add(-time.Minute), now, now.Add(time.Minute), friday, friday.Add(time.Minute)}
	for _, session := range candidates {
		for _, retry := range candidates {
			work := attendance.WorkSchedule{SessionAt: session}
			available := []time.Time{friday}
			if !session.IsZero() {
				available = append(available, session)
			}
			if !retry.IsZero() {
				available = append(available, retry)
				work.Head = &attendance.OutboxItem{NextAttemptAt: retry}
			}
			want := slices.MinFunc(available, time.Time.Compare)
			if got := work.NextWake(now); !got.Equal(want) || got.Location() != attendance.JST {
				t.Fatalf("NextWake(session=%v, retry=%v) = %v, want %v in JST", session, retry, got, want)
			}
		}
	}
}
