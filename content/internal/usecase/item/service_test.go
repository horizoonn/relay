package item

import (
	"context"
	"errors"
	"maps"
	"testing"
	"time"
	"uuid"

	events "github.com/horizoonn/relay/shared/pkg/events/content/v1"

	"github.com/horizoonn/relay/content/internal/domain"
	"github.com/horizoonn/relay/content/internal/usecase"
)

var (
	ownerID = uuid.MustParse("00000000-0000-0000-0000-000000000001")
	itemID  = uuid.MustParse("00000000-0000-0000-0000-000000000002")
)

func TestPatchAndNoOp(t *testing.T) {
	t.Parallel()
	store := newFakeStore(t)
	now := store.items[itemID].CreatedAt().Add(time.Hour)
	service := NewService(store, store, store)
	service.now = func() time.Time { return now }
	keep := true
	later := domain.ReviewLater
	title := "Read later"
	patch := PatchCommand{
		OwnerID:      ownerID,
		ItemID:       itemID,
		Keep:         &keep,
		ReviewStatus: &later,
		DisplayTitle: TitlePatch{
			Present: true,
			Value:   &title,
		},
	}
	got, err := service.Patch(context.Background(), patch)
	if err != nil {
		t.Fatal(err)
	}
	_, kept := got.KeptAt()
	_, scheduled := got.LaterAt()
	if !kept || !scheduled || got.ReviewStatus() != later || got.DisplayTitle() != title ||
		!got.UpdatedAt().Equal(now) || store.updates != 1 {
		t.Fatalf("patched item = %+v, updates = %d", got, store.updates)
	}
	if got.Source().Text != "original text" {
		t.Fatal("patch changed the source")
	}

	now = now.Add(time.Hour)
	again, err := service.Patch(context.Background(), patch)
	if err != nil {
		t.Fatal(err)
	}
	againKeptAt, againKept := again.KeptAt()
	keptAt, _ := got.KeptAt()
	againLaterAt, againLater := again.LaterAt()
	laterAt, _ := got.LaterAt()
	if store.updates != 1 || !again.UpdatedAt().Equal(got.UpdatedAt()) ||
		!againKept || !againKeptAt.Equal(keptAt) ||
		!againLater || !againLaterAt.Equal(laterAt) {
		t.Fatalf("no-op patch = %+v, updates = %d", again, store.updates)
	}
}

