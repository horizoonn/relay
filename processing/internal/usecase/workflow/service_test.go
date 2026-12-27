package workflow

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"uuid"

	"go.uber.org/zap"

	"github.com/horizoonn/relay/processing/internal/domain"
	"github.com/horizoonn/relay/processing/internal/observability"
)

type testStore struct {
	tx           *testTransaction
	transactions int
}

func (s *testStore) WithinTransaction(
	ctx context.Context,
	fn func(context.Context, Transaction) error,
) error {
	s.transactions++
	return fn(ctx, s.tx)
}

type testTransaction struct {
	rejections int
	Transaction
	run        domain.Run
	saved      *domain.Result
	stored     domain.StoredResult
	getResErr  error
	started    bool
	completed  bool
	cancelled  bool
	deliveries int
	starts     int
	getRuns    int
	floors     []int64
}

func (t *testTransaction) GetRun(context.Context, uuid.UUID) (domain.Run, error) {
	t.getRuns++
	return t.run, nil
}

func (t *testTransaction) ReserveAttempt(
	_ context.Context,
	runID uuid.UUID,
	phase domain.Phase,
	execution domain.Execution,
	floor int64,
) (domain.Run, domain.Attempt, error) {
	t.floors = append(t.floors, floor)
	return t.run, domain.Attempt{
		RunID:     runID,
		Number:    floor + 1,
		Token:     uuid.New(),
		Phase:     phase,
		Execution: execution,
	}, nil
}

func (t *testTransaction) StartOperation(context.Context, domain.Attempt) (bool, error) {
	t.starts++
	return t.started, nil
}

func (t *testTransaction) SaveResult(
	_ context.Context,
	_ domain.Attempt,
	_ uuid.UUID,
	r domain.Result,
	_ time.Time,
) (bool, error) {
	t.saved = &r
	return true, nil
}

func (t *testTransaction) InsertDelivery(context.Context, uuid.UUID) (int64, error) {
	t.deliveries++
	return 42, nil
}

func (t *testTransaction) BindDeliveryJob(context.Context, domain.Attempt, int64) error {
	return nil
}

func (t *testTransaction) CompleteJob(context.Context, uuid.UUID, domain.Phase, domain.Execution) error {
	t.completed = true
	return nil
}

func (t *testTransaction) GetResult(context.Context, uuid.UUID) (domain.StoredResult, error) {
	if t.getResErr != nil {
		return domain.StoredResult{}, t.getResErr
	}
	return t.stored, nil
}

func (t *testTransaction) CompleteAcknowledged(
	_ context.Context,
	_ domain.Attempt,
	r domain.Receipt,
	_ time.Time,
) error {
	if r.ID != t.stored.ID {
		return domain.ErrResultConflict
	}
	return nil
}

func (t *testTransaction) CancelJob(context.Context, uuid.UUID, domain.Phase, int64) error {
	t.cancelled = true
	return nil
}

type fakeContent struct {
	begin    func(domain.Attempt) (BeginResult, error)
	applyErr error
	applies  int
}

func (c *fakeContent) Begin(_ context.Context, _ domain.Target, a domain.Attempt) (BeginResult, error) {
	return c.begin(a)
}

func (c *fakeContent) Apply(
	context.Context,
	domain.Target,
	domain.Attempt,
	domain.StoredResult,
) (ApplyStatus, error) {
	c.applies++
	return ApplyAccepted, c.applyErr
}

type fetchFunc func(context.Context, string) (domain.WebDocument, error)

func (f fetchFunc) Fetch(ctx context.Context, url string) (domain.WebDocument, error) {
	return f(ctx, url)
}

type parseFunc func(context.Context, string, []byte) (domain.Result, error)

func (f parseFunc) Parse(ctx context.Context, url string, body []byte) (domain.Result, error) {
	return f(ctx, url, body)
}

func scrapeMetrics(t *testing.T, m *observability.Metrics) string {
	t.Helper()
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	return rec.Body.String()
}

