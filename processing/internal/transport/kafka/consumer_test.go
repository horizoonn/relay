package kafka

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"

	events "github.com/horizoonn/relay/shared/pkg/events/content/v1"
)

func TestConsumerCancellationAndExplicitAcknowledgements(t *testing.T) {
	c, err := NewConsumer(t.Context(), []string{"127.0.0.1:1"}, events.ProcessingTopic, ProcessingGroup)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(t.Context())
	if c.client.OptValue(kgo.DisableAutoCommit) != true || c.client.OptValue(kgo.BlockRebalanceOnPoll) != true {
		t.Fatal("Kafka may commit before handoff or rebalance across commit")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	if _, err := c.Poll(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if _, err := NewConsumer(t.Context(), []string{"127.0.0.1:1"}, events.LifecycleTopic, ProcessingGroup); err == nil {
		t.Fatal("mixed lifecycle and request group")
	}
}
