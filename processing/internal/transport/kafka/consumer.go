package kafka

import (
	"context"
	"errors"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"

	events "github.com/horizoonn/relay/shared/pkg/events/content/v1"

	"github.com/horizoonn/relay/processing/internal/worker"
)

const (
	ProcessingGroup = "processing-v1"
	LifecycleGroup  = "processing-lifecycle-v1"

	consumerRebalanceTimeout   = time.Minute
	consumerLeaveTimeout       = time.Second
	consumerFetchMaxBytes      = 1 << 20
	consumerBrokerMaxRead      = 2 << 20
	consumerMaxConcurrentFetch = 1
	consumerPollRecordsLimit   = 1
)

var _ worker.Consumer = (*Consumer)(nil)

type Consumer struct {
	client *kgo.Client
	cancel context.CancelFunc
}

func NewConsumer(ctx context.Context, brokers []string, topic, group string) (*Consumer, error) {
	if (topic != events.ProcessingTopic || group != ProcessingGroup) &&
		(topic != events.LifecycleTopic || group != LifecycleGroup) {
		return nil, errors.New("unsupported Processing consumer subscription")
	}
	clientCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	client, err := kgo.NewClient(
		kgo.WithContext(clientCtx),
		kgo.SeedBrokers(brokers...),
		kgo.ClientID(group),
		kgo.ConsumerGroup(group),
		kgo.ConsumeTopics(topic),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
		kgo.DisableAutoCommit(),
		kgo.BlockRebalanceOnPoll(),
		kgo.RebalanceTimeout(consumerRebalanceTimeout),
		kgo.FetchMaxBytes(consumerFetchMaxBytes),
		kgo.FetchMaxPartitionBytes(consumerFetchMaxBytes),
		kgo.MaxConcurrentFetches(consumerMaxConcurrentFetch),
		kgo.BrokerMaxReadBytes(consumerBrokerMaxRead),
	)
	if err != nil {
		cancel()
		return nil, err
	}
	return &Consumer{
		client: client,
		cancel: cancel,
	}, nil
}

func (c *Consumer) Poll(ctx context.Context) (worker.Record, error) {
	for {
		fetches := c.client.PollRecords(ctx, consumerPollRecordsLimit)
		if err := ctx.Err(); err != nil {
			return worker.Record{}, err
		}
		if errs := fetches.Errors(); len(errs) > 0 {
			return worker.Record{}, errs[0].Err
		}
		records := fetches.Records()
		if len(records) == 0 {
			c.client.AllowRebalance()
			continue
		}
		if len(records) != 1 {
			return worker.Record{}, errors.New("expected one Kafka record")
		}
		r := records[0]
		return worker.Record{
			Topic:       r.Topic,
			Partition:   r.Partition,
			Offset:      r.Offset,
			LeaderEpoch: r.LeaderEpoch,
			Key:         r.Key,
			Value:       r.Value,
		}, nil
	}
}

func (c *Consumer) Commit(ctx context.Context, r worker.Record) error {
	err := c.client.CommitRecords(ctx, &kgo.Record{
		Topic:       r.Topic,
		Partition:   r.Partition,
		Offset:      r.Offset,
		LeaderEpoch: r.LeaderEpoch,
	})
	c.client.AllowRebalance()
	return err
}

func (c *Consumer) Close(ctx context.Context) {
	c.client.AllowRebalance()
	leaveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), consumerLeaveTimeout)
	_ = c.client.LeaveGroupContext(leaveCtx)
	cancel()
	// LeaveGroupContext can return before a rebalance finishes. Interrupt the
	// client network loops as well, then join them through the required Close.
	c.cancel()
	c.client.Close()
}
