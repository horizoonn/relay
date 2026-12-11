//go:build component

package component

import (
	"context"
	"encoding/json/v2"
	"os"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.uber.org/zap"

	"github.com/horizoonn/relay/platform/pkg/postgres"
	events "github.com/horizoonn/relay/shared/pkg/events/content/v1"

	deliverypg "github.com/horizoonn/relay/delivery/internal/repository/postgres"
	"github.com/horizoonn/relay/delivery/internal/transport/kafka"
	"github.com/horizoonn/relay/delivery/internal/usecase/delivery"
)

type blockCommit struct {
	*delivery.Lifecycle
	item    uuid.UUID
	applied chan struct{}
	count   atomic.Int32
}

func (b *blockCommit) ApplyDeletion(
	ctx context.Context,
	id uuid.UUID,
	version int64,
	deletedAt time.Time,
) error {
	if err := b.Lifecycle.ApplyDeletion(ctx, id, version, deletedAt); err != nil {
		return err
	}
	if id == b.item && b.count.Add(1) == 1 {
		close(b.applied)
		<-ctx.Done()
		return ctx.Err()
	}
	return nil
}

func TestKafkaDeletionReplaysAfterInterruptedCommit(t *testing.T) {
	dsn, broker := os.Getenv("RELAY_DELIVERY_TEST_DATABASE_URL"), os.Getenv("RELAY_DELIVERY_TEST_KAFKA_BROKERS")
	if dsn == "" || broker == "" {
		t.Fatal("Delivery database and Kafka test addresses are required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	tx := postgres.NewTxManager(pool)
	repo := deliverypg.NewRepository(tx.Executor, 5*time.Second)
	observer := &blockCommit{
		Lifecycle: delivery.NewLifecycle(repo, nil, tx),
		item:      uuid.New(),
		applied:   make(chan struct{}),
	}
	producer, err := kgo.NewClient(kgo.SeedBrokers(broker))
	if err != nil {
		t.Fatal(err)
	}
	defer producer.Close()
	now := time.Now().UTC()
	event := events.ItemDeleted{
		EventID:           uuid.New(),
		EventType:         events.ItemDeletedType,
		SchemaVersion:     1,
		OccurredAt:        now,
		ItemID:            observer.item,
		ItemVersion:       4,
		CorrelationID:     "lifecycle-test",
		DeletedGeneration: 1,
	}
	body, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	record := &kgo.Record{
		Topic: events.LifecycleTopic,
		Key:   []byte(observer.item.String()),
		Value: body,
	}
	if err := producer.ProduceSync(ctx, record).FirstErr(); err != nil {
		t.Fatal(err)
	}

	poison := &kgo.Record{
		Topic: events.LifecycleTopic,
		Key:   record.Key,
		Value: []byte("{"),
	}
	if err := producer.ProduceSync(ctx, poison).FirstErr(); err != nil {
		t.Fatal(err)
	}
	start := func() func() {
		session, stop := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			kafka.Run(session, []string{broker}, observer, zap.NewNop())
		}()
		return func() {
			stop()
			<-done
		}
	}
	stop := start()
	select {
	case <-observer.applied:
		stop()
	case <-ctx.Done():
		stop()
		t.Fatal("deletion transaction was not applied")
	}
	stop = start()
	defer stop()
	for observer.count.Load() < 2 {
		select {
		case <-ctx.Done():
			t.Fatal("record did not replay after interrupted offset commit")
		case <-time.After(50 * time.Millisecond):
		}
	}
	for {
		var quarantined bool
		if queryErr := pool.QueryRow(
			ctx,
			"SELECT EXISTS (SELECT 1 FROM delivery.lifecycle_quarantine WHERE partition = $1 AND record_offset = $2)",
			poison.Partition,
			poison.Offset,
		).Scan(&quarantined); queryErr != nil {
			t.Fatal(queryErr)
		}
		if quarantined {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("invalid lifecycle record was not quarantined after committed replay")
		case <-time.After(50 * time.Millisecond):
		}
	}
	var count int
	if err := pool.QueryRow(
		ctx,
		"SELECT count(*) FROM delivery.item_tombstones WHERE item_id = $1 AND item_version = 4",
		observer.item,
	).Scan(&count); err != nil ||
		count != 1 {
		t.Fatalf("replayed tombstone count: %d (%v)", count, err)
	}
}
