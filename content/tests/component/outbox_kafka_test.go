//go:build component

package component

import (
	"bytes"
	"encoding/json/v2"
	"net/http"
	"os"
	"strings"
	"testing"
	"uuid"

	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/horizoonn/relay/platform/pkg/postgres"
	events "github.com/horizoonn/relay/shared/pkg/events/content/v1"

	"github.com/horizoonn/relay/content/internal/client/kafka"
	"github.com/horizoonn/relay/content/internal/usecase/outbox"
)

func TestHTTPCaptureDeleteOutboxThroughKafka(t *testing.T) {
	brokers := os.Getenv("RELAY_CONTENT_TEST_KAFKA_BROKERS")
	if brokers == "" {
		t.Fatal("RELAY_CONTENT_TEST_KAFKA_BROKERS must point to isolated Kafka; task test:db provides it")
	}
	f := newFixture(t)
	publisher, err := kafka.NewPublisher(strings.Split(brokers, ","))
	if err != nil {
		t.Fatal(err)
	}
	defer publisher.Close()
	tx := postgres.NewTxManager(f.pool)
	service := outbox.NewService(newTestRepository(tx.Executor), publisher)
	request := `{"source_type":"url","url":"https://example.com/` + uuid.New().String() + `?private=source-value"}`
	status, _, body := f.call(t, f.server, http.MethodPost, "/api/v1/items", request, "application/json", "kafka-capture")
	if status != http.StatusCreated {
		t.Fatal("capture failed", status)
	}
	var captured struct {
		ItemID uuid.UUID `json:"item_id"`
	}
	if decodeErr := json.Unmarshal(body, &captured); decodeErr != nil {
		t.Fatal(decodeErr)
	}
	status, _, _ = f.call(t, f.server, http.MethodDelete, "/api/v1/items/"+captured.ItemID.String(), "", "", "")
	if status != http.StatusNoContent {
		t.Fatal("delete failed", status)
	}
	if publishErr := service.PublishBatch(f.ctx); publishErr != nil {
		t.Fatal(publishErr)
	}
	var published int
	if scanErr := f.pool.QueryRow(
		f.ctx,
		`SELECT count(*) FROM content.outbox WHERE aggregate_id=$1 AND published_at IS NOT NULL AND quarantined_at IS NULL`,
		captured.ItemID,
	).Scan(&published); scanErr != nil ||
		published != 2 {
		t.Fatal("broker acknowledgements not persisted", published, scanErr)
	}
	consumer, err := kgo.NewClient(
		kgo.SeedBrokers(strings.Split(brokers, ",")...),
		kgo.ConsumerGroup("content-component-"+uuid.New().String()),
		kgo.ConsumeTopics(events.ProcessingTopic, events.LifecycleTopic),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
		kgo.DisableAutoCommit(),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer consumer.Close()
	requested, deleted := false, false
	for !requested || !deleted {
		fetches := consumer.PollRecords(f.ctx, 100)
		if errs := fetches.Errors(); len(errs) > 0 {
			t.Fatal("Kafka test poll failed")
		}
		if err := f.ctx.Err(); err != nil {
			t.Fatal("expected broker records not observed")
		}
		for _, record := range fetches.Records() {
			if string(record.Key) != captured.ItemID.String() {
				continue
			}
			if bytes.Contains(record.Value, []byte("source-value")) {
				t.Fatal("Source leaked into Kafka")
			}
			switch record.Topic {
			case events.ProcessingTopic:
				event, decodeErr := events.DecodeProcessingRequested(record.Value)
				if decodeErr != nil || event.ItemID != captured.ItemID || event.Generation != 1 {
					t.Fatal("invalid request event", decodeErr)
				}
				requested = true
			case events.LifecycleTopic:
				event, decodeErr := events.DecodeItemDeleted(record.Value)
				if decodeErr != nil || event.ItemID != captured.ItemID || event.DeletedGeneration != 2 {
					t.Fatal("invalid deletion event", decodeErr)
				}
				deleted = true
			default:
				t.Fatal("unexpected event topic")
			}
		}
	}
}
