package config_test

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"

	"momo-summit/internal/config"
)

func TestDefaultTuningValid(t *testing.T) {
	t.Parallel()
	if err := config.DefaultTuning().Validate(); err != nil {
		t.Fatalf("DefaultTuning().Validate() failed: %v", err)
	}
}

func TestLoadValidExampleTOML(t *testing.T) {
	t.Parallel()

	rawTOML, err := os.ReadFile("../../config.example.toml")
	if err != nil {
		t.Fatalf("read config.example.toml: %v", err)
	}

	//nolint:gosec // synthetic test fixture values
	env := map[string]string{
		"DISCORD_TOKEN":      "example-bot-token",
		"DATABASE_URL":       "postgresql://pooler.example.com/summit?sslmode=require",
		"SUMMIT_CONFIG_TOML": string(rawTOML),
	}

	cfg, err := config.Load(mapLookup(env))
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	if cfg.Discord.GuildID != "123456789012345678" {
		t.Fatalf("guild_id = %q, want 123456789012345678", cfg.Discord.GuildID)
	}
	if len(cfg.Members) != 4 {
		t.Fatalf("len(Members) = %d, want 4", len(cfg.Members))
	}
	if cfg.DiscordToken.String() != "[REDACTED]" || fmt.Sprintf("%#v", cfg.DatabaseURL) != "[REDACTED]" {
		t.Fatalf("Secret formatting leaked value")
	}
}

func TestLoadSanitizesErrorsAndUnknownKeys(t *testing.T) {
	t.Parallel()

	const (
		dsnCanary        = "CANARY_DSN_98765"
		unknownKeyCanary = "CANARY_UNKNOWN_KEY_XYZ"
		valueCanary      = "CANARY_VALUE_43210"
	)

	env := map[string]string{
		"DISCORD_TOKEN": "token-ok",
		"DATABASE_URL":  "http://" + dsnCanary + "@invalid",
		"SUMMIT_CONFIG_TOML": "[discord]\n" +
			unknownKeyCanary + " = \"" + valueCanary + "\"\n" +
			"guild_id = \"123456789012345678\"\n",
	}

	_, err := config.Load(mapLookup(env))
	if err == nil {
		t.Fatal("Load() expected error, got nil")
	}

	cfgErr, ok := errors.AsType[*config.Error](err)
	if !ok {
		t.Fatalf("error type = %T, want *config.Error", err)
	}

	var foundUnknownLine2 bool
	for _, p := range cfgErr.Problems {
		if p.Reason == config.ReasonUnknownKey && p.Line == 2 && p.Field == config.FieldNone {
			foundUnknownLine2 = true
		}
	}
	if !foundUnknownLine2 {
		t.Fatalf("expected unknown_key at line 2 with empty field, got %+v", cfgErr.Problems)
	}

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))
	logger.ErrorContext(t.Context(), "config failed", slog.Any("problems", cfgErr))

	combined := err.Error() + "\n" + logBuf.String()
	for _, marker := range []string{dsnCanary, unknownKeyCanary, valueCanary} {
		if strings.Contains(combined, marker) {
			t.Errorf("sanitized output leaked marker %q:\n%s", marker, combined)
		}
	}
}

func TestLoadValidationRules(t *testing.T) {
	t.Parallel()

	longName := strings.Repeat("あ", 33)
	env := map[string]string{
		"DISCORD_TOKEN": "token-ok",
		"DATABASE_URL":  "postgres://host.example/db",
		"SUMMIT_CONFIG_TOML": `
[discord]
guild_id = "12345"
channel_id = "223456789012345678"

[[members]]
user_id = "323456789012345678"
display_name = "` + longName + `"

[[members]]
user_id = "323456789012345678"
display_name = "B"
`,
	}

	_, err := config.Load(mapLookup(env))
	cfgErr, ok := errors.AsType[*config.Error](err)
	if !ok {
		t.Fatalf("expected *config.Error, got %v", err)
	}

	has := func(f config.Field, r config.Reason) bool {
		for _, p := range cfgErr.Problems {
			if p.Field == f && p.Reason == r {
				return true
			}
		}
		return false
	}

	if !has(config.FieldDiscordGuildID, config.ReasonNotSnowflake) {
		t.Errorf("missing guild_id not_snowflake in %+v", cfgErr.Problems)
	}
	if !has(config.FieldMembers, config.ReasonWrongCount) {
		t.Errorf("missing members wrong_count in %+v", cfgErr.Problems)
	}
	if !has(config.FieldMemberUserID, config.ReasonDuplicate) {
		t.Errorf("missing member user_id duplicate in %+v", cfgErr.Problems)
	}
	if !has(config.FieldMemberDisplayName, config.ReasonTooLong) {
		t.Errorf("missing member display_name too_long in %+v", cfgErr.Problems)
	}
}

func mapLookup(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}
