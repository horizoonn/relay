package kafka

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/horizoonn/relay/content/internal/usecase/outbox"
)

func TestPublishCancellationWithSilentBroker(t *testing.T) {
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	accepted := make(chan net.Conn, 1)
	go func() {
		conn, acceptErr := listener.Accept()
		if acceptErr == nil {
			accepted <- conn
		}
	}()
	publisher, err := NewPublisher([]string{listener.Addr().String()})
	if err != nil {
		t.Fatal(err)
	}
	defer publisher.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- publisher.Publish(ctx, outbox.Message{
			Topic: "relay.content.processing.v1",
			Key:   "item",
			Value: []byte(`{}`),
		})
	}()
	select {
	case conn := <-accepted:
		defer func() { _ = conn.Close() }()
	case <-time.After(3 * time.Second):
		t.Fatal("producer did not contact broker")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled publication: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cancelled publication still waiting for silent broker")
	}
}
