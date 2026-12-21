package main

import (
	"testing"
	"time"

	"code.octet-stream.net/broadcaster/internal/protocol"
)

func TestCommandRouterStop(t *testing.T) {
	InitCommandRouter()

	conn, received := dialWebSocket(t)
	commandRouter.AddWebsocket(7, conn)

	// Stop sends a stop message to the registered radio only.
	commandRouter.Stop(7)
	select {
	case msg := <-received:
		if msg != `{"T":"stop"}` {
			t.Errorf("message = %q, want %q", msg, `{"T":"stop"}`)
		}
	case <-time.After(2 * time.Second):
		t.Error("no stop message received")
	}

	// An unknown radio ID is a no-op.
	commandRouter.Stop(99)
	select {
	case msg := <-received:
		t.Errorf("unexpected message for unknown radio: %q", msg)
	case <-time.After(200 * time.Millisecond):
		// expected: nothing sent
	}

	// After removal, the radio no longer receives stops.
	commandRouter.RemoveWebsocket(conn)
	commandRouter.Stop(7)
	select {
	case msg := <-received:
		t.Errorf("unexpected message after removal: %q", msg)
	case <-time.After(200 * time.Millisecond):
		// expected: nothing sent
	}
}

func TestCommandRouterStopMessageType(t *testing.T) {
	// The message sent must parse as a protocol StopMessage so radios
	// act on it.
	InitCommandRouter()
	conn, received := dialWebSocket(t)
	commandRouter.AddWebsocket(1, conn)
	commandRouter.Stop(1)

	select {
	case msg := <-received:
		typeName, parsed, err := protocol.ParseMessage([]byte(msg))
		if err != nil {
			t.Fatalf("stop message does not parse: %v", err)
		}
		if typeName != protocol.StopType {
			t.Errorf("type = %q, want %q", typeName, protocol.StopType)
		}
		if _, ok := parsed.(protocol.StopMessage); !ok {
			t.Errorf("parsed type = %T, want protocol.StopMessage", parsed)
		}
	case <-time.After(2 * time.Second):
		t.Error("no stop message received")
	}
}
