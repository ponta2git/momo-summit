package bot

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"momo-summit/internal/attendance"
	"momo-summit/internal/discord"
	"momo-summit/internal/ui"
)

func (e *engine) deliver(ctx context.Context, item *attendance.OutboxItem) error {
	var payload attendance.NoticePayload
	if err := json.Unmarshal([]byte(item.PayloadJSON), &payload); err != nil {
		return e.recordFailure(ctx, item, "invalid_payload", true, 0)
	}
	msg, ok := ui.RenderNotice(payload, e.opts.Roster)
	if !ok || item.DedupeKey != payload.SessionKey() {
		return e.recordFailure(ctx, item, "invalid_payload", true, 0)
	}
	if payload.Kind == attendance.NoticeKindReminder && payload.StartAt != nil {
		now := e.snapshotNow()
		if !now.Before(*payload.StartAt) {
			if err := e.store.CancelExpiredNotification(ctx, now, item.ID); err != nil {
				return err
			}
			e.log.InfoContext(ctx, "expired reminder cancelled", slog.String("notification_id", item.ID))
			return nil
		}
	}
	msg.Nonce = attendance.DiscordNonce(item.ID)
	sendCtx, cancel := context.WithTimeout(ctx, e.opts.DiscordSendTimeout)
	defer cancel()
	messageID, err := e.dc.SendChannelMessage(sendCtx, msg)
	if err != nil || messageID == "" {
		if de, ok := errors.AsType[*discord.Error](err); ok {
			return e.recordFailure(ctx, item, string(de.Kind), de.Kind == discord.ErrorKindPermanent, de.RetryAfter)
		}
		return e.recordFailure(ctx, item, "unconfirmed_send", false, 0)
	}
	e.pending = &attendance.DeliveryConfirm{NotificationID: item.ID, SessionID: payload.SessionID, MessageID: messageID, IsInitialAsk: payload.Kind == attendance.NoticeKindAsk}
	return e.confirmPending(ctx)
}

func (e *engine) recordFailure(ctx context.Context, item *attendance.OutboxItem, code string, permanent bool, retryAfter time.Duration) error {
	now := e.snapshotNow()
	attempt := item.AttemptCount + 1
	terminal := permanent || attempt >= item.MaxAttempts
	failure := attendance.DeliveryFailure{NotificationID: item.ID, AttemptCount: item.AttemptCount, ErrorCode: code, Permanent: terminal}
	if !terminal {
		failure.NextAttemptAt = now.Add(JitteredBackoff(e.opts.OutboxBackoffInitial, e.opts.OutboxBackoffMax, attempt, retryAfter))
	}
	e.log.WarnContext(ctx, "outbox delivery failed", slog.String("notification_id", item.ID), slog.String("reason", code),
		slog.Int("attempt", attempt), slog.Bool("terminal", terminal))
	return e.store.FailDelivery(ctx, now, failure)
}
