//go:build integration

package integration

import (
	"errors"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/horizoonn/relay/delivery/internal/domain"
	"github.com/horizoonn/relay/delivery/internal/usecase/delivery"
)

func TestConcurrentRegistrationRespectsOwnerQuota(t *testing.T) {
	ctx, _, tx, repo := fixture(t)
	owner := uuid.New()
	service := delivery.NewService(repo, nil, tx)
	var group sync.WaitGroup
	results := make(chan error, delivery.MaxActiveClients+8)
	for range cap(results) {
		group.Go(func() {
			_, err := service.Register(ctx, owner, "Client")
			results <- err
		})
	}
	group.Wait()
	close(results)
	registered := 0
	for err := range results {
		if err == nil {
			registered++
			continue
		}
		if !errors.Is(err, domain.ErrClientLimit) {
			t.Fatal(err)
		}
	}
	if registered != delivery.MaxActiveClients {
		t.Fatalf("registered %d concurrent clients, want %d", registered, delivery.MaxActiveClients)
	}
	clients, err := service.ListClients(ctx, owner)
	if err != nil || len(clients) != delivery.MaxActiveClients {
		t.Fatalf("list active clients: count=%d err=%v", len(clients), err)
	}
	if revokeErr := service.Revoke(ctx, owner, clients[0].ID); revokeErr != nil {
		t.Fatal(revokeErr)
	}
	if _, registerErr := service.Register(ctx, owner, "Replacement"); registerErr != nil {
		t.Fatalf("register after freeing a slot: %v", registerErr)
	}
	if _, registerErr := service.Register(ctx, uuid.New(), "Other owner"); registerErr != nil {
		t.Fatalf("register for independent owner: %v", registerErr)
	}
}

func TestInboxContinuesAfterEmptyPage(t *testing.T) {
	ctx, pool, tx, repo := fixture(t)
	owner, live, missing := uuid.New(), uuid.New(), uuid.New()
	liveService := delivery.NewService(repo, contentStub{item: live}, tx)
	missingService := delivery.NewService(repo, contentStub{item: missing}, tx)
	client, err := liveService.Register(ctx, owner, "Laptop")
	if err != nil {
		t.Fatal(err)
	}
	older, _, err := liveService.Send(ctx, owner, client.ID, live, "visible")
	if err != nil {
		t.Fatal(err)
	}
	newer, _, err := missingService.Send(ctx, owner, client.ID, missing, "invisible")
	if err != nil {
		t.Fatal(err)
	}
	if _, updateErr := pool.Exec(
		ctx,
		"UPDATE delivery.deliveries SET created_at = $1 WHERE id = $2",
		time.Now().Add(-time.Hour),
		older,
	); updateErr != nil {
		t.Fatal(updateErr)
	}
	first, cursor, err := liveService.Inbox(ctx, owner, client.ID, nil, 1)
	if err != nil || len(first) != 0 || cursor == nil || cursor.ID != newer {
		t.Fatalf("empty page must retain a continuation: %v %v %v", first, cursor, err)
	}
	second, next, err := liveService.Inbox(ctx, owner, client.ID, cursor, 1)
	if err != nil || len(second) != 1 || second[0].Delivery.ID != older || next != nil {
		t.Fatalf("continuation did not return the remaining item: %v %v %v", second, next, err)
	}
}
