package kafka

import (
	"context"
	"time"
	"uuid"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.uber.org/zap"

	"github.com/horizoonn/relay/platform/pkg/logger"
	events "github.com/horizoonn/relay/shared/pkg/events/content/v1"
)

const (
	LifecycleGroup = "delivery-lifecycle-v1"

	consumerRetryDelay       = time.Second
	consumerLeaveTimeout     = time.Second
	consumerHandleTimeout    = 5 * time.Second
	consumerCommitTimeout    = 5 * time.Second
	consumerFetchMaxBytes    = 1 << 20
	consumerBrokerMaxRead    = 2 << 20
	consumerPollRecordsLimit = 1
)

type Lifecycle interface {
	ApplyDeletion(ctx context.Context, itemID uuid.UUID, version int64, deletedAt time.Time) error
	Quarantine(ctx context.Context, partition int32, offset int64) error
}

func Run(ctx context.Context, brokers []string, lifecycle Lifecycle, log *zap.Logger) {
	handler := NewHandler(lifecycle, log)
	for ctx.Err() == nil {
		err := consume(ctx, brokers, handler)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			log.Warn("delivery lifecycle subscription interrupted", logger.ErrorFields(err)...)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(consumerRetryDelay):
		}
	}
}

func consume(ctx context.Context, brokers []string, handler *Handler) error {
	clientCtx, stop := context.WithCancel(context.WithoutCancel(ctx))
	defer stop()

	client, err := kgo.NewClient(
		kgo.WithContext(clientCtx),
		kgo.SeedBrokers(brokers...),
		kgo.ClientID(LifecycleGroup),
		kgo.ConsumerGroup(LifecycleGroup),
		kgo.ConsumeTopics(events.LifecycleTopic),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
		kgo.DisableAutoCommit(),
		kgo.BlockRebalanceOnPoll(),
		kgo.FetchMaxBytes(consumerFetchMaxBytes),
		kgo.FetchMaxPartitionBytes(consumerFetchMaxBytes),
		kgo.BrokerMaxReadBytes(consumerBrokerMaxRead),
	)
	if err != nil {
		return err
	}
	defer func() {
		client.AllowRebalance()
		leaveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), consumerLeaveTimeout)
		_ = client.LeaveGroupContext(leaveCtx)
		cancel()
		stop()
		client.Close()
	}()

	for ctx.Err() == nil {
		fetches := client.PollRecords(ctx, consumerPollRecordsLimit)
		if err := ctx.Err(); err != nil {
			return err
		}
		if fetchErrors := fetches.Errors(); len(fetchErrors) != 0 {
			client.AllowRebalance()
			return fetchErrors[0].Err
		}
		iter := fetches.RecordIter()
		if iter.Done() {
			client.AllowRebalance()
			continue
		}

		record := iter.Next()
		opCtx, cancel := context.WithTimeout(ctx, consumerHandleTimeout)
		processErr := handler.Handle(opCtx, record)
		cancel()
		if processErr != nil {
			// Rejoin at the committed offset. Polling ahead could skip the failed record.
			return processErr
		}

		commitCtx, cancel := context.WithTimeout(ctx, consumerCommitTimeout)
		commitErr := client.CommitRecords(commitCtx, record)
		cancel()
		client.AllowRebalance()
		if commitErr != nil {
			return commitErr
		}
	}
	return ctx.Err()
}