func TestExtractionOutcomeAndRetryBoundaries(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		name      string
		previous  int
		fetchErr  error
		parseErr  error
		wantCode  domain.ErrorCode
		retry     bool
		exhausted bool
	}{
		{
			name:     "parser timeout",
			parseErr: domain.ErrParserTimeout,
			wantCode: domain.ErrorParserTimeout,
		},
		{
			name:     "blocked destination",
			fetchErr: &domain.FetchError{Code: domain.ErrorBlockedDestination},
			wantCode: domain.ErrorBlockedDestination,
		},
		{
			name: "transient fetch",
			fetchErr: &domain.FetchError{
				Code:      domain.ErrorFetchTimeout,
				Retryable: true,
			},
			retry: true,
		},
		{
			name:     "last fetch",
			previous: 2,
			fetchErr: &domain.FetchError{
				Code:      domain.ErrorFetchTimeout,
				Retryable: true,
			},
			wantCode: domain.ErrorFetchTimeout,
		},
		{
			name:     "parser process error",
			parseErr: domain.ErrParserFailed,
			retry:    true,
		},
		{
			name:      "parser retries exhausted",
			previous:  2,
			parseErr:  domain.ErrParserFailed,
			wantCode:  domain.ErrorParserError,
			exhausted: true,
		},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			run, _ := domain.NewRun(uuid.New(), uuid.New(), 1, time.Now().UTC())
			snapshot := run.Snapshot()
			snapshot.FetchAttempts = scenario.previous
			run = restoredRun(t, snapshot)
			tx := &testTransaction{
				run:     run,
				started: true,
			}
			store := &testStore{tx: tx}
			content := &fakeContent{begin: func(domain.Attempt) (BeginResult, error) {
				return BeginResult{
					Status:      BeginStarted,
					OriginalURL: "https://example.com",
				}, nil
			}}
			calls := 0
			service := NewService(store, content, fetchFunc(func(context.Context, string) (domain.WebDocument, error) {
				calls++
				return domain.WebDocument{
					FinalURL: "https://example.com",
					HTML:     []byte("HTML"),
				}, scenario.fetchErr
			}), parseFunc(func(context.Context, string, []byte) (domain.Result, error) {
				return domain.Result{}, scenario.parseErr
			}), nil, zap.NewNop())
			result, err := service.Execute(t.Context(), Work{
				RunID: run.ID(),
				Phase: domain.PhaseExtract,
				Execution: domain.Execution{
					JobID:       1,
					Attempt:     1,
					AttemptedAt: run.CreatedAt(),
				},
			})
			if err != nil || calls != 1 || tx.starts != 1 || tx.getRuns != 1 {
				t.Fatal(result, err, calls, tx.starts, tx.getRuns)
			}
			if result.ParserFailureExhausted != scenario.exhausted {
				t.Fatalf("parser exhaustion signal = %t", result.ParserFailureExhausted)
			}
			if scenario.retry {
				if result.RetryAfter <= 0 || tx.saved != nil || tx.completed || tx.deliveries != 0 {
					t.Fatal("retry persisted a terminal result")
				}
				return
			}
			if tx.saved == nil ||
				tx.saved.ErrorCode != scenario.wantCode ||
				tx.saved.Metadata.HasValues() ||
				!tx.completed ||
				tx.deliveries != 1 {
				t.Fatal("terminal outcome was not handed to delivery", tx.saved)
			}
		})
	}
}

func TestBeginOutageDoesNotChargeFetchAndFloorRestores(t *testing.T) {
	t.Parallel()
	run, _ := domain.NewRun(uuid.New(), uuid.New(), 1, time.Now().UTC())
	tx := &testTransaction{
		run:     run,
		started: false,
	}
	content := &fakeContent{
		begin: func(domain.Attempt) (BeginResult, error) { return BeginResult{}, ErrContentUnavailable },
	}
	service := NewService(&testStore{tx: tx}, content, nil, nil, nil, nil)
	work := Work{
		RunID: run.ID(),
		Phase: domain.PhaseExtract,
		Execution: domain.Execution{
			JobID:       1,
			Attempt:     1,
			AttemptedAt: run.CreatedAt(),
		},
	}
	if _, err := service.Execute(t.Context(), work); !errors.Is(err, ErrContentUnavailable) || tx.starts != 0 {
		t.Fatal("outage charged dispatch", err)
	}
	content.begin = func(a domain.Attempt) (BeginResult, error) {
		if a.Number < 10 {
			return BeginResult{
				Status:         BeginStaleAttempt,
				CurrentAttempt: 9,
			}, nil
		}
		return BeginResult{
			Status:      BeginStarted,
			OriginalURL: "https://example.com",
		}, nil
	}
	result, err := service.Execute(t.Context(), work)
	if err != nil || result.RetryAfter <= 0 || tx.starts != 1 || tx.floors[len(tx.floors)-1] != 9 {
		t.Fatal("authoritative floor not restored", tx.floors, err)
	}
}

