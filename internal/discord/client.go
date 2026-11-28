package discord

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	disgodiscord "github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

// Client wraps disgo's gateway and rest packages behind a narrow, safe boundary.
// Ack REST and normal REST use independent http.Client instances with zero retries.
type Client struct {
	opts            Options
	guildID         snowflake.ID
	channelID       snowflake.ID
	rosterAllowlist map[string]struct{}

	ackRest    rest.Rest
	normalRest rest.Rest
	limiter    *IdentifyRateLimiter

	gwMu sync.Mutex
	gw   gateway.Gateway
}

// NewClient constructs a Discord Client with separated ack/normal REST clients,
// default deny-all allowed_mentions, and a sanitized SDK slog logger.
func NewClient(opts Options) (*Client, error) {
	guildID, err := snowflake.Parse(opts.GuildID)
	if err != nil {
		return nil, &Error{Op: "new_client", Kind: ErrorKindPrecondition}
	}
	channelID, err := snowflake.Parse(opts.ChannelID)
	if err != nil {
		return nil, &Error{Op: "new_client", Kind: ErrorKindPrecondition}
	}

	allowlist := make(map[string]struct{}, len(opts.AllowedMemberIDs))
	for _, id := range opts.AllowedMemberIDs {
		allowlist[id] = struct{}{}
	}

	sdkLog := NewSDKLogger(opts.Logger)
	deny := denyAllAllowedMentions()

	newREST := func(timeout time.Duration) rest.Rest {
		httpClient := &http.Client{
			Timeout: timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
		rc := rest.NewClient(
			opts.Token,
			rest.WithHTTPClient(httpClient),
			rest.WithLogger(sdkLog),
			rest.WithRateLimiterConfigOpts(
				rest.WithMaxRetries(0),
				rest.WithRateLimiterLogger(sdkLog),
			),
		)
		return rest.New(rc, rest.WithDefaultAllowedMentions(deny))
	}

	return &Client{
		opts:            opts,
		guildID:         guildID,
		channelID:       channelID,
		rosterAllowlist: allowlist,
		ackRest:         newREST(opts.AckTimeout),
		normalRest:      newREST(opts.SendTimeout),
		limiter:         NewIdentifyRateLimiter(opts.IdentifyMinInterval, opts.IdentifyMaxPer24h, nil),
	}, nil
}

// Preflight verifies the bot token via GET /gateway/bot and resolves the
// application ID via GET /oauth2/applications/@me before opening the Gateway.
func (c *Client) Preflight(ctx context.Context) (PreflightInfo, error) {
	gwBot, err := c.normalRest.GetGatewayBot(rest.WithCtx(ctx))
	if err != nil {
		return PreflightInfo{}, classifyRESTError("get_gateway_bot", err, http.StatusUnauthorized)
	}
	app, err := c.normalRest.GetCurrentApplication(rest.WithCtx(ctx))
	if err != nil {
		return PreflightInfo{}, classifyRESTError("get_current_application", err, http.StatusUnauthorized)
	}
	return PreflightInfo{
		ApplicationID:          app.ID.String(),
		SessionStartRemaining:  gwBot.SessionStartLimit.Remaining,
		SessionStartResetAfter: time.Duration(gwBot.SessionStartLimit.ResetAfter) * time.Millisecond,
	}, nil
}

// SyncCommands bulk-overwrites the 4 guild slash commands on the configured guild.
func (c *Client) SyncCommands(ctx context.Context, appID string, defs []CommandDef) error {
	parsedAppID, err := snowflake.Parse(appID)
	if err != nil {
		return &Error{Op: "sync_commands", Kind: ErrorKindPrecondition}
	}
	creates := make([]disgodiscord.ApplicationCommandCreate, 0, len(defs))
	for _, d := range defs {
		creates = append(creates, disgodiscord.SlashCommandCreate{
			Name:        d.Name,
			Description: d.Description,
		})
	}
	if _, err := c.normalRest.SetGuildCommands(parsedAppID, c.guildID, creates, rest.WithCtx(ctx)); err != nil {
		return classifyRESTError("sync_commands", err, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound)
	}
	return nil
}

// OpenGateway opens the disgo Gateway once with IntentGuilds only, spawning
// handler goroutines outside the Gateway read loop, and reports fatal close
// codes via onFatalClose (including errors returned directly by Open).
func (c *Client) OpenGateway(ctx context.Context, onEvent EventHandler, onFatalClose func(error)) error {
	sdkLog := NewSDKLogger(c.opts.Logger)

	gw := gateway.New(
		c.opts.Token,
		func(_ gateway.Gateway, eventType gateway.EventType, _ int, event gateway.EventData) {
			if eventType != gateway.EventTypeInteractionCreate || onEvent == nil {
				return
			}
			_ = event
			// Feature implementation translates gateway.EventInteractionCreate into
			// Interaction (recording ReceivedAt) and dispatches outside the read loop.
		},
		gateway.WithIntents(gateway.IntentGuilds),
		gateway.WithLogger(sdkLog),
		gateway.WithIdentifyRateLimiter(c.limiter),
		gateway.WithCloseHandler(func(_ gateway.Gateway, err error, reconnect bool) {
			if reconnect {
				return
			}
			if code, fatal := IsFatalGatewayClose(err); fatal && onFatalClose != nil {
				onFatalClose(&Error{Op: "gateway_close", Kind: ErrorKindPrecondition, CloseCode: code})
			}
		}),
	)

	c.gwMu.Lock()
	c.gw = gw
	c.gwMu.Unlock()

	if err := gw.Open(ctx); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if code, fatal := IsFatalGatewayClose(err); fatal {
			fatalErr := &Error{Op: "gateway_open", Kind: ErrorKindPrecondition, CloseCode: code}
			if onFatalClose != nil {
				onFatalClose(fatalErr)
			}
			return fatalErr
		}
		return &Error{Op: "gateway_open", Kind: ErrorKindTransient}
	}
	return nil
}

