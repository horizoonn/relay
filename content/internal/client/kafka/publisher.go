package kafka

import (
	"context"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/horizoonn/relay/content/internal/usecase/outbox"
)

const (
	producerClientID              = "content-outbox"
	producerMaxInflightPerBroker  = 1
	producerRecordDeliveryTimeout = 5 * time.Second
	producerRequestTimeout        = 2 * time.Second
	producerRequestOverhead       = time.Second
	producerDialTimeout           = time.Second
	producerBatchMaxBytes         = 64 << 10
	producerMaxBufferedRecords    = 1
	publishTimeout                = 5 * time.Second
)

var _ outbox.Publisher = (*Publisher)(nil)

type Publisher struct {
	client *kgo.Client
}

func NewPublisher(brokers []string) (*Publisher, error) {
	client, err := kgo.NewClient(
		kgo.SeedBrokers(brokers...),
		kgo.ClientID(producerClientID),
		kgo.DisableIdempotentWrite(),
		kgo.MaxProduceRequestsInflightPerBroker(producerMaxInflightPerBroker),
		kgo.RequiredAcks(kgo.AllISRAcks()),
		kgo.RecordDeliveryTimeout(producerRecordDeliveryTimeout),
		kgo.ProduceRequestTimeout(producerRequestTimeout),
		kgo.RequestTimeoutOverhead(producerRequestOverhead),
		kgo.DialTimeout(producerDialTimeout),
		kgo.ProducerBatchMaxBytes(producerBatchMaxBytes),
		kgo.MaxBufferedRecords(producerMaxBufferedRecords),
	)
	if err != nil {
		return nil, err
	}
	return &Publisher{client: client}, nil
}

func (p *Publisher) Publish(ctx context.Context, message outbox.Message) error {
	ctx, cancel := context.WithTimeout(ctx, publishTimeout)
	defer cancel()
	record := &kgo.Record{
		Topic: message.Topic,
		Key:   []byte(message.Key),
		Value: message.Value,
	}
	return p.client.ProduceSync(ctx, record).FirstErr()
}

func (p *Publisher) Close() {
	p.client.Close()
}
