package discord

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/disgoorg/snowflake/v2"
)

const (
	testGuildID       = "123456789012345678"
	testChannelID     = "223456789012345678"
	testMemberID      = "323456789012345678"
	testOtherMemberID = "423456789012345678"
	testAppID         = "923456789012345678"
	testInteractionID = "823456789012345678"
	testToken         = "CANARY_INTERACTION_TOKEN"
)

type recordedRequest struct {
	method string
	path   string
	body   map[string]any
}

// fakeDiscordAPI records REST calls and answers them like Discord would.
type fakeDiscordAPI struct {
	mu       sync.Mutex
	requests []recordedRequest
	status   int
	errBody  string
}

func (f *fakeDiscordAPI) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := recordedRequest{method: r.Method, path: r.URL.Path}
	if r.Body != nil {
		raw, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &rec.body)
		}
	}
	f.mu.Lock()
	f.requests = append(f.requests, rec)
	status, errBody := f.status, f.errBody
	f.mu.Unlock()

	header := http.Header{"Content-Type": []string{"application/json"}}
	if status == http.StatusTooManyRequests {
		header.Set("Retry-After", "42")
	}
	if status != 0 {
		return &http.Response{
			StatusCode: status,
			Header:     header,
			Body:       io.NopCloser(strings.NewReader(errBody)),
			Request:    r,
		}, nil
	}
	if strings.HasSuffix(r.URL.Path, "/callback") {
		return &http.Response{
			StatusCode: http.StatusNoContent,
			Header:     header,
			Body:       http.NoBody,
			Request:    r,
		}, nil
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     header,
		Body:       io.NopCloser(strings.NewReader(`{"id":"723456789012345678","channel_id":"` + testChannelID + `","content":""}`)),
		Request:    r,
	}, nil
}

func (f *fakeDiscordAPI) only(t *testing.T) recordedRequest {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.requests) != 1 {
		t.Fatalf("requests = %d, want 1: %+v", len(f.requests), f.requests)
	}
	req := f.requests[0]
	f.requests = nil
	return req
}

func (f *fakeDiscordAPI) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

func newTestClient(t *testing.T) (*Client, *fakeDiscordAPI) {
	t.Helper()
	api := &fakeDiscordAPI{}
	c, err := newClient(Options{ //nolint:gosec // fake token sent only to the in-memory test transport
		Token:            "CANARY_BOT_TOKEN",
		GuildID:          testGuildID,
		ChannelID:        testChannelID,
		AllowedMemberIDs: []string{testMemberID, testOtherMemberID},
		AckTimeout:       2 * time.Second,
		SendTimeout:      2 * time.Second,
	}, api)
	if err != nil {
		t.Fatalf("newClient: %v", err)
	}
	return c, api
}

