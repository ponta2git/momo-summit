package discord

import (
	"context"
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
	return newClient(opts, "")
}

// newClient lets tests point both REST clients at a local server; an empty
// apiURL keeps disgo's default Discord API URL.
func newClient(opts Options, apiURL string) (*Client, error) {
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
		clientOpts := []rest.ClientConfigOpt{
			rest.WithHTTPClient(httpClient),
			rest.WithLogger(sdkLog),
			rest.WithRateLimiterConfigOpts(
				rest.WithMaxRetries(0),
				rest.WithRateLimiterLogger(sdkLog),
			),
		}
		if apiURL != "" {
			clientOpts = append(clientOpts, rest.WithURL(apiURL))
		}
		return rest.New(rest.NewClient(opts.Token, clientOpts...), rest.WithDefaultAllowedMentions(deny))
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

// OpenGateway opens the disgo Gateway once with IntentGuilds only, passes each
// slash command and button interaction to onEvent, and reports fatal close
// codes via onFatalClose (including errors returned directly by Open).
func (c *Client) OpenGateway(ctx context.Context, onEvent EventHandler, onFatalClose func(error)) error {
	sdkLog := NewSDKLogger(c.opts.Logger)

	gw := gateway.New(
		c.opts.Token,
		c.interactionEventHandler(ctx, onEvent),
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
// AllowedMentions, its buttons, and optional enforce_nonce deduplication.
func (c *Client) SendChannelMessage(ctx context.Context, msg Message) (string, error) {
	const op = "send_channel_message"
	if msg.Ephemeral {
		return "", &Error{Op: op, Kind: ErrorKindPermanent}
	}
	create, err := c.messageCreate(op, msg)
	if err != nil {
		return "", err
	}
	create.Nonce = msg.Nonce
	create.EnforceNonce = msg.Nonce != ""
	sent, err := c.normalRest.CreateMessage(c.channelID, create, rest.WithCtx(ctx))
	if err != nil {
		return "", classifyRESTError(op, err)
	}
	return sent.ID.String(), nil
}

// EditChannelMessage replaces the content and buttons of an existing channel
// message with explicit AllowedMentions. A message without buttons clears them.
func (c *Client) EditChannelMessage(ctx context.Context, messageID string, msg Message) error {
	const op = "edit_channel_message"
	if msg.Ephemeral {
		return &Error{Op: op, Kind: ErrorKindPermanent}
	}
	id, err := snowflake.Parse(messageID)
	if err != nil {
		return &Error{Op: op, Kind: ErrorKindPermanent}
	}
	update, err := c.messageUpdate(op, msg)
	if err != nil {
		return err
	}
	_, err = c.normalRest.UpdateMessage(c.channelID, id, update, rest.WithCtx(ctx))
	return classifyRESTError(op, err)
}

// messageCreate builds the fields shared by channel and interaction messages.
func (c *Client) messageCreate(op string, msg Message) (disgodiscord.MessageCreate, error) {
	am, err := buildAllowedMentions(msg.Mentions, c.rosterAllowlist)
	if err != nil {
		return disgodiscord.MessageCreate{}, &Error{Op: op, Kind: ErrorKindPermanent}
	}
	components, err := buildComponents(msg.Buttons)
	if err != nil {
		return disgodiscord.MessageCreate{}, &Error{Op: op, Kind: ErrorKindPermanent}
	}
	return disgodiscord.MessageCreate{
		Content:         msg.Content,
		Components:      components,
		AllowedMentions: &am,
	}, nil
}

func (c *Client) messageUpdate(op string, msg Message) (disgodiscord.MessageUpdate, error) {
	body, err := c.messageCreate(op, msg)
	if err != nil {
		return disgodiscord.MessageUpdate{}, err
	}
	// PATCH must also send empty content or components to clear their old values.
	return disgodiscord.MessageUpdate{
		Content:         &body.Content,
		Components:      &body.Components,
		AllowedMentions: body.AllowedMentions,
	}, nil
}