// StopIdentify immediately unblocks any pending IdentifyRateLimiter.Wait call.
func (c *Client) StopIdentify(ctx context.Context) {
	c.limiter.Close(ctx)
}

// CloseGateway stops the Identify limiter and closes the Gateway with a hard
// upper bound so an active WebSocket dial cannot stall the 27s shutdown budget.
func (c *Client) CloseGateway(ctx context.Context) {
	c.limiter.Close(ctx)

	c.gwMu.Lock()
	gw := c.gw
	c.gwMu.Unlock()
	if gw == nil {
		return
	}

	closeCtx, cancel := context.WithTimeout(ctx, c.opts.GatewayCloseTimeout)
	defer cancel()

	done := make(chan struct{})
	go func() {
		defer close(done)
		gw.Close(closeCtx)
	}()

	select {
	case <-done:
	case <-closeCtx.Done():
	}
}

// SendChannelMessage posts a message to the configured channel with explicit
// AllowedMentions and optional enforce_nonce deduplication.
func (c *Client) SendChannelMessage(ctx context.Context, msg Message) (string, error) {
	am, err := buildAllowedMentions(msg.Mentions, c.rosterAllowlist)
	if err != nil {
		return "", &Error{Op: "send_channel_message", Kind: ErrorKindPermanent}
	}
	create := disgodiscord.MessageCreate{
		Content:         msg.Content,
		AllowedMentions: &am,
		Nonce:           msg.Nonce,
		EnforceNonce:    msg.Nonce != "",
	}
	sent, err := c.normalRest.CreateMessage(c.channelID, create, rest.WithCtx(ctx))
	if err != nil {
		return "", classifyRESTError("send_channel_message", err)
	}
	return sent.ID.String(), nil
}

// EditChannelMessage updates an existing channel message with explicit AllowedMentions.
func (c *Client) EditChannelMessage(ctx context.Context, messageID string, msg Message) error {
	id, err := snowflake.Parse(messageID)
	if err != nil {
		return &Error{Op: "edit_channel_message", Kind: ErrorKindPermanent}
	}
	am, err := buildAllowedMentions(msg.Mentions, c.rosterAllowlist)
	if err != nil {
		return &Error{Op: "edit_channel_message", Kind: ErrorKindPermanent}
	}
	content := msg.Content
	update := disgodiscord.MessageUpdate{
		Content:         &content,
		AllowedMentions: &am,
	}
	if _, err := c.normalRest.UpdateMessage(c.channelID, id, update, rest.WithCtx(ctx)); err != nil {
		return classifyRESTError("edit_channel_message", err)
	}
	return nil
}

// DeferUpdate acknowledges a button interaction on the dedicated ack REST client.
func (c *Client) DeferUpdate(_ context.Context, in Interaction) error {
	if c.ackRest == nil || in.token == "" {
		return errors.New("interaction ack missing client or token")
	}
	return ErrNotImplemented
}

// DeferReplyEphemeral acknowledges a slash command with an ephemeral deferred reply.
func (c *Client) DeferReplyEphemeral(_ context.Context, _ Interaction) error {
	return ErrNotImplemented
}

// ReplyEphemeral immediately replies ephemerally to a slash command (e.g., when not ready).
func (c *Client) ReplyEphemeral(_ context.Context, _ Interaction, _ Message) error {
	return ErrNotImplemented
}

// EditReply edits a deferred interaction reply with explicit AllowedMentions.
func (c *Client) EditReply(_ context.Context, _ Interaction, _ Message) error {
	return ErrNotImplemented
}

// FollowupEphemeral sends an ephemeral follow-up with explicit AllowedMentions.
func (c *Client) FollowupEphemeral(_ context.Context, _ Interaction, _ Message) error {
	return ErrNotImplemented
}