func TestDeliveryCombinesLoadAndStartInOneTxAndHandlesLostAck(t *testing.T) {
	t.Parallel()
	run, _ := domain.NewRun(uuid.New(), uuid.New(), 1, time.Now().UTC())
	stored := domain.StoredResult{
		RunID:  run.ID(),
		ID:     uuid.New(),
		Result: domain.RecoveryFailureResult(),
	}
	snapshot := run.Snapshot()
	snapshot.State, snapshot.ResultID, snapshot.ResultOutcome = domain.RunResultPending, stored.ID, stored.Result.Outcome
	run = restoredRun(t, snapshot)
	tx := &testTransaction{
		run:     run,
		stored:  stored,
		started: true,
	}
	store := &testStore{tx: tx}
	content := &fakeContent{
		begin:    func(domain.Attempt) (BeginResult, error) { return BeginResult{Status: BeginStarted}, nil },
		applyErr: ErrContentUnavailable,
	}
	service := NewService(store, content, nil, nil, nil, nil)
	result, err := service.Execute(t.Context(), Work{
		RunID: run.ID(),
		Phase: domain.PhaseDeliver,
		Execution: domain.Execution{
			JobID:       2,
			Attempt:     1,
			AttemptedAt: run.CreatedAt(),
		},
	})
	if !errors.Is(err, ErrContentUnavailable) ||
		result.RetryAfter <= 0 ||
		content.applies != 1 ||
		tx.completed ||
		store.transactions != 2 ||
		tx.stored.ID != stored.ID {
		t.Fatal("delivery outage lost immutable result or split transactions", result, store.transactions, err)
	}
	content.begin = func(domain.Attempt) (BeginResult, error) {
		return BeginResult{
			Status: BeginCompleted,
			Receipt: domain.Receipt{
				ID:      stored.ID,
				Hash:    stored.Hash,
				Outcome: domain.OutcomeFailed,
			},
		}, nil
	}
	if _, err := service.Execute(t.Context(), Work{
		RunID: run.ID(),
		Phase: domain.PhaseDeliver,
		Execution: domain.Execution{
			JobID:       2,
			Attempt:     2,
			AttemptedAt: time.Now().UTC(),
		},
	}); err != nil || !tx.completed || content.applies != 1 {
		t.Fatal("lost acknowledgement caused repeat Apply/fetch", err)
	}
}

