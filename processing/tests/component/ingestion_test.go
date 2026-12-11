//go:build component

package component

import (
	"context"
	"encoding/json/v2"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
	"github.com/twmb/franz-go/pkg/kversion"
	"go.uber.org/zap"

	events "github.com/horizoonn/relay/shared/pkg/events/content/v1"

	"github.com/horizoonn/relay/processing/internal/repository/postgres"
	"github.com/horizoonn/relay/processing/internal/repository/riverqueue"
	"github.com/horizoonn/relay/processing/internal/transport/kafka"
	"github.com/horizoonn/relay/processing/internal/usecase/ingestion"
	"github.com/horizoonn/relay/processing/internal/worker"
)

func TestKafkaDurableIngestion(t *testing.T) {
	dsn := os.Getenv("RELAY_PROCESSING_TEST_DATABASE_URL")
	brokers := os.Getenv("RELAY_PROCESSING_TEST_KAFKA_BROKERS")
	if dsn == "" || brokers == "" {
		t.Fatal("isolated migrated Processing DB and Kafka brokers are required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("invalid test PostgreSQL configuration")
	}
	defer pool.Close()
	if pingErr := pool.Ping(ctx); pingErr != nil {
		t.Fatal("test PostgreSQL unavailable")
	}
	queue, err := riverqueue.New(pool)
	if err != nil {
		t.Fatal(err)
	}
	repo := postgres.NewRepository(pool, queue, 5*time.Second)
	store := postgres.NewTxStore(repo, func(tx *postgres.Tx) ingestion.Transaction { return tx })
	service := ingestion.NewService(store)
	handler := kafka.NewHandler(service, nil, zap.NewNop())
	consumersCtx, stopConsumers := context.WithCancel(ctx)
	var wg sync.WaitGroup
	for _, subscription := range []struct{ topic, group string }{{
		topic: events.ProcessingTopic,
		group: kafka.ProcessingGroup,
	}, {
		topic: events.LifecycleTopic,
		group: kafka.LifecycleGroup,
	}} {
		run := worker.NewIngestion(subscription.group, func() (worker.Consumer, error) {
			return kafka.NewConsumer(consumersCtx, strings.Split(brokers, ","), subscription.topic, subscription.group)
		}, handler, nil, zap.NewNop())
		wg.Go(func() { run.Run(consumersCtx) })
	}
	defer func() { stopConsumers(); wg.Wait() }()
	versions := kversion.Stable()
	versions.SetMaxKeyVersion(9, 7)
	producer, err := kgo.NewClient(
		kgo.SeedBrokers(strings.Split(brokers, ",")...),
		kgo.MaxVersions(versions),
		kgo.DisableIdempotentWrite(),
		kgo.RecordDeliveryTimeout(5*time.Second),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer producer.Close()
	itemID, runID, eventID := uuid.New(), uuid.New(), uuid.New()
	defer func() {
		stopConsumers()
		wg.Wait()
		cleanCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer stop()
		for _, cleanup := range []struct {
			query string
			arg   any
		}{{
			query: `DELETE FROM processing.river_job WHERE args->>'run_id'=$1`,
			arg:   runID.String(),
		}, {
			query: `DELETE FROM processing.inbox WHERE item_id=$1`,
			arg:   itemID,
		}, {
			query: `DELETE FROM processing.runs WHERE item_id=$1`,
			arg:   itemID,
		}, {
			query: `DELETE FROM processing.cancellations WHERE item_id=$1`,
			arg:   itemID,
		}} {
			if _, cleanupErr := pool.Exec(cleanCtx, cleanup.query, cleanup.arg); cleanupErr != nil {
				t.Error(cleanupErr)
			}
		}
	}()
	envelope := events.Envelope{
		EventID:       eventID,
		EventType:     events.ProcessingRequestedType,
		SchemaVersion: 1,
		OccurredAt:    time.Now().UTC(),
		ItemID:        itemID,
		ItemVersion:   1,
		CorrelationID: "component",
	}
	requested := events.ProcessingRequested{
		Envelope:   envelope,
		RunID:      runID,
		Generation: 1,
		Operation:  "extract_web",
	}
	requestRecord := produceEvent(t, ctx, producer, events.ProcessingTopic, itemID, requested)
	awaitCondition(t, ctx, func() bool {
		var count int
		queryErr := pool.QueryRow(
			ctx,
			`SELECT count(*) FROM processing.runs WHERE run_id=$1 AND extract_job_id IS NOT NULL`,
			runID,
		).Scan(&count)
		return queryErr == nil && count == 1
	})
	awaitOffset(t, ctx, producer, kafka.ProcessingGroup, requestRecord)
	produceEvent(t, ctx, producer, events.ProcessingTopic, itemID, requested)
	requested.EventID = uuid.New()
	republished := produceEvent(t, ctx, producer, events.ProcessingTopic, itemID, requested)
	awaitOffset(t, ctx, producer, kafka.ProcessingGroup, republished)
	var jobs, inbox int
	err = pool.QueryRow(
		ctx,
		`SELECT (SELECT count(*) FROM processing.river_job WHERE args->>'run_id'=$1),(SELECT count(*) FROM processing.inbox WHERE item_id=$2)`,
		runID.String(),
		itemID,
	).Scan(&jobs, &inbox)
	if err != nil || jobs != 1 || inbox != 2 {
		t.Fatal("replay duplicated work", jobs, inbox, err)
	}
	deleted := events.ItemDeleted{
		Envelope:          envelope,
		DeletedGeneration: 2,
	}
	deleted.EventID = uuid.New()
	deleted.EventType = events.ItemDeletedType
	deleted.ItemVersion = 2
	deletionRecord := produceEvent(t, ctx, producer, events.LifecycleTopic, itemID, deleted)
	awaitOffset(t, ctx, producer, kafka.LifecycleGroup, deletionRecord)
	var state, jobState string
	err = pool.QueryRow(
		ctx,
		`SELECT r.state,j.state::text FROM processing.runs r JOIN processing.river_job j ON j.id=r.extract_job_id WHERE run_id=$1`,
		runID,
	).Scan(&state, &jobState)
	if err != nil || state != "cancelled" || jobState != "cancelled" {
		t.Fatal("committed deletion did not cancel durable work", state, jobState, err)
	}
}

func produceEvent(
	t *testing.T,
	ctx context.Context,
	client *kgo.Client,
	topic string,
	itemID uuid.UUID,
	event any,
) *kgo.Record {
	t.Helper()
	payload, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	record := &kgo.Record{
		Topic: topic,
		Key:   []byte(itemID.String()),
		Value: payload,
	}
	if err := client.ProduceSync(ctx, record).FirstErr(); err != nil {
		t.Fatal("Kafka test publication failed")
	}
	return record
}

func awaitOffset(
	t *testing.T,
	ctx context.Context,
	client *kgo.Client,
	group string,
	r *kgo.Record,
) {
	t.Helper()
	awaitCondition(t, ctx, func() bool {
		request := kmsg.NewPtrOffsetFetchRequest()
		request.Group = group
		request.Topics = []kmsg.OffsetFetchRequestTopic{{
			Topic:      r.Topic,
			Partitions: []int32{r.Partition},
		}}
		response, err := request.RequestWith(ctx, client)
		if err != nil || response.ErrorCode != 0 {
			return false
		}
		for _, topic := range response.Topics {
			for _, partition := range topic.Partitions {
				if partition.Partition == r.Partition && partition.ErrorCode == 0 && partition.Offset >= r.Offset+1 {
					return true
				}
			}
		}
		return false
	})
}

func awaitCondition(t *testing.T, ctx context.Context, condition func() bool) {
	t.Helper()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for !condition() {
		select {
		case <-ctx.Done():
			t.Fatal("Kafka/DB condition was not observed before deadline")
		case <-ticker.C:
		}
	}
}
