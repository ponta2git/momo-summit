package config

import (
	"errors"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/pelletier/go-toml/v2"
)

const (
	envDiscordToken     = "DISCORD_TOKEN"
	envDatabaseURL      = "DATABASE_URL"
	envSummitConfigTOML = "SUMMIT_CONFIG_TOML"

	requiredMemberCount = 4
	maxDisplayNameRunes = 32
	minSnowflakeDigits  = 17
	maxSnowflakeDigits  = 20
)

// Config holds validated startup configuration from the three required
// environment variables and validated runtime tuning defaults.
type Config struct {
	DiscordToken Secret
	DatabaseURL  Secret
	Discord      DiscordConfig
	Members      []MemberConfig
	Tuning       Tuning
}

// DiscordConfig holds environment-specific Discord identifiers.
type DiscordConfig struct {
	GuildID   string
	ChannelID string
}

// MemberConfig holds one fixed participant entry.
type MemberConfig struct {
	UserID      string
	DisplayName string
}

type rawTOMLConfig struct {
	Discord rawDiscordTOML  `toml:"discord"`
	Members []rawMemberTOML `toml:"members"`
}

type rawDiscordTOML struct {
	GuildID   string `toml:"guild_id"`
	ChannelID string `toml:"channel_id"`
}

type rawMemberTOML struct {
	UserID      string `toml:"user_id"`
	DisplayName string `toml:"display_name"`
}

// Load reads and validates the three required environment variables once at
// startup. Returned errors never include raw env values, unknown key names, or
// parser diagnostics.
func Load(lookup func(string) (string, bool)) (Config, error) {
	var problems []Problem

	token := lookupTrimmed(lookup, envDiscordToken)
	if token == "" {
		problems = append(problems, Problem{Field: FieldDiscordToken, Reason: ReasonMissing})
	}

	dbURL := lookupTrimmed(lookup, envDatabaseURL)
	if dbURL == "" {
		problems = append(problems, Problem{Field: FieldDatabaseURL, Reason: ReasonMissing})
	} else if !isValidPostgresURL(dbURL) {
		problems = append(problems, Problem{Field: FieldDatabaseURL, Reason: ReasonInvalid})
	}

	rawTOML, ok := lookup(envSummitConfigTOML)
	var doc rawTOMLConfig
	if !ok || strings.TrimSpace(rawTOML) == "" {
		problems = append(problems, Problem{Field: FieldSummitConfigTOML, Reason: ReasonMissing})
	} else {
		dec := toml.NewDecoder(strings.NewReader(rawTOML))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&doc); err != nil {
			problems = append(problems, classifyTOMLError(err)...)
		} else {
			problems = append(problems, validateDocument(doc)...)
		}
	}

	tuning := DefaultTuning()
	if err := tuning.Validate(); err != nil {
		problems = append(problems, Problem{Field: FieldTuning, Reason: ReasonInvalid})
	}

	if len(problems) > 0 {
		return Config{}, &Error{Problems: problems}
	}

	members := make([]MemberConfig, len(doc.Members))
	for i, m := range doc.Members {
		members[i] = MemberConfig{
			UserID:      m.UserID,
			DisplayName: strings.TrimSpace(m.DisplayName),
		}
	}

	return Config{
		DiscordToken: NewSecret(token),
		DatabaseURL:  NewSecret(dbURL),
		Discord: DiscordConfig{
			GuildID:   doc.Discord.GuildID,
			ChannelID: doc.Discord.ChannelID,
		},
		Members: members,
		Tuning:  tuning,
	}, nil
}

func lookupTrimmed(lookup func(string) (string, bool), key string) string {
	v, ok := lookup(key)
	if !ok {
		return ""
	}
	return strings.TrimSpace(v)
}

func isValidPostgresURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	if u.Scheme != "postgres" && u.Scheme != "postgresql" {
		return false
	}
	return u.Host != ""
}

// classifyTOMLError extracts only safe reason constants and 1-based line
// numbers. StrictMissingError must be checked before DecodeError because
// StrictMissingError unwraps to DecodeError.
func classifyTOMLError(err error) []Problem {
	if strict, ok := errors.AsType[*toml.StrictMissingError](err); ok {
		problems := make([]Problem, 0, len(strict.Errors))
		for i := range strict.Errors {
			row, _ := strict.Errors[i].Position()
			problems = append(problems, Problem{
				Field:  FieldNone,
				Line:   row,
				Reason: ReasonUnknownKey,
			})
		}
		if len(problems) == 0 {
			return []Problem{{Field: FieldNone, Reason: ReasonUnknownKey}}
		}
		return problems
	}
	if dec, ok := errors.AsType[*toml.DecodeError](err); ok {
		row, _ := dec.Position()
		return []Problem{{
			Field:  FieldSummitConfigTOML,
			Line:   row,
			Reason: ReasonSyntax,
		}}
	}
	return []Problem{{Field: FieldSummitConfigTOML, Reason: ReasonSyntax}}
}

func validateDocument(doc rawTOMLConfig) []Problem {
	var problems []Problem

	if doc.Discord.GuildID == "" {
		problems = append(problems, Problem{Field: FieldDiscordGuildID, Reason: ReasonMissing})
	} else if !isSnowflake(doc.Discord.GuildID) {
		problems = append(problems, Problem{Field: FieldDiscordGuildID, Reason: ReasonNotSnowflake})
	}

	if doc.Discord.ChannelID == "" {
		problems = append(problems, Problem{Field: FieldDiscordChannelID, Reason: ReasonMissing})
	} else if !isSnowflake(doc.Discord.ChannelID) {
		problems = append(problems, Problem{Field: FieldDiscordChannelID, Reason: ReasonNotSnowflake})
	}

	if len(doc.Members) != requiredMemberCount {
		problems = append(problems, Problem{Field: FieldMembers, Reason: ReasonWrongCount})
	}

	seen := make(map[string]struct{}, len(doc.Members))
	for _, m := range doc.Members {
		switch {
		case m.UserID == "":
			problems = append(problems, Problem{Field: FieldMemberUserID, Reason: ReasonMissing})
		case !isSnowflake(m.UserID):
			problems = append(problems, Problem{Field: FieldMemberUserID, Reason: ReasonNotSnowflake})
		default:
			if _, dup := seen[m.UserID]; dup {
				problems = append(problems, Problem{Field: FieldMemberUserID, Reason: ReasonDuplicate})
			}
			seen[m.UserID] = struct{}{}
		}

		name := strings.TrimSpace(m.DisplayName)
		switch {
		case name == "":
			problems = append(problems, Problem{Field: FieldMemberDisplayName, Reason: ReasonMissing})
		case utf8.RuneCountInString(name) > maxDisplayNameRunes:
			problems = append(problems, Problem{Field: FieldMemberDisplayName, Reason: ReasonTooLong})
		}
	}

	return problems
}

func isSnowflake(s string) bool {
	if len(s) < minSnowflakeDigits || len(s) > maxSnowflakeDigits {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
