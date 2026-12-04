package ui_test

import (
	"reflect"
	"testing"

	"momo-summit/internal/attendance"
	"momo-summit/internal/discord"
	"momo-summit/internal/ui"
)

func TestRejectMessages(t *testing.T) {
	t.Parallel()
	reasons := []ui.RejectReason{
		ui.RejectWrongGuild, ui.RejectWrongChannel, ui.RejectNotMember,
		ui.RejectInvalidButton, ui.RejectUnknownCommand, ui.RejectUnavailable,
	}
	seen := map[string]ui.RejectReason{}
	for _, reason := range reasons {
		msg := ui.RejectMessage(reason)
		if msg.Content == "" || !reflect.DeepEqual(msg.Mentions, discord.MentionNone()) || len(msg.Buttons) != 0 {
			t.Errorf("%s: reject message %+v must be plain text without mentions or buttons", reason, msg)
		}
		if prev, dup := seen[msg.Content]; dup {
			t.Errorf("%s and %s share the text %q", reason, prev, msg.Content)
		}
		seen[msg.Content] = reason
	}
	for _, msg := range []discord.Message{ui.TryAgainLaterMessage(), ui.UncertainOutcomeMessage(), ui.ReadFailedMessage(), ui.BusyMessage()} {
		if msg.Content == "" || !reflect.DeepEqual(msg.Mentions, discord.MentionNone()) || len(msg.Buttons) != 0 {
			t.Errorf("message %+v must be plain text without mentions or buttons", msg)
		}
	}
	for _, kind := range []attendance.OutcomeKind{
		attendance.OutcomeAccepted,
		attendance.OutcomeRejectedNotFound,
		attendance.OutcomeRejectedNotActive,
		attendance.OutcomeRejectedExpired,
		attendance.OutcomeRejectedStaleMsg,
		attendance.OutcomeRejectedPendingMsg,
		attendance.OutcomeRejectedConflict,
		attendance.OutcomeRejectedAlreadySet,
		attendance.OutcomeKind("unexpected"),
	} {
		msg := ui.CommandOutcomeMessage(kind)
		if msg.Content == "" || !reflect.DeepEqual(msg.Mentions, discord.MentionNone()) || len(msg.Buttons) != 0 {
			t.Errorf("CommandOutcomeMessage(%q) = %+v must be plain text without mentions or buttons", kind, msg)
		}
	}
}
