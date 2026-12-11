//go:build component

package component

import (
	"context"
	"errors"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	contract "github.com/horizoonn/relay/shared/pkg/processing/v1"
	pb "github.com/horizoonn/relay/shared/pkg/proto/relay/content/processing/v1"

	"github.com/horizoonn/relay/processing/internal/client/contentgrpc"
	"github.com/horizoonn/relay/processing/internal/client/htmlparser"
	"github.com/horizoonn/relay/processing/internal/domain"
	"github.com/horizoonn/relay/processing/internal/repository/postgres"
	"github.com/horizoonn/relay/processing/internal/repository/riverqueue"
	"github.com/horizoonn/relay/processing/internal/usecase/ingestion"
	"github.com/horizoonn/relay/processing/internal/usecase/workflow"
	"github.com/horizoonn/relay/processing/internal/worker"
)

type contentFixture struct {
	pb.UnimplementedContentProcessingServiceServer
	mu       sync.Mutex
	token    string
	receipts map[string]*pb.ProcessingResultReceipt
	applied  *pb.ProcessingResult
	applies  int
	loseAck  bool
}

func (c *contentFixture) BeginProcessing(
	ctx context.Context,
	r *pb.BeginProcessingRequest,
) (*pb.BeginProcessingResponse, error) {
	if len(metadata.ValueFromIncomingContext(ctx, "authorization")) != 1 ||
		metadata.ValueFromIncomingContext(ctx, "authorization")[0] != "Bearer "+c.token {
		return nil, status.Error(codes.Unauthenticated, "service credential")
	}
	if err := contract.ValidateBeginRequest(r); err != nil {
		return nil, status.Error(codes.InvalidArgument, "request")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if receipt := c.receipts[r.Attempt.Target.RunId]; receipt != nil {
		return &pb.BeginProcessingResponse{
			Status:  pb.BeginProcessingStatus_BEGIN_PROCESSING_STATUS_ALREADY_COMPLETED,
			Receipt: receipt,
		}, nil
	}
	result := &pb.BeginProcessingResponse{
		Status:           pb.BeginProcessingStatus_BEGIN_PROCESSING_STATUS_STARTED,
		CurrentAttemptNo: r.Attempt.AttemptNo,
	}
	if r.Attempt.Phase == pb.ProcessingPhase_PROCESSING_PHASE_EXTRACT {
		result.Source = &pb.SourceURL{OriginalUrl: "https://example.com/article"}
	}
	return result, nil
}

func (c *contentFixture) ApplyProcessingResult(
	_ context.Context,
	r *pb.ApplyProcessingResultRequest,
) (*pb.ApplyProcessingResultResponse, error) {
	if err := contract.ValidateApplyRequest(r); err != nil {
		return nil, status.Error(codes.InvalidArgument, "result")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.applies++
	c.applied = r.Result
	c.receipts[r.Attempt.Target.RunId] = &pb.ProcessingResultReceipt{
		ResultId:         r.ResultId,
		PayloadHash:      r.PayloadHash,
		Outcome:          r.Result.Outcome,
		SnapshotDecision: pb.SnapshotDecision_SNAPSHOT_DECISION_ACCEPTED,
	}
	if c.loseAck {
		c.loseAck = false
		return nil, status.Error(codes.Unavailable, "lost acknowledgement")
	}
	return &pb.ApplyProcessingResultResponse{
		Status:           pb.ApplyProcessingResultStatus_APPLY_PROCESSING_RESULT_STATUS_APPLIED,
		SnapshotDecision: pb.SnapshotDecision_SNAPSHOT_DECISION_ACCEPTED,
	}, nil
}

type fetchAdapter func(context.Context, string) (domain.WebDocument, error)

func (f fetchAdapter) Fetch(ctx context.Context, url string) (domain.WebDocument, error) {
	return f(ctx, url)
}

type parserAdapter struct{}

func (parserAdapter) Parse(ctx context.Context, url string, html []byte) (domain.Result, error) {
	return htmlparser.Parse(ctx, url, html)
}

type workflowFixture struct {
	ctx     context.Context //nolint:containedctx // One bounded test fixture context covers DB, RPC and native worker operations.
	pool    *pgxpool.Pool
	repo    *postgres.Repository
	queue   *riverqueue.Queue
	content *contentFixture
	rpc     *contentgrpc.Client
	run     domain.Run
	receipt domain.InboxReceipt
	html    []byte
}

func newWorkflowFixture(t *testing.T) *workflowFixture {
	t.Helper()
	dsn := os.Getenv("RELAY_PROCESSING_TEST_DATABASE_URL")
	if dsn == "" {
		t.Fatal("isolated Processing DB is required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	t.Cleanup(cancel)
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("invalid test PostgreSQL configuration")
	}
	t.Cleanup(pool.Close)
	queue, err := riverqueue.New(pool)
	if err != nil {
		t.Fatal(err)
	}
	content := &contentFixture{
		token:    uuid.New().String(),
		receipts: map[string]*pb.ProcessingResultReceipt{},
	}
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	pb.RegisterContentProcessingServiceServer(server, content)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { server.Stop(); _ = listener.Close() })
	rpc, err := contentgrpc.New(contentgrpc.Config{
		Address:       listener.Addr().String(),
		Token:         content.token,
		AllowInsecure: true,
		Timeout:       time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rpc.Close() })
	run, err := domain.NewRun(uuid.New(), uuid.New(), 1, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	receipt := domain.InboxReceipt{
		EventID:     uuid.New(),
		EventType:   domain.EventProcessingRequested,
		ItemID:      run.ItemID(),
		ItemVersion: 1,
		RunID:       run.ID(),
		Generation:  1,
		ReceivedAt:  run.CreatedAt(),
	}
	html, err := os.ReadFile("../../internal/client/htmlparser/testdata/article-ru.html")
	if err != nil {
		t.Fatal(err)
	}
	f := &workflowFixture{
		ctx:     ctx,
		pool:    pool,
		repo:    postgres.NewRepository(pool, queue, 5*time.Second),
		queue:   queue,
		content: content,
		rpc:     rpc,
		run:     run,
		receipt: receipt,
		html:    html,
	}
	t.Cleanup(func() {
		cleanCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer stop()
		for _, query := range []string{
			`DELETE FROM processing.river_job WHERE args->>'run_id'=$1`,
			`DELETE FROM processing.inbox WHERE run_id::text=$1`,
			`DELETE FROM processing.runs WHERE run_id::text=$1`,
		} {
			if _, err := pool.Exec(cleanCtx, query, run.ID().String()); err != nil {
				t.Error(err)
			}
		}
	})
	return f
}

func (f *workflowFixture) seed(t *testing.T) {
	t.Helper()
	store := postgres.NewTxStore(f.repo, func(tx *postgres.Tx) ingestion.Transaction { return tx })
	service := ingestion.NewService(store)
	if err := service.Accept(f.ctx, f.receipt); err != nil {
		t.Fatal(err)
	}
}

func (f *workflowFixture) start(
	t *testing.T,
	fetch workflow.Fetcher,
	store workflow.Store,
) *river.Client[pgx.Tx] {
	t.Helper()
	if store == nil {
		store = postgres.NewTxStore(f.repo, func(tx *postgres.Tx) workflow.Transaction { return tx })
	}
	service := workflow.NewService(store, f.rpc, fetch, parserAdapter{}, nil, zap.NewNop())
	client, err := worker.NewProcessingClient(f.pool, service, nil, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Start(f.ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(f.ctx), 5*time.Second)
		defer cancel()
		if err := client.StopAndCancel(ctx); err != nil {
			t.Error(err)
		}
	})
	return client
}

func (f *workflowFixture) read(t *testing.T) domain.Run {
	t.Helper()
	var run domain.Run
	err := f.repo.WithinTransaction(f.ctx, func(ctx context.Context, tx *postgres.Tx) error {
		var readErr error
		run, readErr = tx.GetRun(ctx, f.run.ID())
		return readErr
	})
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func (f *workflowFixture) completed(t *testing.T) {
	t.Helper()
	awaitCondition(t, f.ctx, func() bool {
		var state string
		err := f.pool.QueryRow(f.ctx, `SELECT state FROM processing.runs WHERE run_id=$1`, f.run.ID()).Scan(&state)
		return err == nil && state == "completed"
	})
	var results, completed int
	err := f.pool.QueryRow(
		f.ctx,
		`SELECT (SELECT count(*) FROM processing.results WHERE run_id=$1),(SELECT count(*) FROM processing.river_job WHERE args->>'run_id'=$2 AND state='completed')`,
		f.run.ID(),
		f.run.ID().String(),
	).Scan(&results, &completed)
	if err != nil || results != 0 || completed != 2 {
		t.Fatal("application/native completion was not atomic", results, completed, err)
	}
}

func TestRealWorkersExtractDeliverAndLostAcknowledgement(t *testing.T) {
	for _, loseAck := range []bool{false, true} {
		t.Run(map[bool]string{false: "normal", true: "lost ack"}[loseAck], func(t *testing.T) {
			f := newWorkflowFixture(t)
			f.content.loseAck = loseAck
			var fetches atomic.Int32
			f.start(t, fetchAdapter(func(context.Context, string) (domain.WebDocument, error) {
				fetches.Add(1)
				return domain.WebDocument{
					FinalURL: "https://example.com/article",
					HTML:     f.html,
				}, nil
			}), nil)
			f.seed(t)
			f.completed(t)
			run := f.read(t)
			f.content.mu.Lock()
			applies := f.content.applies
			result := f.content.applied
			f.content.mu.Unlock()
			if fetches.Load() != 1 ||
				applies != 1 ||
				run.FetchAttempts() != 1 ||
				run.DeliveryAttempts() != 1 ||
				run.ResultOutcome() != domain.OutcomeReady ||
				result.GetPlainText() == "" {
				t.Fatal(
					"delivery retry refetched or changed result",
					fetches.Load(),
					applies,
					run.FetchAttempts(),
					run.DeliveryAttempts(),
				)
			}
		})
	}
}

func TestRealWorkersBoundFetchRetriesAndDeliverFailed(t *testing.T) {
	f := newWorkflowFixture(t)
	var fetches atomic.Int32
	f.start(t, fetchAdapter(func(context.Context, string) (domain.WebDocument, error) {
		fetches.Add(1)
		return domain.WebDocument{}, &domain.FetchError{
			Code:      domain.ErrorFetchTimeout,
			Retryable: true,
		}
	}), nil)
	f.seed(t)
	f.completed(t)
	run := f.read(t)
	f.content.mu.Lock()
	code := f.content.applied.GetErrorCode()
	f.content.mu.Unlock()
	if fetches.Load() != 3 || run.FetchAttempts() != 3 || code != pb.ProcessingErrorCode_PROCESSING_ERROR_CODE_FETCH_TIMEOUT {
		t.Fatal("fetch budget or terminal failure lost", fetches.Load(), run.FetchAttempts(), code)
	}
}

type (
	faultStore struct {
		base     workflow.Store
		failed   atomic.Bool
		notify   sync.Once
		rollback chan struct{}
	}
	faultTransaction struct {
		workflow.Transaction
		store *faultStore
	}
)

var errRollbackWorkflow = errors.New("rollback workflow fixture")

func (s *faultStore) WithinTransaction(
	ctx context.Context,
	fn func(context.Context, workflow.Transaction) error,
) error {
	err := s.base.WithinTransaction(ctx, func(ctx context.Context, tx workflow.Transaction) error {
		return fn(ctx, &faultTransaction{
			Transaction: tx,
			store:       s,
		})
	})
	if errors.Is(err, errRollbackWorkflow) {
		s.notify.Do(func() { close(s.rollback) })
	}
	return err
}

func (t *faultTransaction) CompleteJob(
	ctx context.Context,
	runID uuid.UUID,
	phase domain.Phase,
	execution domain.Execution,
) error {
	if phase == domain.PhaseExtract && t.store.failed.CompareAndSwap(false, true) {
		return errRollbackWorkflow
	}
	return t.Transaction.CompleteJob(ctx, runID, phase, execution)
}

func TestRealWorkerResultHandoffRollsBackTogether(t *testing.T) {
	f := newWorkflowFixture(t)
	store := &faultStore{
		base:     postgres.NewTxStore(f.repo, func(tx *postgres.Tx) workflow.Transaction { return tx }),
		rollback: make(chan struct{}),
	}
	f.start(t, fetchAdapter(func(context.Context, string) (domain.WebDocument, error) {
		return domain.WebDocument{
			FinalURL: "https://example.com/article",
			HTML:     f.html,
		}, nil
	}), store)
	f.seed(t)
	select {
	case <-store.rollback:
	case <-f.ctx.Done():
		t.Fatal("fault was not observed")
	}
	run := f.read(t)
	var results, deliveries int
	err := f.pool.QueryRow(
		f.ctx,
		`SELECT (SELECT count(*) FROM processing.results WHERE run_id=$1),(SELECT count(*) FROM processing.river_job WHERE args->>'run_id'=$2 AND queue='deliver')`,
		run.ID(),
		run.ID().String(),
	).Scan(&results, &deliveries)
	if err != nil || run.State() != domain.RunPending || results != 0 || deliveries != 0 {
		t.Fatal("partial result handoff escaped rollback", run.State(), results, deliveries, err)
	}
	f.completed(t)
}

func TestRealWorkerTakeoverRejectsLateResult(t *testing.T) {
	f := newWorkflowFixture(t)
	firstEntered, secondEntered := make(chan struct{}), make(chan struct{})
	firstRelease, secondRelease := make(chan struct{}), make(chan struct{})
	releaseFirst := sync.OnceFunc(func() { close(firstRelease) })
	releaseSecond := sync.OnceFunc(func() { close(secondRelease) })
	t.Cleanup(releaseFirst)
	t.Cleanup(releaseSecond)
	var fetches atomic.Int32
	fetch := fetchAdapter(func(ctx context.Context, _ string) (domain.WebDocument, error) {
		n := fetches.Add(1)
		if n == 1 {
			close(firstEntered)
			select {
			case <-firstRelease:
			case <-ctx.Done():
				return domain.WebDocument{}, ctx.Err()
			}
		}
		if n == 2 {
			close(secondEntered)
			select {
			case <-secondRelease:
			case <-ctx.Done():
				return domain.WebDocument{}, ctx.Err()
			}
		}
		return domain.WebDocument{
			FinalURL: "https://example.com/article",
			HTML:     f.html,
		}, nil
	})
	first := f.start(t, fetch, nil)
	f.seed(t)
	select {
	case <-firstEntered:
	case <-f.ctx.Done():
		t.Fatal("first worker did not fetch")
	}
	stopCtx, stop := context.WithTimeout(f.ctx, 30*time.Millisecond)
	defer stop()
	_ = first.Stop(stopCtx)
	run := f.read(t)
	now := time.Now().UTC()
	rescueParams := &riverdriver.JobRescueManyParams{
		ID:           []int64{run.ExtractJobID()},
		Error:        [][]byte{[]byte(`{"error":"takeover fixture"}`)},
		FinalizedAt:  []*time.Time{nil},
		ScheduledAt:  []time.Time{now},
		Schema:       "processing",
		State:        []string{"available"},
		StuckHorizon: now.Add(time.Hour),
	}
	_, err := riverpgxv5.New(f.pool).GetExecutor().JobRescueMany(f.ctx, rescueParams)
	if err != nil {
		t.Fatal(err)
	}
	f.start(t, fetch, nil)
	select {
	case <-secondEntered:
	case <-f.ctx.Done():
		t.Fatal("second worker did not reclaim")
	}
	releaseFirst()
	select {
	case <-first.Stopped():
	case <-f.ctx.Done():
		t.Fatal("old execution did not finish")
	}
	current := f.read(t)
	var state string
	var attempt int
	if err := f.pool.QueryRow(
		f.ctx,
		`SELECT state::text,attempt FROM processing.river_job WHERE id=$1`,
		run.ExtractJobID(),
	).Scan(&state, &attempt); err != nil ||
		state != "running" ||
		attempt != 2 ||
		current.ResultID() != uuid.Nil() {
		t.Fatal("old completion changed new native execution", state, attempt, err)
	}
	releaseSecond()
	f.completed(t)
	if fetches.Load() != 2 {
		t.Fatal("native report restarted newer work", fetches.Load())
	}
}

func TestRealWorkerImportsCompletedContentReceiptAfterRestore(t *testing.T) {
	f := newWorkflowFixture(t)
	receipt := &pb.ProcessingResultReceipt{
		ResultId:    uuid.New().String(),
		PayloadHash: make([]byte, 32),
		Outcome:     pb.ProcessingOutcome_PROCESSING_OUTCOME_READY,
	}
	f.content.receipts[f.run.ID().String()] = receipt
	var fetches atomic.Int32
	f.start(t, fetchAdapter(func(context.Context, string) (domain.WebDocument, error) {
		fetches.Add(1)
		return domain.WebDocument{}, errors.New("unexpected fetch")
	}), nil)
	f.seed(t)
	awaitCondition(t, f.ctx, func() bool {
		var state string
		err := f.pool.QueryRow(f.ctx, `SELECT state FROM processing.runs WHERE run_id=$1`, f.run.ID()).Scan(&state)
		return err == nil && state == "completed"
	})
	run := f.read(t)
	var payloads, completed int
	err := f.pool.QueryRow(
		f.ctx,
		`SELECT (SELECT count(*) FROM processing.results WHERE run_id=$1),(SELECT count(*) FROM processing.river_job WHERE args->>'run_id'=$2 AND state='completed')`,
		run.ID(),
		run.ID().String(),
	).Scan(&payloads, &completed)
	if err != nil ||
		run.ResultID().String() != receipt.ResultId ||
		run.ResultOutcome() != domain.OutcomeReady ||
		run.FetchAttempts() != 0 ||
		run.DeliveryAttempts() != 0 ||
		run.DeliveryJobID() != 0 ||
		payloads != 0 ||
		completed != 1 ||
		fetches.Load() != 0 {
		t.Fatal("restore receipt did not atomically finish extract without network work", err)
	}
}
