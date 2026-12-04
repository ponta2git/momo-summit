package discord

import (
	"errors"
	"fmt"
	"testing"

	disgodiscord "github.com/disgoorg/disgo/discord"
	"github.com/gorilla/websocket"
)

// TestIsFatalGatewayClose proves, over every WebSocket close code from 1000
// to 4999 (bare and wrapped), that exactly the codes docs/architecture.md
// maps to exit code 5 are fatal: 4004 and 4010 to 4014. Discord marks
// these as not reconnectable.
func TestIsFatalGatewayClose(t *testing.T) {
	t.Parallel()

	fatal := map[int]bool{4004: true, 4010: true, 4011: true, 4012: true, 4013: true, 4014: true}
	for code := 1000; code < 5000; code++ {
		closeErr := &websocket.CloseError{Code: code}
		for _, err := range []error{closeErr, fmt.Errorf("gateway: %w", closeErr)} {
			gotCode, gotFatal := IsFatalGatewayClose(err)
			wantCode := 0
			if fatal[code] {
				wantCode = code
			}
			if gotCode != wantCode || gotFatal != fatal[code] {
				t.Fatalf("IsFatalGatewayClose(%v) = (%d, %t), want (%d, %t)", err, gotCode, gotFatal, wantCode, fatal[code])
			}
		}
	}

	for name, err := range map[string]error{
		"nil":                      nil,
		"not a close":              errors.New("read: connection reset"),
		"already connected (race)": disgodiscord.ErrGatewayAlreadyConnected,
	} {
		if code, fatal := IsFatalGatewayClose(err); code != 0 || fatal {
			t.Errorf("%s: IsFatalGatewayClose = (%d, %t), want not fatal", name, code, fatal)
		}
	}
}