func TestPatchTitle(t *testing.T) {
	t.Parallel()
	store := newFakeStore(t)
	item := store.items[itemID]
	if _, err := item.SetDisplayTitle("Custom", item.CreatedAt()); err != nil {
		t.Fatal(err)
	}
	store.items[itemID] = item
	service := NewService(store, store, store)
	service.now = func() time.Time { return item.CreatedAt().Add(time.Hour) }

	keep := true
	got, err := service.Patch(context.Background(), PatchCommand{
		OwnerID: ownerID,
		ItemID:  itemID,
		Keep:    &keep,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.DisplayTitle() != "Custom" {
		t.Fatal("absent title cleared the override")
	}
	got, err = service.Patch(context.Background(), PatchCommand{
		OwnerID: ownerID,
		ItemID:  itemID,
		DisplayTitle: TitlePatch{
			Present: true,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.DisplayTitle() != "" || store.updates != 2 {
		t.Fatalf("clear title = %+v, updates = %d", got, store.updates)
	}
}

func TestPatchInvalidTitle(t *testing.T) {
	t.Parallel()
	store := newFakeStore(t)
	service := NewService(store, store, store)
	service.now = func() time.Time { return store.items[itemID].CreatedAt().Add(time.Hour) }
	keep := true
	invalidTitle := "   "
	_, err := service.Patch(context.Background(), PatchCommand{
		OwnerID: ownerID,
		ItemID:  itemID,
		Keep:    &keep,
		DisplayTitle: TitlePatch{
			Present: true,
			Value:   &invalidTitle,
		},
	})
	if !errors.Is(err, domain.ErrInvalidDisplayTitle) {
		t.Fatalf("error = %v", err)
	}
	if store.items[itemID].Keep() || store.updates != 0 {
		t.Fatal("invalid patch persisted a partial change")
	}
}

func TestPatchInvalidCommand(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		patch   PatchCommand
		wantErr error
	}{
		{
			name: "empty patch",
			patch: PatchCommand{
				OwnerID: ownerID,
				ItemID:  itemID,
			},
			wantErr: ErrInvalidRequest,
		},
		{
			name: "title value without presence",
			patch: PatchCommand{
				OwnerID: ownerID,
				ItemID:  itemID,
				DisplayTitle: TitlePatch{
					Value: new("title"),
				},
			},
			wantErr: ErrInvalidRequest,
		},
		{
			name: "invalid review status",
			patch: PatchCommand{
				OwnerID:      ownerID,
				ItemID:       itemID,
				ReviewStatus: new(domain.ReviewStatus("unknown")),
			},
			wantErr: domain.ErrInvalidReviewStatus,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			store := newFakeStore(t)
			service := NewService(store, store, store)
			_, err := service.Patch(context.Background(), tt.patch)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("error = %v, want %v", err, tt.wantErr)
			}
			if store.updates != 0 {
				t.Fatalf("invalid patch performed %d updates", store.updates)
			}
		})
	}
}

func TestGetDeleteOwnerScope(t *testing.T) {
	t.Parallel()
	store := newFakeStore(t)
	service := NewService(store, store, store)
	otherOwner := uuid.New()
	if _, err := service.Get(context.Background(), otherOwner, itemID); !errors.Is(err, ErrItemNotFound) {
		t.Fatalf("foreign Get error = %v", err)
	}
	if err := service.Delete(context.Background(), DeleteCommand{
		OwnerID: otherOwner,
		ItemID:  itemID,
	}); !errors.Is(err, ErrItemNotFound) {
		t.Fatalf("foreign Delete error = %v", err)
	}
	if _, err := service.Get(context.Background(), ownerID, itemID); err != nil {
		t.Fatal(err)
	}
	if err := service.Delete(context.Background(), DeleteCommand{
		OwnerID: ownerID,
		ItemID:  itemID,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Get(context.Background(), ownerID, itemID); !errors.Is(err, ErrItemNotFound) {
		t.Fatalf("deleted Get error = %v", err)
	}
	if err := service.Delete(context.Background(), DeleteCommand{
		OwnerID: ownerID,
		ItemID:  itemID,
	}); !errors.Is(err, ErrItemNotFound) {
		t.Fatalf("repeated Delete error = %v", err)
	}
}

type fakeStore struct {
	items      map[uuid.UUID]domain.Item
	updates    int
	intents    map[uuid.UUID]domain.ProcessingIntent
	versions   map[uuid.UUID]int64
	tombstones map[uuid.UUID]usecase.ItemTombstone
	events     []usecase.OutboxEvent
	failOutbox bool
}

func newFakeStore(t *testing.T) *fakeStore {
	t.Helper()
	source, err := domain.NewTextSource("original text")
	if err != nil {
		t.Fatal(err)
	}
	item, err := domain.NewItem(itemID, ownerID, source, time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	return &fakeStore{
		items:      map[uuid.UUID]domain.Item{itemID: item},
		intents:    make(map[uuid.UUID]domain.ProcessingIntent),
		versions:   make(map[uuid.UUID]int64),
		tombstones: make(map[uuid.UUID]usecase.ItemTombstone),
	}
}

type fakeTxKey struct{}

func (f *fakeStore) WithinTransaction(
	ctx context.Context,
	fn func(context.Context) error,
) error {
	tx := &fakeStore{
		items:      make(map[uuid.UUID]domain.Item),
		intents:    make(map[uuid.UUID]domain.ProcessingIntent),
		versions:   make(map[uuid.UUID]int64),
		tombstones: make(map[uuid.UUID]usecase.ItemTombstone),
		events:     append([]usecase.OutboxEvent(nil), f.events...),
		failOutbox: f.failOutbox,
	}
	maps.Copy(tx.items, f.items)
	maps.Copy(tx.intents, f.intents)
	maps.Copy(tx.versions, f.versions)
	maps.Copy(tx.tombstones, f.tombstones)
	if err := fn(context.WithValue(ctx, fakeTxKey{}, tx)); err != nil {
		return err
	}
	f.items = tx.items
	f.intents, f.versions, f.tombstones, f.events = tx.intents, tx.versions, tx.tombstones, tx.events
	f.updates += tx.updates
	return nil
}

func (f *fakeStore) Get(
	_ context.Context,
	ownerID,
	itemID uuid.UUID,
) (domain.Item, error) {
	item, found := f.items[itemID]
	if !found || item.OwnerID() != ownerID {
		return domain.Item{}, ErrItemNotFound
	}
	return item, nil
}

func (f *fakeStore) GetForUpdate(
	ctx context.Context,
	ownerID,
	itemID uuid.UUID,
) (domain.Item, error) {
	if tx, ok := ctx.Value(fakeTxKey{}).(*fakeStore); ok {
		return tx.Get(ctx, ownerID, itemID)
	}
	return f.Get(ctx, ownerID, itemID)
}

func (f *fakeStore) Update(
	ctx context.Context,
	item domain.Item,
) error {
	if tx, ok := ctx.Value(fakeTxKey{}).(*fakeStore); ok {
		f = tx
	}
	if _, found := f.items[item.ID()]; !found {
		return ErrItemNotFound
	}
	f.items[item.ID()] = item
	f.updates++
	return nil
}

func (f *fakeStore) Delete(
	ctx context.Context,
	ownerID,
	itemID uuid.UUID,
) error {
	if tx, ok := ctx.Value(fakeTxKey{}).(*fakeStore); ok {
		f = tx
	}
	item, found := f.items[itemID]
	if !found || item.OwnerID() != ownerID {
		return ErrItemNotFound
	}
	delete(f.items, itemID)
	delete(f.intents, itemID)
	return nil
}

func (f *fakeStore) transaction(ctx context.Context) *fakeStore {
	if tx, ok := ctx.Value(fakeTxKey{}).(*fakeStore); ok {
		return tx
	}
	return f
}

func (f *fakeStore) GetProcessingIntentForUpdate(
	ctx context.Context,
	id uuid.UUID,
) (domain.ProcessingIntent, error) {
	intent, ok := f.transaction(ctx).intents[id]
	if !ok {
		return domain.ProcessingIntent{}, usecase.ErrProcessingIntentNotFound
	}
	return intent, nil
}

func (f *fakeStore) NextItemEventVersion(ctx context.Context, owner, id uuid.UUID) (int64, error) {
	tx := f.transaction(ctx)
	if tx.items[id].OwnerID() != owner {
		return 0, ErrItemNotFound
	}
	tx.versions[id]++
	return tx.versions[id], nil
}

func (f *fakeStore) CreateItemTombstone(ctx context.Context, value usecase.ItemTombstone) error {
	f.transaction(ctx).tombstones[value.ItemID] = value
	return nil
}

func (f *fakeStore) AppendOutbox(ctx context.Context, event usecase.OutboxEvent) error {
	tx := f.transaction(ctx)
	if tx.failOutbox {
		return errors.New("injected deletion outbox failure")
	}
	tx.events = append(tx.events, event)
	return nil
}

func TestDeleteProcessingBoundaryAndRollback(t *testing.T) {
	t.Parallel()
	for _, withIntent := range []bool{false, true} {
		store := newFakeStore(t)
		now := store.items[itemID].CreatedAt().Add(time.Hour)
		if withIntent {
			intent, err := domain.NewProcessingIntent(itemID, uuid.New(), now)
			if err != nil {
				t.Fatal(err)
			}
			store.intents[itemID] = intent
			store.versions[itemID] = 1
		}
		service := NewService(store, store, store)
		service.now = func() time.Time { return now }
		command := DeleteCommand{
			OwnerID:       ownerID,
			ItemID:        itemID,
			CorrelationID: "delete-request",
		}
		store.failOutbox = true
		if err := service.Delete(t.Context(), command); err == nil {
			t.Fatal("failed outbox accepted deletion")
		}
		if len(store.items) != 1 || len(store.tombstones) != 0 || len(store.events) != 0 {
			t.Fatal("deletion partially committed")
		}
		store.failOutbox = false
		if err := service.Delete(t.Context(), command); err != nil {
			t.Fatal(err)
		}
		if len(store.items) != 0 || len(store.intents) != 0 || len(store.events) != 1 {
			t.Fatal("deletion did not clean intent or preserve event")
		}
		event, err := events.DecodeItemDeleted(store.events[0].Payload)
		if err != nil {
			t.Fatal(err)
		}
		expected := int64(1)
		if withIntent {
			expected = 2
		}
		if event.DeletedGeneration != expected ||
			event.ItemVersion != expected ||
			event.CorrelationID != command.CorrelationID ||
			store.tombstones[itemID].DeletedGeneration != expected {
			t.Fatal("wrong deletion boundary", event)
		}
		if err := service.Delete(t.Context(), command); !errors.Is(err, ErrItemNotFound) || len(store.events) != 1 {
			t.Fatal("repeat deletion created an event", err)
		}
	}
}

func (f *fakeStore) GetDetail(
	ctx context.Context,
	ownerID, itemID uuid.UUID,
) (usecase.ItemDetail, error) {
	tx := f.transaction(ctx)
	item, found := tx.items[itemID]
	if !found || item.OwnerID() != ownerID {
		return usecase.ItemDetail{}, ErrItemNotFound
	}
	return usecase.ItemDetail{Item: item}, nil
}
