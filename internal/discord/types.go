package discord

import (
	"context"
	"log/slog"
	"time"

	"github.com/disgoorg/snowflake/v2"
)

// Options configures the Discord adapter without importing internal/config.
type Options struct {
	Token               string
	GuildID             string
	ChannelID           string
	AllowedMemberIDs    []string
	AckTimeout          time.Duration
	SendTimeout         time.Duration
	GatewayCloseTimeout time.Duration
	IdentifyMinInterval time.Duration
	IdentifyMaxPer24h   int
	Logger              *slog.Logger
}

// ButtonStyle classifies Discord component button styles without leaking SDK types.
type ButtonStyle int

const (
	ButtonStylePrimary ButtonStyle = iota + 1
	ButtonStyleSecondary
	ButtonStyleDanger
)

// Button defines an interactive message button.
type Button struct {
	CustomID string
	Label    string
	Style    ButtonStyle
	Disabled bool
}

// Message defines an outbound Discord message, edit, or interaction response.
// Whether an interaction response is ephemeral is determined by the Client method.
type Message struct {
	Content  string
	Mentions Mentions
	Buttons  []Button
	Nonce    string
}

// CommandDef defines a guild slash command registered via bulk overwrite.
type CommandDef struct {
	Name        string
	Description string
}

// InteractionKind distinguishes slash commands from button components.
type InteractionKind int

const (
	InteractionKindCommand InteractionKind = iota + 1
	InteractionKindComponent
)

// Interaction holds sanitized fields from an incoming Discord interaction.
// The response credentials are unexported so they cannot be accidentally
// logged; only interactions received from the Gateway can be answered.
type Interaction struct {
	ID                string
	Kind              InteractionKind
	GuildID           string
	ChannelID         string
	UserID            string
	MessageID         string
	MessageEphemeral  bool // component originated on a private interaction response
	CommandName       string
	HasCommandOptions bool // includes subcommands without arguments
	CustomID          string
	ReceivedAt        time.Time

	interactionID snowflake.ID
	applicationID snowflake.ID
	token         string
}

// LogValue implements slog.LogValuer without exposing interaction token.
func (i Interaction) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("interaction_id", i.ID),
		slog.Int("kind", int(i.Kind)),
		slog.String("command", i.CommandName),
	)
}

// PreflightInfo summarizes startup REST verification results.
type PreflightInfo struct {
	ApplicationID          string
	SessionStartRemaining  int
	SessionStartResetAfter time.Duration
}

// EventHandler receives an incoming Discord interaction. It runs on the Gateway
// read loop, so it must hand the work to another goroutine and return at once.
type EventHandler func(ctx context.Context, in Interaction)
