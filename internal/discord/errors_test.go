package discord

import (
	"testing"

	disgodiscord "github.com/disgoorg/disgo/discord"
	"github.com/gorilla/websocket"
)

func TestIsFatalGatewayClose(t *testing.T) {
	t.Parallel()

	if _, fatal := IsFatalGatewayClose(disgodiscord.ErrGatewayAlreadyConnected); fatal {
		t.Error("ErrGatewayAlreadyConnected must not be treated as fatal")
	}
	if code, fatal := IsFatalGatewayClose(&websocket.CloseError{Code: 4004}); !fatal || code != 4004 {
		t.Errorf("4004 expected fatal, got code=%d fatal=%v", code, fatal)
	}
	if code, fatal := IsFatalGatewayClose(&websocket.CloseError{Code: 4014}); !fatal || code != 4014 {
		t.Errorf("4014 expected fatal, got code=%d fatal=%v", code, fatal)
	}
	if _, fatal := IsFatalGatewayClose(&websocket.CloseError{Code: 4000}); fatal {
		t.Error("4000 (reconnectable) must not be fatal")
	}
}
