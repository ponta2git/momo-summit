package config_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"momo-summit/internal/config"
)

// validEnv returns the three environment inputs of a valid configuration,
// with the example document from the repository.
func validEnv(tb testing.TB) map[string]string {
	tb.Helper()
	//nolint:gosec // fictional credentials for tests
	return map[string]string{
		"DISCORD_TOKEN":      "example-bot-token",
		"DATABASE_URL":       "postgresql://pooler.example.com/summit?sslmode=require",
		"SUMMIT_CONFIG_TOML": exampleTOML(tb),
	}
}

func exampleTOML(tb testing.TB) string {
	tb.Helper()
	rawTOML, err := os.ReadFile("../../config.example.toml")
	if err != nil {
		tb.Fatalf("read config.example.toml: %v", err)
	}
	return string(rawTOML)
}

func mapLookup(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

// TestLoadValidExampleTOML checks every field Load returns for the example
// document, so the example stays a valid configuration.
func TestLoadValidExampleTOML(t *testing.T) {
	t.Parallel()

	env := validEnv(t)
	cfg, err := config.Load(mapLookup(env))
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	if cfg.DiscordToken.Value() != env["DISCORD_TOKEN"] || cfg.DatabaseURL.Value() != env["DATABASE_URL"] {
		t.Errorf("Load() did not keep the supplied credentials")
	}
	if want := (config.DiscordConfig{GuildID: "123456789012345678", ChannelID: "223456789012345678"}); cfg.Discord != want {
		t.Errorf("Discord = %+v, want %+v", cfg.Discord, want)
	}
	wantMembers := []config.MemberConfig{
		{UserID: "323456789012345678", DisplayName: "メンバーA"},
		{UserID: "423456789012345678", DisplayName: "メンバーB"},
		{UserID: "523456789012345678", DisplayName: "メンバーC"},
		{UserID: "623456789012345678", DisplayName: "メンバーD"},
	}
	if !slices.Equal(cfg.Members, wantMembers) {
		t.Errorf("Members = %+v, want %+v", cfg.Members, wantMembers)
	}
	if cfg.Tuning != config.DefaultTuning() {
		t.Errorf("Tuning = %+v, want the defaults", cfg.Tuning)
	}
	if cfg.DiscordToken.String() != "[REDACTED]" || fmt.Sprintf("%#v", cfg.DatabaseURL) != "[REDACTED]" {
		t.Errorf("Secret formatting leaked value")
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

func TestLoadRequiresEachEnvironmentInput(t *testing.T) {
	t.Parallel()
	for _, field := range []config.Field{config.FieldDiscordToken, config.FieldDatabaseURL, config.FieldSummitConfigTOML} {
		for _, present := range []bool{false, true} {
			env := validEnv(t)
			if present {
				env[string(field)] = " \t\n"
			} else {
				delete(env, string(field))
			}
			_, err := config.Load(mapLookup(env))
			got, ok := errors.AsType[*config.Error](err)
			want := config.Problem{Field: field, Reason: config.ReasonMissing}
			if !ok || !slices.Equal(got.Problems, []config.Problem{want}) {
				t.Fatalf("%s present=%t: got %v, want only %+v", field, present, err, want)
			}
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
	// Every problem is reported, and nothing else; the order is not part of
	// the contract.
	want := []config.Problem{
		{Field: config.FieldDiscordGuildID, Reason: config.ReasonNotSnowflake},
		{Field: config.FieldMembers, Reason: config.ReasonWrongCount},
		{Field: config.FieldMemberDisplayName, Reason: config.ReasonTooLong},
		{Field: config.FieldMemberUserID, Reason: config.ReasonDuplicate},
	}
	got := slices.Clone(cfgErr.Problems)
	byFieldThenReason := func(a, b config.Problem) int {
		return cmp.Or(cmp.Compare(a.Field, b.Field), cmp.Compare(a.Reason, b.Reason))
	}
	slices.SortFunc(got, byFieldThenReason)
	slices.SortFunc(want, byFieldThenReason)
	if !slices.Equal(got, want) {
		t.Errorf("problems = %+v, want %+v", got, want)
	}
}

func FuzzLoadRedactsInputs(f *testing.F) {
	// The same marker is recognizable in plain text and JSON, even when the
	// surrounding input contains quotes, control bytes or invalid UTF-8.
	const marker = "ExamplePrivateValue9"
	valid := exampleTOML(f)
	dsn := "postgres://user:" + marker + "@example.invalid/db"
	f.Add(valid, dsn, marker)
	f.Add(valid, "http://"+marker+"@example.invalid", marker)
	f.Add(valid, "postgres://\x7f"+marker, marker)
	f.Add(marker+" = '"+marker+"'\n"+valid, dsn, marker)
	f.Add("[discord]\nguild_id = '"+marker, dsn, marker)
	f.Add("[discord]\nguild_id = \"bad\"\nchannel_id = \"123\"\n[[members]]\nuser_id = \"bad\"\ndisplay_name = \""+strings.Repeat("あ", 33)+"\"\n", dsn, marker)
	f.Add("", "", "")

	allowedFields := []config.Field{
		config.FieldNone, config.FieldDiscordToken, config.FieldDatabaseURL, config.FieldSummitConfigTOML,
		config.FieldDiscordGuildID, config.FieldDiscordChannelID, config.FieldMembers,
		config.FieldMemberUserID, config.FieldMemberDisplayName, config.FieldTuning,
	}
	allowedReasons := []config.Reason{
		config.ReasonMissing, config.ReasonInvalid, config.ReasonSyntax, config.ReasonUnknownKey,
		config.ReasonNotSnowflake, config.ReasonWrongCount, config.ReasonDuplicate, config.ReasonTooLong,
	}

	f.Fuzz(func(t *testing.T, document, databaseURL, token string) {
		cfg, err := config.Load(mapLookup(map[string]string{
			"SUMMIT_CONFIG_TOML": document,
			"DATABASE_URL":       databaseURL,
			"DISCORD_TOKEN":      token,
		}))
		var logBuf bytes.Buffer
		logger := slog.New(slog.NewJSONHandler(&logBuf, nil))
		if err == nil {
			if cfg.DiscordToken.Value() != strings.TrimSpace(token) || cfg.DatabaseURL.Value() != strings.TrimSpace(databaseURL) {
				t.Fatal("accepted configuration did not retain the supplied credentials")
			}
			for _, formatted := range []string{
				cfg.DiscordToken.String(),
				fmt.Sprintf("%#v", cfg.DiscordToken),
				cfg.DatabaseURL.String(),
				fmt.Sprintf("%#v", cfg.DatabaseURL),
			} {
				if formatted != "[REDACTED]" {
					t.Fatalf("secret formatted as %q, want [REDACTED]", formatted)
				}
			}
			logger.InfoContext(t.Context(), "loaded", slog.Any("token", cfg.DiscordToken), slog.Any("dsn", cfg.DatabaseURL))
			for _, fragment := range []string{`"token":"[REDACTED]"`, `"dsn":"[REDACTED]"`} {
				if !strings.Contains(logBuf.String(), fragment) {
					t.Fatalf("secret attribute missing or unredacted: want %s", fragment)
				}
			}
			return
		}

		cfgErr, ok := errors.AsType[*config.Error](err)
		_, multiUnwrap := err.(interface{ Unwrap() []error })
		if !ok || len(cfgErr.Problems) == 0 || errors.Unwrap(err) != nil || multiUnwrap {
			t.Fatalf("want classified configuration problems without underlying diagnostics, got %T", err)
		}
		for _, p := range cfgErr.Problems {
			if !slices.Contains(allowedFields, p.Field) || !slices.Contains(allowedReasons, p.Reason) || p.Line < 0 {
				t.Fatal("configuration problem contains a field, reason or line outside the diagnostic contract")
			}
		}

		// Verify Error() and JSON logs consist exclusively of allowlisted codes
		// and line numbers, so arbitrary mutated inputs can never escape even
		// when the initial marker is absent.
		verifySanitizedConfigErrorText(t, err.Error(), allowedFields, allowedReasons)

		logger.ErrorContext(t.Context(), "configuration invalid", slog.Any("problems", err))
		verifySanitizedConfigLogJSON(t, logBuf.Bytes(), allowedFields, allowedReasons)

		if strings.Contains(err.Error(), marker) || strings.Contains(logBuf.String(), marker) {
			t.Fatal("input marker escaped into a configuration diagnostic")
		}
	})
}

func verifySanitizedConfigErrorText(t *testing.T, msg string, allowedFields []config.Field, allowedReasons []config.Reason) {
	t.Helper()
	rest, ok := strings.CutPrefix(msg, "configuration invalid: ")
	if !ok || rest == "" {
		t.Fatalf("error message outside sanitized format: %q", msg)
	}
	for part := range strings.SplitSeq(rest, "; ") {
		tokens := strings.Split(part, ": ")
		if len(tokens) == 0 || len(tokens) > 3 {
			t.Fatalf("error clause %q outside sanitized format", part)
		}
		reason := config.Reason(tokens[len(tokens)-1])
		if !slices.Contains(allowedReasons, reason) {
			t.Fatalf("error clause %q contains non-allowlisted reason", part)
		}
		for _, prefix := range tokens[:len(tokens)-1] {
			if lineText, isLine := strings.CutPrefix(prefix, "line "); isLine {
				if n, err := strconv.Atoi(lineText); err != nil || n <= 0 {
					t.Fatalf("error clause %q contains invalid line token", part)
				}
				continue
			}
			field := config.Field(prefix)
			if field == config.FieldNone || !slices.Contains(allowedFields, field) {
				t.Fatalf("error clause %q contains non-allowlisted field", part)
			}
		}
	}
}

func verifySanitizedConfigLogJSON(t *testing.T, raw []byte, allowedFields []config.Field, allowedReasons []config.Reason) {
	t.Helper()
	var entry struct {
		Problems map[string]map[string]any `json:"problems"`
	}
	if err := json.Unmarshal(raw, &entry); err != nil || len(entry.Problems) == 0 {
		t.Fatalf("unmarshal sanitized config log: %v", err)
	}
	for _, item := range entry.Problems {
		reasonRaw, hasReason := item["reason"]
		reason, ok := reasonRaw.(string)
		if !hasReason || !ok || !slices.Contains(allowedReasons, config.Reason(reason)) {
			t.Fatalf("log problem missing allowlisted reason: %+v", item)
		}
		for k, v := range item {
			switch k {
			case "reason":
			case "field":
				field, ok := v.(string)
				if !ok || config.Field(field) == config.FieldNone || !slices.Contains(allowedFields, config.Field(field)) {
					t.Fatalf("log problem contains non-allowlisted field: %+v", item)
				}
			case "line":
				n, ok := v.(float64)
				if !ok || n <= 0 || n != float64(int(n)) {
					t.Fatalf("log problem contains invalid line: %+v", item)
				}
			default:
				t.Fatalf("log problem contains unexpected key %q", k)
			}
		}
	}
}