func TestInteractionResponsesUseExplicitAllowedMentions(t *testing.T) {
	t.Parallel()
	c, api := newTestClient(t)
	in := Interaction{interactionID: mustSnowflake(t, testInteractionID), applicationID: mustSnowflake(t, testAppID), token: testToken}
	callbackPath := "/api/v10/interactions/" + testInteractionID + "/" + testToken + "/callback"
	webhookPath := "/api/v10/webhooks/" + testAppID + "/" + testToken

	if err := c.DeferUpdate(t.Context(), in); err != nil {
		t.Fatalf("DeferUpdate: %v", err)
	}
	req := api.only(t)
	if req.method != http.MethodPost || req.path != callbackPath || req.body["type"] != float64(6) || req.body["data"] != nil {
		t.Errorf("DeferUpdate request = %+v", req)
	}

	if err := c.DeferReplyEphemeral(t.Context(), in); err != nil {
		t.Fatalf("DeferReplyEphemeral: %v", err)
	}
	req = api.only(t)
	data := objectField(t, req.body, "data")
	if req.path != callbackPath || req.body["type"] != float64(5) || data["flags"] != float64(64) {
		t.Errorf("DeferReplyEphemeral request = %+v", req)
	}
	assertNoMentions(t, data)

	msg := Message{Content: "hello <@" + testMemberID + "> @everyone", Mentions: MentionNone()}
	if err := c.ReplyEphemeral(t.Context(), in, msg); err != nil {
		t.Fatalf("ReplyEphemeral: %v", err)
	}
	req = api.only(t)
	data = objectField(t, req.body, "data")
	if req.path != callbackPath || req.body["type"] != float64(4) || data["flags"] != float64(64) || data["content"] != msg.Content {
		t.Errorf("ReplyEphemeral request = %+v", req)
	}
	assertNoMentions(t, data)

	if err := c.EditReply(t.Context(), in, msg); err != nil {
		t.Fatalf("EditReply: %v", err)
	}
	req = api.only(t)
	if req.method != http.MethodPatch || req.path != webhookPath+"/messages/@original" || req.body["content"] != msg.Content {
		t.Errorf("EditReply request = %+v", req)
	}
	assertNoMentions(t, req.body)

	if err := c.FollowupEphemeral(t.Context(), in, msg); err != nil {
		t.Fatalf("FollowupEphemeral: %v", err)
	}
	req = api.only(t)
	if req.method != http.MethodPost || req.path != webhookPath || req.body["flags"] != float64(64) || req.body["content"] != msg.Content {
		t.Errorf("FollowupEphemeral request = %+v", req)
	}
	assertNoMentions(t, req.body)

	// A mention outside the roster is refused before any request is made.
	bad := Message{Content: "x", Mentions: MentionUsers("999999999999999999")}
	for name, call := range map[string]func() error{
		"ReplyEphemeral":    func() error { return c.ReplyEphemeral(t.Context(), in, bad) },
		"EditReply":         func() error { return c.EditReply(t.Context(), in, bad) },
		"FollowupEphemeral": func() error { return c.FollowupEphemeral(t.Context(), in, bad) },
	} {
		if err := call(); !isKind(err, ErrorKindPermanent) {
			t.Errorf("%s with a non-roster mention = %v, want permanent error", name, err)
		}
	}
	// Interactions not received from the Gateway carry no credentials.
	if err := c.DeferUpdate(t.Context(), Interaction{ID: testInteractionID}); !isKind(err, ErrorKindPermanent) {
		t.Errorf("DeferUpdate without token = %v, want permanent error", err)
	}
	if n := api.count(); n != 0 {
		t.Errorf("refused calls reached the API %d times", n)
	}
}

func TestChannelMessagesCarryButtonsAndRosterMentions(t *testing.T) {
	t.Parallel()
	c, api := newTestClient(t)
	buttons := []Button{
		{CustomID: "ask:s:t2200", Label: "22:00", Style: ButtonStyleSecondary},
		{CustomID: "ask:s:t2230", Label: "22:30", Style: ButtonStyleSecondary},
		{CustomID: "ask:s:t2300", Label: "23:00", Style: ButtonStyleSecondary},
		{CustomID: "ask:s:t2330", Label: "23:30", Style: ButtonStyleSecondary},
		{CustomID: "ask:s:absent", Label: "今回は欠席", Style: ButtonStyleDanger, Disabled: true},
	}
	msg := Message{
		Content:  "<@" + testMemberID + "> <@" + testOtherMemberID + ">",
		Mentions: MentionUsers(testMemberID, testOtherMemberID),
		Buttons:  buttons,
		Nonce:    "nonce-1",
	}

	id, err := c.SendChannelMessage(t.Context(), msg)
	if err != nil {
		t.Fatalf("SendChannelMessage: %v", err)
	}
	if id != "723456789012345678" {
		t.Errorf("message id = %q", id)
	}
	req := api.only(t)
	if req.method != http.MethodPost || req.path != "/api/v10/channels/"+testChannelID+"/messages" ||
		req.body["nonce"] != "nonce-1" || req.body["enforce_nonce"] != true {
		t.Errorf("SendChannelMessage request = %+v", req)
	}
	assertButtonRow(t, req.body, buttons)
	am := objectField(t, req.body, "allowed_mentions")
	if users, _ := am["users"].([]any); len(users) != 2 || users[0] != testMemberID || users[1] != testOtherMemberID {
		t.Errorf("allowed_mentions.users = %v", am["users"])
	}
	if parse, ok := am["parse"].([]any); !ok || len(parse) != 0 {
		t.Errorf("allowed_mentions.parse = %v, want []", am["parse"])
	}

	if err := c.EditChannelMessage(t.Context(), "723456789012345678", msg); err != nil {
		t.Fatalf("EditChannelMessage: %v", err)
	}
	req = api.only(t)
	if req.method != http.MethodPatch || req.path != "/api/v10/channels/"+testChannelID+"/messages/723456789012345678" {
		t.Errorf("EditChannelMessage request = %+v", req)
	}
	assertButtonRow(t, req.body, buttons)
	if users, _ := objectField(t, req.body, "allowed_mentions")["users"].([]any); len(users) != 2 {
		t.Errorf("edit allowed_mentions.users = %v", users)
	}

	// An edit without buttons removes them.
	if err := c.EditChannelMessage(t.Context(), "723456789012345678", Message{Content: "done"}); err != nil {
		t.Fatalf("EditChannelMessage without buttons: %v", err)
	}
	req = api.only(t)
	if components, ok := req.body["components"].([]any); !ok || len(components) != 0 {
		t.Errorf("components = %v, want []", req.body["components"])
	}
	assertNoMentions(t, req.body)
}

