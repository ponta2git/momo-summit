package config

import (
	"log/slog"
	"strconv"
	"strings"
)

// Field identifies a known configuration input defined by the application.
// Unknown keys from user input must never be placed in Field.
type Field string

const (
	FieldNone              Field = ""
	FieldDiscordToken      Field = "DISCORD_TOKEN"
	FieldDatabaseURL       Field = "DATABASE_URL"
	FieldSummitConfigTOML  Field = "SUMMIT_CONFIG_TOML"
	FieldDiscordGuildID    Field = "discord.guild_id"
	FieldDiscordChannelID  Field = "discord.channel_id"
	FieldMembers           Field = "members"
	FieldMemberUserID      Field = "members[].user_id"
	FieldMemberDisplayName Field = "members[].display_name"
	FieldTuning            Field = "tuning"
)

// Reason classifies a configuration validation failure using fixed identifiers.
type Reason string

const (
	ReasonMissing      Reason = "missing"
	ReasonInvalid      Reason = "invalid"
	ReasonSyntax       Reason = "syntax"
	ReasonUnknownKey   Reason = "unknown_key"
	ReasonNotSnowflake Reason = "not_snowflake"
	ReasonWrongCount   Reason = "wrong_count"
	ReasonDuplicate    Reason = "duplicate"
	ReasonTooLong      Reason = "too_long"
)

// Problem describes a single sanitized configuration issue.
type Problem struct {
	Field  Field
	Line   int
	Reason Reason
}

// Error reports one or more sanitized configuration problems.
// It intentionally does not retain or unwrap underlying parser errors so raw
// input values, unknown key names, and parser diagnostics can never leak.
type Error struct {
	Problems []Problem
}

// Error implements error using only fixed field/reason constants and integers.
func (e *Error) Error() string {
	if e == nil || len(e.Problems) == 0 {
		return "configuration invalid"
	}
	var b strings.Builder
	b.WriteString("configuration invalid: ")
	for i, p := range e.Problems {
		if i > 0 {
			b.WriteString("; ")
		}
		if p.Field != FieldNone {
			b.WriteString(string(p.Field))
			b.WriteString(": ")
		}
		if p.Line > 0 {
			b.WriteString("line ")
			b.WriteString(strconv.Itoa(p.Line))
			b.WriteString(": ")
		}
		b.WriteString(string(p.Reason))
	}
	return b.String()
}

// LogValue implements slog.LogValuer with only sanitized structured fields.
func (e *Error) LogValue() slog.Value {
	if e == nil {
		return slog.StringValue("configuration invalid")
	}
	attrs := make([]slog.Attr, 0, len(e.Problems))
	for i, p := range e.Problems {
		problemAttrs := make([]any, 0, 3)
		if p.Field != FieldNone {
			problemAttrs = append(problemAttrs, slog.String("field", string(p.Field)))
		}
		if p.Line > 0 {
			problemAttrs = append(problemAttrs, slog.Int("line", p.Line))
		}
		problemAttrs = append(problemAttrs, slog.String("reason", string(p.Reason)))
		attrs = append(attrs, slog.Group("p"+strconv.Itoa(i), problemAttrs...))
	}
	return slog.GroupValue(attrs...)
}
