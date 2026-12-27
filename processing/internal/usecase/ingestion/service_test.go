package ingestion

import (
	"context"
	"errors"
	"maps"
	"testing"
	"time"
	"uuid"

	"github.com/horizoonn/relay/processing/internal/domain"
)

type memoryStore struct {
	inbox           map[uuid.UUID]domain.InboxReceipt
	runs            map[uuid.UUID]domain.Run
	markers         map[uuid.UUID]int64
	cancelled       map[int64]bool
	nextJob         int64
	backlogFull     bool
	failBind        bool
	failTransaction int
	transactions    int
}

func newMemoryStore() *memoryStore {
	return &memoryStore{
		inbox:     map[uuid.UUID]domain.InboxReceipt{},
		runs:      map[uuid.UUID]domain.Run{},
		markers:   map[uuid.UUID]int64{},
		cancelled: map[int64]bool{},
	}
}

func (m *memoryStore) WithinTransaction(
	ctx context.Context,
	fn func(context.Context, Transaction) error,
) error {
	m.transactions++
	if err := ctx.Err(); err != nil {
		return err
	}
	snapshot := *m
	snapshot.inbox = maps.Clone(m.inbox)
	snapshot.runs = maps.Clone(m.runs)
	snapshot.markers = maps.Clone(m.markers)
	snapshot.cancelled = maps.Clone(m.cancelled)
	if err := fn(ctx, &snapshot); err != nil {
		return err
	}
	if m.failTransaction == m.transactions {
		return errors.New("database commit failed")
	}
	*m = snapshot
	return nil
}

func (m *memoryStore) RecordInbox(_ context.Context, r domain.InboxReceipt) (bool, error) {
	if old, ok := m.inbox[r.EventID]; ok {
		r.ReceivedAt = old.ReceivedAt
		if r != old {
			return false, domain.ErrReceiptConflict
		}
		return false, nil
	}
	m.inbox[r.EventID] = r
	return true, nil
}

func (m *memoryStore) CreateRun(_ context.Context, r domain.Run) (bool, error) {
	for _, old := range m.runs {
		if old.ID() == r.ID() || (old.ItemID() == r.ItemID() && old.Generation() == r.Generation()) {
			if old.ID() != r.ID() || old.ItemID() != r.ItemID() || old.Generation() != r.Generation() {
				return false, domain.ErrRunConflict
			}
			return false, nil
		}
	}
	if m.markers[r.ItemID()] >= r.Generation() {
		return false, domain.ErrRunCancelled
	}
	if m.backlogFull {
		return false, domain.ErrBacklogFull
	}
	m.runs[r.ID()] = r
	return true, nil
}

func (m *memoryStore) InsertExtract(_ context.Context, _ uuid.UUID) (int64, error) {
	m.nextJob++
	return m.nextJob, nil
}

func (m *memoryStore) BindExtractJob(_ context.Context, id uuid.UUID, job int64) error {
	if m.failBind {
		return errors.New("binding failed")
	}
	r := m.runs[id]
	if _, err := r.BindJob(domain.PhaseExtract, job, r.CreatedAt()); err != nil {
		return err
	}
	m.runs[id] = r
	return nil
}

func (m *memoryStore) RecordCancellation(
	_ context.Context,
	id uuid.UUID,
	g int64,
	_ time.Time,
) error {
	m.markers[id] = max(m.markers[id], g)
	return nil
}

func (m *memoryStore) CancelDeletedRuns(
	_ context.Context,
	id uuid.UUID,
	limit int,
	at time.Time,
) ([]domain.Run, error) {
	var runs []domain.Run
	for key, r := range m.runs {
		if r.ItemID() == id &&
			r.Generation() <= m.markers[id] &&
			r.State() != domain.RunCancelled &&
			r.State() != domain.RunCompleted {
			if _, err := r.Cancel(at); err != nil {
				return nil, err
			}
			m.runs[key] = r
			runs = append(runs, r)
			if len(runs) == limit {
				break
			}
		}
	}
	return runs, nil
}

func (m *memoryStore) CancelJob(_ context.Context, _ uuid.UUID, _ domain.Phase, id int64) error {
	m.cancelled[id] = true
	return nil
}

func receiptFixture() domain.InboxReceipt {
	return domain.InboxReceipt{
		EventID:     uuid.New(),
		EventType:   domain.EventProcessingRequested,
		ItemID:      uuid.New(),
		ItemVersion: 1,
		RunID:       uuid.New(),
		Generation:  1,
		ReceivedAt:  time.Now().UTC(),
	}
}

