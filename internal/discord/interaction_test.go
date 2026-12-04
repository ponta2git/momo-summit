package discord

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/disgo/gateway"
)

func interactionPayload(interactionType int, data, extra string) []byte {
	return []byte(`{
  "id": "` + testInteractionID + `",
  "application_id": "` + testAppID + `",
  "type": ` + strconv.Itoa(interactionType) + `,
  "token": "` + testToken + `",
  "version": 1,
  "guild_id": "` + testGuildID + `",
  "channel": {"id": "` + testChannelID + `", "type": 0, "guild_id": "` + testGuildID + `"},
  "member": {"user": {"id": "` + testMemberID + `", "username": "member-a"}, "roles": [], "joined_at": "2026-01-01T00:00:00Z"},
  ` + extra + `
  "data": ` + data + `
}`)
}

func decodeInteraction(t *testing.T, payload []byte) gateway.EventInteractionCreate {
	t.Helper()
	var ev gateway.EventInteractionCreate
	if err := json.Unmarshal(payload, &ev); err != nil {
		t.Fatalf("unmarshal interaction: %v", err)
	}
	return ev
}

func TestInteractionEventHandlerConvertsCommandsAndButtons(t *testing.T) {
	t.Parallel()
	var c Client

	var got []Interaction
	handle := c.interactionEventHandler(t.Context(), func(_ context.Context, in Interaction) {
		got = append(got, in)
	})

	before := time.Now()
	handle(nil, gateway.EventTypeInteractionCreate, 1,
		decodeInteraction(t, interactionPayload(2, `{"id": "1", "name": "status", "type": 1}`, "")))
	handle(nil, gateway.EventTypeInteractionCreate, 2,
		decodeInteraction(t, interactionPayload(3, `{"component_type": 2, "custom_id": "ask:abc:t2200"}`,
			`"message": {"id": "623456789012345678", "channel_id": "`+testChannelID+`", "content": "", "author": {"id": "1", "username": "bot"}, "timestamp": "2026-01-01T00:00:00Z"},`)))
	handle(nil, gateway.EventTypeInteractionCreate, 3,
		decodeInteraction(t, interactionPayload(3, `{"component_type": 2, "custom_id": "cancel:abc:confirm"}`,
			`"message": {"id": "7", "channel_id": "`+testChannelID+`", "flags": 64, "timestamp": "2026-01-01T00:00:00Z"},`)))
	// Other events and select menus are not interactions the bot answers.
	handle(nil, gateway.EventTypeReady, 3, gateway.EventReady{})
	handle(nil, gateway.EventTypeInteractionCreate, 4,
		decodeInteraction(t, interactionPayload(3, `{"component_type": 3, "custom_id": "menu", "values": []}`,
			`"message": {"id": "623456789012345678", "channel_id": "`+testChannelID+`", "content": "", "author": {"id": "1", "username": "bot"}, "timestamp": "2026-01-01T00:00:00Z"},`)))

	if len(got) != 3 {
		t.Fatalf("handled %d interactions, want 3: %+v", len(got), got)
	}
	cmd, btn := got[0], got[1]
	if btn.MessageEphemeral || !got[2].MessageEphemeral {
		t.Fatal("public and ephemeral button origins were not preserved")
	}
	if cmd.Kind != InteractionKindCommand || cmd.CommandName != "status" || cmd.HasCommandOptions || cmd.CustomID != "" || cmd.MessageID != "" {
		t.Errorf("command interaction = %+v", cmd)
	}
	if btn.Kind != InteractionKindComponent || btn.CustomID != "ask:abc:t2200" || btn.MessageID != "623456789012345678" || btn.CommandName != "" {
		t.Errorf("button interaction = %+v", btn)
	}
	for _, in := range got {
		if in.ID != testInteractionID || in.GuildID != testGuildID || in.ChannelID != testChannelID || in.UserID != testMemberID {
			t.Errorf("interaction identity = %+v", in)
		}
		if in.ReceivedAt.Before(before) {
			t.Errorf("ReceivedAt %v precedes the event", in.ReceivedAt)
		}
		if in.token != testToken || in.interactionID.String() != testInteractionID || in.applicationID.String() != testAppID {
			t.Errorf("response credentials not kept: %+v", in)
		}
	}
}

func TestInteractionKeepsUnexpectedCommandOptionsForEntryValidation(t *testing.T) {
	t.Parallel()
	var c Client
	for name, options := range map[string]string{
		"argument":      `[{"type":3,"name":"extra","value":"x"}]`,
		"subcommand":    `[{"type":1,"name":"extra"}]`,
		"command group": `[{"type":2,"name":"group","options":[{"type":1,"name":"extra"}]}]`,
	} {
		ev := decodeInteraction(t, interactionPayload(2, `{"id":"1","name":"status","type":1,"options":`+options+`}`, ""))
		in, ok := c.toInteraction(t.Context(), ev.Interaction, time.Now())
		if !ok || in.CommandName != "status" || !in.HasCommandOptions {
			t.Errorf("%s: want status with options, got name=%q options=%t ok=%t", name, in.CommandName, in.HasCommandOptions, ok)
		}
	}
}

func TestInteractionConversionHandlesDMAndMalformedPayloads(t *testing.T) {
	t.Parallel()
	c := Client{opts: Options{Logger: slog.New(slog.DiscardHandler)}}

	// A DM interaction carries "user" instead of "member" and omits "guild_id";
	// it must still convert so entry validation rejects it with a private reply.
	dm := decodeInteraction(t, []byte(`{
  "id": "`+testInteractionID+`",
  "application_id": "`+testAppID+`",
  "type": 2,
  "token": "`+testToken+`",
  "version": 1,
  "channel": {"id": "`+testChannelID+`", "type": 1},
  "user": {"id": "`+testMemberID+`", "username": "member-a"},
  "data": {"id": "1", "name": "status", "type": 1}
}`))
	in, ok := c.toInteraction(t.Context(), dm.Interaction, time.Now())
	if !ok || in.GuildID != "" || in.UserID != testMemberID || in.CommandName != "status" {
		t.Errorf("DM interaction = (%+v, %t), want status without guild_id", in, ok)
	}

	// Missing both "member" and "user" causes the SDK accessor to panic;
	// toInteraction must drop it instead of crashing the Gateway read loop.
	malformed := decodeInteraction(t, []byte(`{
  "id": "`+testInteractionID+`",
  "application_id": "`+testAppID+`",
  "type": 2,
  "token": "`+testToken+`",
  "version": 1,
  "data": {"id": "1", "name": "status", "type": 1}
}`))
	if _, ok := c.toInteraction(t.Context(), malformed.Interaction, time.Now()); ok {
		t.Error("malformed interaction without user/member should be dropped")
	}
}

func TestInteractionLogValueHidesToken(t *testing.T) {
	t.Parallel()

	var interBuf bytes.Buffer
	interLog := slog.New(slog.NewJSONHandler(&interBuf, nil))
	in := Interaction{
		ID:          "999",
		Kind:        InteractionKindComponent,
		CommandName: "ask",
		token:       "CANARY_INTERACTION_SECRET_TOKEN",
	}
	interLog.InfoContext(t.Context(), "interaction received", slog.Any("interaction", in))
	if strings.Contains(interBuf.String(), "CANARY_INTERACTION_SECRET_TOKEN") {
		t.Errorf("Interaction.LogValue leaked token: %s", interBuf.String())
	}
}
