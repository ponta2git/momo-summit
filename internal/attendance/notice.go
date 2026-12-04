package attendance

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"
)

// NoticeKind enumerates all attendance outbox notification types.
type NoticeKind string

const (
	NoticeKindAsk               NoticeKind = "ask"
	NoticeKindDecided           NoticeKind = "decided"
	NoticeKindReminder          NoticeKind = "reminder"
	NoticeKindCancelled         NoticeKind = "cancelled"
	NoticeKindPostponed         NoticeKind = "postponed"
	NoticeKindManualCancelled   NoticeKind = "manual_cancelled"
	NoticeKindWeeklyAskDisabled NoticeKind = "weekly_ask_disabled"
)

// SessionNoticeKinds returns the single source of truth for all NoticeKind
// values scoped to a Session. Used by /cancel to cancel pending/failed notices
// via exact dedupe_key match.
func SessionNoticeKinds() []NoticeKind {
	return []NoticeKind{
		NoticeKindAsk,
		NoticeKindDecided,
		NoticeKindReminder,
		NoticeKindCancelled,
		NoticeKindPostponed,
		NoticeKindManualCancelled,
	}
}

// NotificationCancelReason records why a pending/failed notification was cancelled.
type NotificationCancelReason string

const (
	NotificationCancelSessionClosed    NotificationCancelReason = "session_closed"
	NotificationCancelSessionCancelled NotificationCancelReason = "session_cancelled"
	NotificationCancelReminderExpired  NotificationCancelReason = "reminder_expired"
)

// SessionDedupeKey returns the canonical dedupe_key for a session-scoped notice.
func SessionDedupeKey(sessionLegacyID string, kind NoticeKind) string {
	return sessionLegacyID + ":" + string(kind)
}

// WeeklyDisabledDedupeKey returns the canonical dedupe_key for a weekly stop notice.
func WeeklyDisabledDedupeKey(week WeekKey) string {
	return week.String() + ":" + string(NoticeKindWeeklyAskDisabled)
}

// NoticeParticipant identifies a recipient at confirmation. Only the decision
// announcement includes the selected time for its answer breakdown.
type NoticeParticipant struct {
	MemberID MemberID `json:"member_id"`
	Choice   Choice   `json:"choice,omitempty"`
}

// NoticePayload is the minimal JSON payload stored in discord_notifications.payload.
// Rendered prose and display names are intentionally excluded and built from
// persisted state + Roster at delivery time.
type NoticePayload struct {
	Kind          NoticeKind          `json:"kind"`
	SessionID     SessionID           `json:"session_id,omitempty"`
	LegacyID      string              `json:"legacy_id,omitempty"`
	WeekKey       string              `json:"week_key,omitempty"`
	CandidateDate string              `json:"candidate_date,omitempty"`
	StartAt       *time.Time          `json:"start_at,omitempty"`
	CancelReason  CancelReason        `json:"cancel_reason,omitempty"`
	ActorUserID   MemberID            `json:"actor_user_id,omitempty"`
	Participants  []NoticeParticipant `json:"participants,omitempty"`
	MentionAll    bool                `json:"mention_all,omitempty"`
}

// SessionLegacyID returns the external session ID used in dedupe keys and custom_ids.
func (p NoticePayload) SessionLegacyID() string {
	if p.LegacyID != "" {
		return p.LegacyID
	}
	return string(p.SessionID)
}

// DedupeKey addresses a weekly stop by week and a session post by its external ID.
func (p NoticePayload) DedupeKey() string {
	if p.Kind == NoticeKindWeeklyAskDisabled {
		return WeeklyDisabledDedupeKey(WeekKey{key: p.WeekKey})
	}
	return SessionDedupeKey(p.SessionLegacyID(), p.Kind)
}

// MarshalPayload encodes p to JSON text and computes its 64-char lowercase
// SHA-256 hex digest for discord_notifications.payload_hash.
func (p NoticePayload) MarshalPayload() (payloadJSON, payloadHash string, err error) {
	b, err := json.Marshal(p)
	if err != nil {
		return "", "", fmt.Errorf("marshal notice payload: %w", err)
	}
	sum := sha256.Sum256(b)
	return string(b), hex.EncodeToString(sum[:]), nil
}

// DiscordNonce derives a deterministic <=25 character nonce from notificationID
// for Discord Create Message enforce_nonce duplicate suppression.
func DiscordNonce(notificationID string) string {
	sum := sha256.Sum256([]byte(notificationID))
	return hex.EncodeToString(sum[:])[:25]
}

// OutboxItem represents the head PENDING attendance notification row.
type OutboxItem struct {
	ID            string
	DedupeKey     string
	PayloadJSON   string
	NextAttemptAt time.Time
	AttemptCount  int
	MaxAttempts   int
}

// WorkSchedule contains the two database-backed sources of scheduler work.
type WorkSchedule struct {
	SessionAt time.Time
	Head      *OutboxItem
}

// NextWake returns the earliest session deadline/reminder, FIFO head attempt,
// or Friday morning, including past instants when work is already due.
func (w WorkSchedule) NextWake(now time.Time) time.Time {
	next := NextFridayAsk(now)
	if !w.SessionAt.IsZero() && w.SessionAt.Before(next) {
		next = w.SessionAt
	}
	if w.Head != nil && w.Head.NextAttemptAt.Before(next) {
		next = w.Head.NextAttemptAt
	}
	return next.In(JST)
}

// DeliveryConfirm records a successful Discord message send to commit in DB.
type DeliveryConfirm struct {
	NotificationID string
	SessionID      SessionID
	MessageID      string
	IsInitialAsk   bool
}

// DeliveryFailure records a failed Discord send attempt in DB.
type DeliveryFailure struct {
	AttemptCount   int // observed before the attempt
	NotificationID string
	NextAttemptAt  time.Time
	Permanent      bool
	ErrorCode      string
}

// StartupRecovery summarizes DB startup recovery work.
type StartupRecovery struct {
	MembersAdded         int
	MembersRenamed       int
	RecoveredFailedCount int
}