func TestCorruptResultAndConflictingReceiptReturnErrorsAndRecordMetrics(t *testing.T) {
	t.Parallel()
	run, _ := domain.NewRun(uuid.New(), uuid.New(), 1, time.Now().UTC())
	stored := domain.StoredResult{
		RunID:  run.ID(),
		ID:     uuid.New(),
		Result: domain.RecoveryFailureResult(),
	}
	snapshot := run.Snapshot()
	snapshot.State, snapshot.ResultID, snapshot.ResultOutcome = domain.RunResultPending, stored.ID, stored.Result.Outcome
	run = restoredRun(t, snapshot)

	metrics := observability.New(func(context.Context) (observability.Stats, error) {
		return observability.Stats{}, nil
	})
	tx := &testTransaction{
		run:       run,
		stored:    stored,
		started:   true,
		getResErr: domain.ErrCorruptResult,
	}
	content := &fakeContent{begin: func(domain.Attempt) (BeginResult, error) {
		return BeginResult{Status: BeginStarted}, nil
	}}
	service := NewService(&testStore{tx: tx}, content, nil, nil, metrics, zap.NewNop())
	_, err := service.Execute(t.Context(), Work{
		RunID: run.ID(),
		Phase: domain.PhaseDeliver,
		Execution: domain.Execution{
			JobID:       2,
			Attempt:     1,
			AttemptedAt: run.CreatedAt(),
		},
	})
	if !errors.Is(err, domain.ErrCorruptResult) || content.applies != 0 {
		t.Fatalf("expected ErrCorruptResult without Apply, got %v (applies=%d)", err, content.applies)
	}

	content.begin = func(domain.Attempt) (BeginResult, error) {
		return BeginResult{
			Status: BeginCompleted,
			Receipt: domain.Receipt{
				ID:      uuid.New(),
				Outcome: domain.OutcomeFailed,
			},
		}, nil
	}
	_, err = service.Execute(t.Context(), Work{
		RunID: run.ID(),
		Phase: domain.PhaseDeliver,
		Execution: domain.Execution{
			JobID:       2,
			Attempt:     1,
			AttemptedAt: run.CreatedAt(),
		},
	})
	if !errors.Is(err, domain.ErrResultConflict) {
		t.Fatalf("expected ErrResultConflict, got %v", err)
	}

	body := scrapeMetrics(t, metrics)
	for _, want := range []string{
		`relay_processing_errors_total{component="deliver",reason="corrupt_result"} 1`,
		`relay_processing_errors_total{component="workflow",reason="result_conflict"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %s in:\n%s", want, body)
		}
	}
}

func TestFetchMetricsBoundLabelsAndReleaseOnPanic(t *testing.T) {
	t.Parallel()
	metrics := observability.New(func(context.Context) (observability.Stats, error) {
		return observability.Stats{}, nil
	})
	service := NewService(nil, nil, fetchFunc(func(context.Context, string) (domain.WebDocument, error) {
		return domain.WebDocument{}, &domain.FetchError{Code: domain.ErrorCode("private-user-payload")}
	}), nil, metrics, zap.NewNop())
	_, _ = service.fetchDocument(t.Context(), "https://private.example")

	panicService := NewService(nil, nil, fetchFunc(func(context.Context, string) (domain.WebDocument, error) {
		panic("private panic")
	}), nil, metrics, zap.NewNop())
	func() {
		defer func() {
			if recover() == nil {
				t.Error("panic swallowed")
			}
		}()
		_, _ = panicService.fetchDocument(t.Context(), "https://private.example")
	}()

	body := scrapeMetrics(t, metrics)
	for _, want := range []string{
		`relay_processing_operation_duration_seconds_count{operation="fetch",outcome="internal_error"} 1`,
		`relay_processing_operation_duration_seconds_count{operation="fetch",outcome="panic"} 1`,
		`relay_processing_operations_in_flight{operation="fetch"} 0`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %s in:\n%s", want, body)
		}
	}
	if strings.Contains(body, "private") {
		t.Fatal("private value leaked in metrics")
	}
}

func restoredRun(t *testing.T, snapshot domain.RunSnapshot) domain.Run {
	t.Helper()
	run, err := domain.RestoreRun(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func (t *testTransaction) RecordResultRejection(context.Context, domain.Attempt) (int, error) {
	t.rejections++
	return t.rejections, nil
}

func TestResultRejectionBackoffAndQuarantine(t *testing.T) {
	t.Parallel()
	store := &testStore{tx: &testTransaction{}}
	svc := NewService(store, nil, nil, nil, nil, nil)
	for _, delay := range []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute} {
		result, err := svc.rejectResult(t.Context(), domain.Attempt{})
		if !errors.Is(err, ErrResultRejected) || result.RetryAfter != delay {
			t.Fatalf("retry=%v err=%v", result, err)
		}
	}
	result, err := svc.rejectResult(t.Context(), domain.Attempt{})
	if !errors.Is(err, domain.ErrResultQuarantined) || result.RetryAfter != 0 || classifyFailure(t.Context(), err) != "quarantined" {
		t.Fatalf("result=%v err=%v outcome=%s", result, err, classifyFailure(t.Context(), err))
	}
}
