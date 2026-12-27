//go:build integration

package integration

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/horizoonn/relay/delivery/internal/domain"
	"github.com/horizoonn/relay/delivery/internal/usecase/delivery"
)

func TestConcurrentSendAndLifecycle(t *testing.T) {
	ctx, pool, tx, repo := fixture(t)
	owner, item := uuid.New(), uuid.New()
	svc := delivery.NewService(repo, contentStub{item: item}, tx)
	var acknowledgements []time.Duration
	svc.ObserveAcknowledgement(func(elapsed time.Duration) {
		acknowledgements = append(acknowledgements, elapsed)
	})
	pendingBefore, _, err := repo.PendingMetrics(ctx)
	if err != nil {
		t.Fatal(err)
	}
	client, err := svc.Register(ctx, owner, "Laptop")
	if err != nil {
		t.Fatal(err)
	}
	other, err := svc.Register(ctx, owner, "Phone")
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		id  uuid.UUID
		err error
	}
	results := make(chan result, 12)
	var group sync.WaitGroup
	for range cap(results) {
		group.Go(func() {
			id, _, err := svc.Send(ctx, owner, client.ID, item, "offline")
			results <- result{
				id,
				err,
			}
		})
	}
	group.Wait()
	close(results)
	var first uuid.UUID
	for res := range results {
		if res.err != nil || res.id == uuid.Nil() {
			t.Fatalf("concurrent Send: %+v", res)
		}
		if first == uuid.Nil() {
			first = res.id
		}
		if first != res.id {
			t.Fatal("retry created a distinct delivery")
		}
	}
	var count int
	if err := pool.QueryRow(
		ctx,
		"SELECT count(*) FROM delivery.deliveries WHERE owner_id = $1",
		owner,
	).Scan(&count); err != nil ||
		count != 1 {
		t.Fatalf("stored %d deliveries, error %v", count, err)
	}
	if _, _, err := svc.Send(ctx, owner, other.ID, item, "offline"); !errors.Is(err, domain.ErrKeyConflict) {
		t.Fatalf("changed parameters: %v", err)
	}
	if pending, oldest, err := repo.PendingMetrics(ctx); err != nil || pending != pendingBefore+1 || oldest.IsZero() {
		t.Fatalf("unexpected pending metrics after Send: %d, %v, %v", pending, oldest, err)
	}
	if err := svc.Ack(ctx, owner, other.ID, first); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("wrong target: %v", err)
	}
	if err := svc.Dismiss(ctx, owner, client.ID, first); !errors.Is(err, domain.ErrTransition) {
		t.Fatalf("dismiss pending: %v", err)
	}
	for _, transition := range []func(
		context.Context,
		uuid.UUID,
		uuid.UUID,
		uuid.UUID,
	) error{svc.Ack, svc.Ack, svc.Dismiss, svc.Dismiss, svc.Ack} {
		if err := transition(ctx, owner, client.ID, first); err != nil {
			t.Fatal(err)
		}
	}
	if len(acknowledgements) != 1 || acknowledgements[0] <= 0 {
		t.Fatalf("expected one observed acknowledgement, got %v", acknowledgements)
	}
	if pending, _, err := repo.PendingMetrics(ctx); err != nil || pending != pendingBefore {
		t.Fatalf("unexpected pending metrics after ACK: %d, %v", pending, err)
	}
	if err := svc.Revoke(ctx, owner, client.ID); err != nil {
		t.Fatal(err)
	}
	if replay, created, err := svc.Send(ctx, owner, client.ID, item, "offline"); err != nil || created || replay != first {
		t.Fatalf("receipt after revoke: %v %v", replay, err)
	}
}

func TestRevokeWhileSendAwaitsContent(t *testing.T) {
	ctx, pool, tx, repo := fixture(t)
	owner, item := uuid.New(), uuid.New()
	content := contentStub{
		item:    item,
		entered: make(chan struct{}),
		resume:  make(chan struct{}),
	}
	svc := delivery.NewService(repo, content, tx)
	client, err := svc.Register(ctx, owner, "Laptop")
	if err != nil {
		t.Fatal(err)
	}
	outcome := make(chan error, 1)
	go func() {
		_, _, err := svc.Send(ctx, owner, client.ID, item, "racing")
		outcome <- err
	}()
	select {
	case <-content.entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := svc.Revoke(ctx, owner, client.ID); err != nil {
		t.Fatal(err)
	}
	close(content.resume)
	if err := <-outcome; !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("send after revoke: %v", err)
	}
	var count int
	if err := pool.QueryRow(
		ctx,
		"SELECT count(*) FROM delivery.send_receipts WHERE owner_id = $1",
		owner,
	).Scan(&count); err != nil ||
		count != 0 {
		t.Fatalf("uncommitted receipt persisted, count %d, error %v", count, err)
	}
}
