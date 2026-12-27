package worker

import (
	"context"
	"errors"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/horizoonn/relay/content/internal/usecase"
	"github.com/horizoonn/relay/content/internal/usecase/outbox"
	"github.com/horizoonn/relay/content/internal/usecase/republish"
)

type failingRepublish struct{ republish.Repository }

func (failingRepublish) ListDueRepublish(
	context.Context,
	time.Time,
	int,
) ([]republish.Target, error) {
	return nil, errors.New("republish unavailable")
}

type observingOutbox struct {
	outbox.Repository
	called bool
}

func (s *observingOutbox) ListPendingOutbox(
	context.Context,
	time.Time,
	int,
) ([]usecase.OutboxEvent, error) {
	s.called = true
	return nil, context.Canceled
}

func TestRepublishFailureStillProcessesOutbox(t *testing.T) {
	t.Parallel()
	store := &observingOutbox{}
	w := NewOutbox(nil, outbox.NewService(store, nil), republish.NewService(failingRepublish{}, nil), zap.NewNop())
	if err := w.publish(t.Context()); !errors.Is(err, context.Canceled) || !store.called {
		t.Fatalf("publish = %v, outbox reached = %v", err, store.called)
	}
}
