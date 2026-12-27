//go:build integration

package integration

import (
	"context"
	"encoding/json/v2"
	"errors"
	"testing"
	"time"
	"uuid"

	events "github.com/horizoonn/relay/shared/pkg/events/content/v1"

	contentpg "github.com/horizoonn/relay/content/internal/repository/postgres"
	"github.com/horizoonn/relay/content/internal/usecase"
	"github.com/horizoonn/relay/content/internal/usecase/outbox"
)

type brokerRecorder struct {
	messages []outbox.Message
	err      error
}

func (b *brokerRecorder) Publish(_ context.Context, m outbox.Message) error {
	b.messages = append(b.messages, m)
	return b.err
}

func TestOutboxPublisherQuarantineRetryAndRepair(t *testing.T) {
	f, ctx := newProcessingRepositoryFixture(t)
	e := events.ProcessingRequested{
		EventID:       uuid.New(),
		EventType:     events.ProcessingRequestedType,
		SchemaVersion: 1,
		OccurredAt:    time.Now().UTC(),
		ItemID:        f.item.ID(),
		ItemVersion:   1,
		CorrelationID: "publisher",
		RunID:         uuid.New(),
		Generation:    1,
		Operation:     "extract_web",
	}
	data, marshalErr := json.Marshal(e)
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	row := usecase.OutboxEvent{
		EventID:      e.EventID,
		EventType:    e.EventType,
		AggregateID:  e.ItemID,
		EventVersion: 1,
		Payload:      data,
		CreatedAt:    e.OccurredAt,
	}
	if err := f.repo.AppendOutbox(ctx, row); err != nil {
		t.Fatal(err)
	}
	poison := row
	poison.EventID = uuid.New()
	poison.EventVersion = 2
	if err := f.repo.AppendOutbox(ctx, poison); err != nil {
		t.Fatal(err)
	}
	broker := &brokerRecorder{err: errors.New("broker unavailable")}
	service := outbox.NewService(f.repo, broker)
	if err := service.PublishBatch(ctx); err != nil {
		t.Fatal(err)
	}
	var published, quarantined bool
	var attempts int
	if err := f.pool.QueryRow(
		ctx,
		`SELECT published_at IS NOT NULL,attempts FROM content.outbox WHERE event_id=$1`,
		row.EventID,
	).Scan(&published, &attempts); err != nil ||
		published ||
		attempts != 1 {
		t.Fatal("network failure lost event", err)
	}
	if err := f.pool.QueryRow(
		ctx,
		`SELECT quarantined_at IS NOT NULL,published_at IS NOT NULL FROM content.outbox WHERE event_id=$1`,
		poison.EventID,
	).Scan(&quarantined, &published); err != nil ||
		!quarantined ||
		published {
		t.Fatal("poison marked delivered", err)
	}
	e.EventID = poison.EventID
	e.ItemVersion = 2
	repaired, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(
		ctx,
		`UPDATE content.outbox SET payload=$2,quarantined_at=NULL,quarantine_reason=NULL,next_attempt_at=now() WHERE event_id=$1`,
		poison.EventID,
		repaired,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE content.outbox SET next_attempt_at=now() WHERE event_id=$1`, row.EventID); err != nil {
		t.Fatal(err)
	}
	broker.err = nil
	if err := service.PublishBatch(ctx); err != nil {
		t.Fatal(err)
	}
	var pending int
	if err := f.pool.QueryRow(
		ctx,
		`SELECT count(*) FROM content.outbox WHERE aggregate_id=$1 AND published_at IS NULL`,
		f.item.ID(),
	).Scan(&pending); err != nil ||
		pending != 0 {
		t.Fatal("repair/retry remained unpublished", pending, err)
	}
}

func TestOutboxSingleLeaderAndConnectionLoss(t *testing.T) {
	pool, ctx := testPool(t)
	leader := contentpg.NewOutboxLeader(pool)
	leaderCtx, stopLeader := context.WithCancel(ctx)
	defer stopLeader()
	held := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := leader.WithOutboxLeadership(
			leaderCtx,
			func(ctx context.Context) error { close(held); <-ctx.Done(); return ctx.Err() },
		)
		done <- err
	}()
	select {
	case <-held:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	secondEntered := false
	acquired, err := leader.WithOutboxLeadership(ctx, func(context.Context) error { secondEntered = true; return nil })
	if err != nil || acquired || secondEntered {
		t.Fatal("two active publishers", acquired, err)
	}
	stopLeader()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	transferCtx, cancelTransfer := context.WithTimeout(ctx, 2*time.Second)
	defer cancelTransfer()
	retry := time.NewTicker(10 * time.Millisecond)
	defer retry.Stop()
	for {
		acquired, err = leader.WithOutboxLeadership(transferCtx, func(context.Context) error { return nil })
		if err != nil {
			t.Fatal("acquire leadership after cancellation:", err)
		}
		if acquired {
			break
		}
		select {
		case <-retry.C:
		case <-transferCtx.Done():
			t.Fatal("leadership did not transfer:", transferCtx.Err())
		}
	}
	lost := make(chan struct{})
	lostDone := make(chan error, 1)
	go func() {
		_, err := leader.WithOutboxLeadership(
			ctx,
			func(ctx context.Context) error { close(lost); <-ctx.Done(); return ctx.Err() },
		)
		lostDone <- err
	}()
	select {
	case <-lost:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	var pid int32
	if err := pool.QueryRow(
		ctx,
		`SELECT pid FROM pg_locks WHERE locktype='advisory' AND classid=7104 AND objid=1 AND objsubid=2 AND granted AND database=(SELECT oid FROM pg_database WHERE datname=current_database())`,
	).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `SELECT pg_terminate_backend($1)`, pid); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-lostDone:
		if err == nil {
			t.Fatal("lost connection did not cancel publisher")
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}
