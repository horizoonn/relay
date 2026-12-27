package worker

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/horizoonn/relay/processing/internal/domain"
)

type fakeConsumer struct {
	records   []Record
	committed []int64
	closed    bool
	commitErr error
}

func (c *fakeConsumer) Poll(context.Context) (Record, error) {
	if len(c.records) == 0 {
		return Record{}, errors.New("end session")
	}
	r := c.records[0]
	c.records = c.records[1:]
	return r, nil
}

func (c *fakeConsumer) Commit(_ context.Context, r Record) error {
	if c.commitErr != nil {
		return c.commitErr
	}
	c.committed = append(c.committed, r.Offset)
	return nil
}
func (c *fakeConsumer) Close(context.Context) { c.closed = true }

type handleFunc func(context.Context, Record) error

func (f handleFunc) Handle(ctx context.Context, r Record) error { return f(ctx, r) }

func TestConsumerOnlyCommitsContiguousSavedPrefix(t *testing.T) {
	t.Parallel()
	for _, failure := range []error{domain.ErrBacklogFull, errors.New("commit database")} {
		c := &fakeConsumer{records: []Record{{Offset: 10}, {Offset: 11}, {Offset: 12}}}
		saved := []int64{}
		w := NewIngestion("test", func() (Consumer, error) { return c, nil }, handleFunc(func(_ context.Context, r Record) error {
			if r.Offset == 11 {
				return failure
			}
			saved = append(saved, r.Offset)
			return nil
		}), nil, zap.NewNop())
		progressed, err := w.consume(t.Context())
		if !progressed ||
			!errors.Is(err, failure) ||
			!reflect.DeepEqual(c.committed, []int64{10}) ||
			!reflect.DeepEqual(saved, []int64{10}) ||
			!c.closed ||
			len(c.records) != 1 {
			t.Fatalf("crossed failed offset: commits=%v saved=%v err=%v", c.committed, saved, err)
		}
	}
}

func TestFailedOffsetCommitClosesSessionBeforeNextPoll(t *testing.T) {
	t.Parallel()
	failure := errors.New("lost commit acknowledgement")
	c := &fakeConsumer{
		records:   []Record{{Offset: 4}, {Offset: 5}},
		commitErr: failure,
	}
	saved := 0
	w := NewIngestion(
		"test",
		func() (Consumer, error) { return c, nil },
		handleFunc(func(context.Context, Record) error {
			saved++
			return nil
		}),
		nil,
		zap.NewNop(),
	)
	if progressed, err := w.consume(t.Context()); progressed || !errors.Is(err, failure) {
		t.Fatal(err)
	}
	if saved != 1 || len(c.records) != 1 || !c.closed {
		t.Fatal("continued after ambiguous commit")
	}
}

func TestLifecycleProgressesWhileRequestBacklogIsFull(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	requestBlocked := make(chan struct{})
	request := NewIngestion(
		"processing-v1",
		func() (Consumer, error) { return &fakeConsumer{records: []Record{{Offset: 1}}}, nil },
		handleFunc(func(context.Context, Record) error {
			select {
			case <-requestBlocked:
			default:
				close(requestBlocked)
			}
			return domain.ErrBacklogFull
		}),
		nil,
		zap.NewNop(),
	)
	lifecycle := NewIngestion(
		"processing-lifecycle-v1",
		func() (Consumer, error) { return &fakeConsumer{records: []Record{{Offset: 2}}}, nil },
		handleFunc(func(context.Context, Record) error {
			cancel()
			return nil
		}),
		nil,
		zap.NewNop(),
	)
	requestDone := make(chan struct{})
	lifecycleDone := make(chan struct{})
	go func() { defer close(requestDone); request.Run(ctx) }()
	select {
	case <-requestBlocked:
	case <-ctx.Done():
		t.Fatal("request group did not hit backpressure")
	}
	go func() { defer close(lifecycleDone); lifecycle.Run(ctx) }()
	select {
	case <-lifecycleDone:
	case <-time.After(3 * time.Second):
		t.Fatal("deletion was blocked by full backlog")
	}
	<-requestDone
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatal("lifecycle did not process deletion")
	}
}
