package ui

import (
	"errors"
	"strings"

	"github.com/google/uuid"

	"momo-summit/internal/attendance"
)

// customIDSeparator separates the action and its fields in every custom_id.
const customIDSeparator = ":"

// CustomActionKind identifies the 4 button custom_id formats defined in docs/contracts.md.
type CustomActionKind string

const (
	CustomActionAsk        CustomActionKind = "ask"
	CustomActionAskAbsent  CustomActionKind = "ask_absent"
	CustomActionCancel     CustomActionKind = "cancel"
	CustomActionCancelWeek CustomActionKind = "cancel_week"
)

// ConfirmDecision distinguishes confirm vs abort dialog buttons.
type ConfirmDecision string

const (
	ConfirmDecisionConfirm ConfirmDecision = "confirm"
	ConfirmDecisionAbort   ConfirmDecision = "abort"
)

// CustomID holds a parsed, strictly validated button custom_id.
type CustomID struct {
	Kind            CustomActionKind
	SessionLegacyID string
	Choice          attendance.Choice
	WeekKey         attendance.WeekKey
	Nonce           string
	Decision        ConfirmDecision
}

// FormatAskCustomID builds ask:<sessionId>:<t2200|t2230|t2300|t2330|absent>.
func FormatAskCustomID(sessionLegacyID string, choice attendance.Choice) string {
	return joinCustomID(CustomActionAsk, sessionLegacyID, strings.ToLower(string(choice)))
}

// FormatAskAbsentCustomID builds ask_absent:<sessionId>:<confirm|abort>.
func FormatAskAbsentCustomID(sessionLegacyID string, decision ConfirmDecision) string {
	return joinCustomID(CustomActionAskAbsent, sessionLegacyID, string(decision))
}

// FormatCancelCustomID builds cancel:<sessionId>:<confirm|abort>.
func FormatCancelCustomID(sessionLegacyID string, decision ConfirmDecision) string {
	return joinCustomID(CustomActionCancel, sessionLegacyID, string(decision))
}

// FormatCancelWeekCustomID builds cancel_week:<weekKey>:<nonce>:<confirm|abort>.
func FormatCancelWeekCustomID(week attendance.WeekKey, nonce string, decision ConfirmDecision) string {
	return joinCustomID(CustomActionCancelWeek, week.String(), nonce, string(decision))
}

func joinCustomID(kind CustomActionKind, fields ...string) string {
	return string(kind) + customIDSeparator + strings.Join(fields, customIDSeparator)
}

// ParseCustomID strictly parses the 4 button custom_id formats from docs/contracts.md.
func ParseCustomID(raw string) (CustomID, error) {
	parts := strings.Split(raw, customIDSeparator)
	switch kind := CustomActionKind(parts[0]); kind {
	case CustomActionAsk:
		if len(parts) != 3 || !isCanonicalUUID(parts[1]) {
			return CustomID{}, errors.New("invalid ask custom_id")
		}
		choice, ok := parseCustomIDChoice(parts[2])
		if !ok {
			return CustomID{}, errors.New("invalid ask choice")
		}
		return CustomID{Kind: kind, SessionLegacyID: parts[1], Choice: choice}, nil

	case CustomActionAskAbsent, CustomActionCancel:
		if len(parts) != 3 || !isCanonicalUUID(parts[1]) {
			return CustomID{}, errors.New("invalid " + string(kind) + " custom_id")
		}
		decision, ok := parseConfirmDecision(parts[2])
		if !ok {
			return CustomID{}, errors.New("invalid " + string(kind) + " decision")
		}
		return CustomID{Kind: kind, SessionLegacyID: parts[1], Decision: decision}, nil

	case CustomActionCancelWeek:
		if len(parts) != 4 || !isCanonicalUUID(parts[2]) {
			return CustomID{}, errors.New("invalid cancel_week custom_id")
		}
		week, err := attendance.ParseWeekKey(parts[1])
		if err != nil {
			return CustomID{}, errors.New("invalid cancel_week key")
		}
		decision, ok := parseConfirmDecision(parts[3])
		if !ok {
			return CustomID{}, errors.New("invalid cancel_week decision")
		}
		return CustomID{Kind: kind, WeekKey: week, Nonce: parts[2], Decision: decision}, nil

	default:
		return CustomID{}, errors.New("unknown custom_id action")
	}
}

func isCanonicalUUID(s string) bool {
	u, err := uuid.Parse(s)
	return err == nil && u.String() == s
}

func parseCustomIDChoice(s string) (attendance.Choice, bool) {
	switch s {
	case "t2200":
		return attendance.ChoiceT2200, true
	case "t2230":
		return attendance.ChoiceT2230, true
	case "t2300":
		return attendance.ChoiceT2300, true
	case "t2330":
		return attendance.ChoiceT2330, true
	case "absent":
		return attendance.ChoiceAbsent, true
	default:
		return "", false
	}
}

func parseConfirmDecision(s string) (ConfirmDecision, bool) {
	switch ConfirmDecision(s) {
	case ConfirmDecisionConfirm:
		return ConfirmDecisionConfirm, true
	case ConfirmDecisionAbort:
		return ConfirmDecisionAbort, true
	default:
		return "", false
	}
}