func TestInteractionResponseErrorsAreClassifiedWithoutToken(t *testing.T) {
	t.Parallel()
	c, api := newTestClient(t)
	in := Interaction{interactionID: mustSnowflake(t, testInteractionID), applicationID: mustSnowflake(t, testAppID), token: testToken}

	api.status, api.errBody = http.StatusNotFound, `{"code": 10062, "message": "Unknown interaction"}`
	err := c.DeferUpdate(t.Context(), in)
	dErr, ok := errors.AsType[*Error](err)
	if !ok || dErr.Kind != ErrorKindPermanent || dErr.HTTPStatus != http.StatusNotFound || dErr.DiscordCode != 10062 {
		t.Fatalf("404 = %#v, want permanent 404/10062", err)
	}
	if strings.Contains(err.Error(), testToken) {
		t.Errorf("error leaks the interaction token: %s", err)
	}

	api.status, api.errBody = http.StatusBadGateway, `{"message": "bad gateway"}`
	if err := c.FollowupEphemeral(t.Context(), in, Message{Content: "x"}); !isKind(err, ErrorKindTransient) {
		t.Errorf("502 = %v, want transient", err)
	}
}

func assertNoMentions(t *testing.T, body map[string]any) {
	t.Helper()
	am := objectField(t, body, "allowed_mentions")
	for _, key := range []string{"parse", "users", "roles"} {
		if list, ok := am[key].([]any); !ok || len(list) != 0 {
			t.Errorf("allowed_mentions.%s = %v, want []", key, am[key])
		}
	}
}

func assertButtonRow(t *testing.T, body map[string]any, want []Button) {
	t.Helper()
	rows, _ := body["components"].([]any)
	if len(rows) != 1 {
		t.Fatalf("components = %v, want one action row", body["components"])
	}
	row, _ := rows[0].(map[string]any)
	got, _ := row["components"].([]any)
	if row["type"] != float64(1) || len(got) != len(want) {
		t.Fatalf("action row = %v", row)
	}
	for i, b := range want {
		btn, _ := got[i].(map[string]any)
		disabled, _ := btn["disabled"].(bool)
		if btn["type"] != float64(2) || btn["custom_id"] != b.CustomID || btn["label"] != b.Label || disabled != b.Disabled {
			t.Errorf("button %d = %v, want %+v", i, btn, b)
		}
	}
}

func objectField(t *testing.T, body map[string]any, key string) map[string]any {
	t.Helper()
	v, ok := body[key].(map[string]any)
	if !ok {
		t.Fatalf("%s = %v, want an object in %v", key, body[key], body)
	}
	return v
}

func isKind(err error, kind ErrorKind) bool {
	dErr, ok := errors.AsType[*Error](err)
	return ok && dErr.Kind == kind
}

func mustSnowflake(t *testing.T, s string) snowflake.ID {
	t.Helper()
	id, err := snowflake.Parse(s)
	if err != nil {
		t.Fatalf("parse snowflake %q: %v", s, err)
	}
	return id
}

func TestChannelPost429IsSingleAttempt(t *testing.T) {
	t.Parallel()
	c, api := newTestClient(t)
	api.status, api.errBody = http.StatusTooManyRequests, `{"retry_after":42}`
	_, err := c.SendChannelMessage(t.Context(), Message{Content: "test"})
	rate, ok := errors.AsType[*Error](err)
	if !ok || rate.Kind != ErrorKindRateLimited || rate.RetryAfter != 42*time.Second || api.count() != 1 {
		t.Fatalf("429 = %v, requests = %d", err, api.count())
	}
}
