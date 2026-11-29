package discord

import (
	"context"
	"log/slog"
	"time"

	disgodiscord "github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/rest"
)

// interactionEventHandler converts INTERACTION_CREATE events into Interaction
// values stamped with their receive time and passes them to onEvent. Every
// other event and interaction type is ignored.
func (c *Client) interactionEventHandler(ctx context.Context, onEvent EventHandler) gateway.EventHandlerFunc {
	return func(_ gateway.Gateway, eventType gateway.EventType, _ int, event gateway.EventData) {
		if eventType != gateway.EventTypeInteractionCreate || onEvent == nil {
			return
		}
		receivedAt := time.Now()
		ev, ok := event.(gateway.EventInteractionCreate)
		if !ok {
			return
		}
		in, ok := c.toInteraction(ctx, ev.Interaction, receivedAt)
		if !ok {
			return
		}
		onEvent(ctx, in)
	}
}

// toInteraction keeps only the fields the bot validates. The SDK accessors
// assume a well-formed payload, so a malformed one is dropped instead of
// panicking on the Gateway read loop.
func (c *Client) toInteraction(ctx context.Context, raw disgodiscord.Interaction, receivedAt time.Time) (in Interaction, ok bool) {
	defer func() {
		if rec := recover(); rec != nil {
			c.logger().ErrorContext(ctx, "malformed discord interaction dropped")
			in, ok = Interaction{}, false
		}
	}()

	switch v := raw.(type) {
	case disgodiscord.ApplicationCommandInteraction:
		data, isSlash := v.Data.(disgodiscord.SlashCommandInteractionData)
		if !isSlash {
			return Interaction{}, false
		}
		in.Kind = InteractionKindCommand
		in.CommandName = data.CommandName()
	case disgodiscord.ComponentInteraction:
		data, isButton := v.Data.(disgodiscord.ButtonInteractionData)
		if !isButton {
			return Interaction{}, false
		}
		in.Kind = InteractionKindComponent
		in.CustomID = data.CustomID()
		in.MessageID = v.Message.ID.String()
	default:
		return Interaction{}, false
	}

	in.ID = raw.ID().String()
	if guildID := raw.GuildID(); guildID != nil {
		in.GuildID = guildID.String()
	}
	if ch := raw.Channel(); ch.MessageChannel != nil {
		in.ChannelID = ch.ID().String()
	}
	// The member is present in guilds; the user only in direct messages.
	if member := raw.Member(); member != nil {
		in.UserID = member.User.ID.String()
	} else {
		in.UserID = raw.User().ID.String()
	}
	in.ReceivedAt = receivedAt
	in.interactionID = raw.ID()
	in.applicationID = raw.ApplicationID()
	in.token = raw.Token()
	return in, true
}

func (c *Client) logger() *slog.Logger {
	if c.opts.Logger != nil {
		return c.opts.Logger
	}
	return slog.Default()
}

// DeferUpdate acknowledges a button interaction (deferred message update) on
// the dedicated ack REST client.
func (c *Client) DeferUpdate(ctx context.Context, in Interaction) error {
	return c.respond(ctx, "defer_update", in, disgodiscord.InteractionResponse{
		Type: disgodiscord.InteractionResponseTypeDeferredUpdateMessage,
	})
}

// DeferReplyEphemeral acknowledges a slash command with a deferred reply that
// only the caller can see, on the dedicated ack REST client.
func (c *Client) DeferReplyEphemeral(ctx context.Context, in Interaction) error {
	am := denyAllAllowedMentions()
	return c.respond(ctx, "defer_reply_ephemeral", in, disgodiscord.InteractionResponse{
		Type: disgodiscord.InteractionResponseTypeDeferredCreateMessage,
		Data: disgodiscord.MessageCreate{
			AllowedMentions: &am,
			Flags:           disgodiscord.MessageFlagEphemeral,
		},
	})
}

// ReplyEphemeral immediately answers a slash command with a reply only the
// caller can see (e.g., while not ready), on the dedicated ack REST client.
func (c *Client) ReplyEphemeral(ctx context.Context, in Interaction, msg Message) error {
	const op = "reply_ephemeral"
	am, components, err := c.prepare(msg)
	if err != nil {
		return &Error{Op: op, Kind: ErrorKindPermanent}
	}
	return c.respond(ctx, op, in, disgodiscord.InteractionResponse{
		Type: disgodiscord.InteractionResponseTypeCreateMessage,
		Data: ephemeralCreate(msg, am, components),
	})
}

// EditReply replaces the deferred reply of a slash command with explicit AllowedMentions.
func (c *Client) EditReply(ctx context.Context, in Interaction, msg Message) error {
	const op = "edit_reply"
	if in.token == "" {
		return &Error{Op: op, Kind: ErrorKindPermanent}
	}
	am, components, err := c.prepare(msg)
	if err != nil {
		return &Error{Op: op, Kind: ErrorKindPermanent}
	}
	if _, err := c.normalRest.UpdateInteractionResponse(in.applicationID, in.token, messageUpdate(msg, am, components), rest.WithCtx(ctx)); err != nil {
		return classifyRESTError(op, err)
	}
	return nil
}

// FollowupEphemeral sends a follow-up only the caller can see with explicit AllowedMentions.
func (c *Client) FollowupEphemeral(ctx context.Context, in Interaction, msg Message) error {
	const op = "followup_ephemeral"
	if in.token == "" {
		return &Error{Op: op, Kind: ErrorKindPermanent}
	}
	am, components, err := c.prepare(msg)
	if err != nil {
		return &Error{Op: op, Kind: ErrorKindPermanent}
	}
	if _, err := c.normalRest.CreateFollowupMessage(in.applicationID, in.token, ephemeralCreate(msg, am, components), rest.WithCtx(ctx)); err != nil {
		return classifyRESTError(op, err)
	}
	return nil
}

// respond sends an initial interaction response on the ack REST client, which
// is independent of the normal REST client used for channel messages.
func (c *Client) respond(ctx context.Context, op string, in Interaction, resp disgodiscord.InteractionResponse) error {
	if in.token == "" {
		return &Error{Op: op, Kind: ErrorKindPermanent}
	}
	if err := c.ackRest.CreateInteractionResponse(in.interactionID, in.token, resp, rest.WithCtx(ctx)); err != nil {
		return classifyRESTError(op, err)
	}
	return nil
}

func ephemeralCreate(msg Message, am disgodiscord.AllowedMentions, components []disgodiscord.LayoutComponent) disgodiscord.MessageCreate {
	return disgodiscord.MessageCreate{
		Content:         msg.Content,
		Components:      components,
		AllowedMentions: &am,
		Flags:           disgodiscord.MessageFlagEphemeral,
	}
}