func TestIngestionReplayAndAdmission(t *testing.T) {
	t.Parallel()
	m := newMemoryStore()
	s := NewService(m)
	receipt := receiptFixture()
	m.failBind = true
	if err := s.Accept(t.Context(), receipt); err == nil {
		t.Fatal("binding failure hidden")
	}
	if len(m.inbox) != 0 || len(m.runs) != 0 || m.nextJob != 0 {
		t.Fatal("partial handoff survived rollback")
	}
	m.failBind = false
	if err := s.Accept(t.Context(), receipt); err != nil {
		t.Fatal(err)
	}
	m.backlogFull = true
	if err := s.Accept(t.Context(), receipt); err != nil {
		t.Fatal("event replay blocked by backlog", err)
	}
	receipt.EventID = uuid.New()
	if err := s.Accept(t.Context(), receipt); err != nil {
		t.Fatal("run replay blocked by backlog", err)
	}
	if len(m.inbox) != 2 || len(m.runs) != 1 || m.nextJob != 1 {
		t.Fatal("replay created new work")
	}
	fresh := receiptFixture()
	if err := s.Accept(t.Context(), fresh); !errors.Is(err, domain.ErrBacklogFull) {
		t.Fatal(err)
	}
	if len(m.inbox) != 2 {
		t.Fatal("backpressure saved Inbox without job")
	}
}

func TestIdentityConflictRollsBackAndReturnsConflict(t *testing.T) {
	t.Parallel()
	for _, sameEvent := range []bool{false, true} {
		m := newMemoryStore()
		s := NewService(m)
		receipt := receiptFixture()
		if err := s.Accept(t.Context(), receipt); err != nil {
			t.Fatal(err)
		}
		if !sameEvent {
			receipt.EventID = uuid.New()
		}
		receipt.RunID = uuid.New()
		err := s.Accept(t.Context(), receipt)
		want := domain.ErrRunConflict
		if sameEvent {
			want = domain.ErrReceiptConflict
		}
		if !errors.Is(err, want) {
			t.Fatalf("got %v, want %v", err, want)
		}
		if len(m.inbox) != 1 || len(m.runs) != 1 || m.nextJob != 1 {
			t.Fatal("conflicting handoff partly persisted")
		}
	}
}

func TestDeletionBeforeRequestBypassesFullAdmission(t *testing.T) {
	t.Parallel()
	m := newMemoryStore()
	m.backlogFull = true
	s := NewService(m)
	request := receiptFixture()
	deleted := request
	deleted.EventID = uuid.New()
	deleted.EventType = domain.EventItemDeleted
	deleted.RunID = uuid.Nil()
	deleted.Generation = 0
	deleted.DeletedGeneration = 2
	if err := s.Accept(t.Context(), deleted); err != nil {
		t.Fatal(err)
	}
	if err := s.Accept(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	if len(m.inbox) != 2 || len(m.runs) != 0 || m.nextJob != 0 || m.markers[request.ItemID] != 2 {
		t.Fatal("deleted work revived")
	}
}

func TestInterruptedDeletionDrainResumesOnReceiptReplay(t *testing.T) {
	t.Parallel()
	m := newMemoryStore()
	s := NewService(m)
	request := receiptFixture()
	for i := 1; i <= 201; i++ {
		run, err := domain.NewRun(uuid.New(), request.ItemID, int64(i), request.ReceivedAt)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := run.BindJob(domain.PhaseExtract, int64(i), run.CreatedAt()); err != nil {
			t.Fatal(err)
		}
		m.runs[run.ID()] = run
	}
	deleted := request
	deleted.EventType = domain.EventItemDeleted
	deleted.RunID = uuid.Nil()
	deleted.Generation = 0
	deleted.DeletedGeneration = 201
	m.failTransaction = 2
	if err := s.Accept(t.Context(), deleted); err == nil {
		t.Fatal("failed drain acknowledged")
	}
	if len(m.inbox) != 1 || m.markers[request.ItemID] != 201 || len(m.cancelled) != 100 {
		t.Fatal("first committed bounded batch lost")
	}
	m.failTransaction = 0
	if err := s.Accept(t.Context(), deleted); err != nil {
		t.Fatal(err)
	}
	if len(m.cancelled) != 201 || len(m.inbox) != 1 {
		t.Fatal("receipt replay skipped unfinished cleanup")
	}
	for _, run := range m.runs {
		if run.State() != domain.RunCancelled {
			t.Fatal("uncancelled old generation")
		}
	}
}
