//go:build component && workflow

package component

import (
	"context"
	"encoding/json/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
	"github.com/twmb/franz-go/pkg/kversion"
	"go.uber.org/zap"

	"github.com/horizoonn/relay/platform/pkg/postgres"
	"github.com/horizoonn/relay/platform/pkg/testutil"
	events "github.com/horizoonn/relay/shared/pkg/events/content/v1"

	"github.com/horizoonn/relay/content/internal/client/kafka"
	contentpg "github.com/horizoonn/relay/content/internal/repository/postgres"
	grpcserver "github.com/horizoonn/relay/content/internal/transport/grpc"
	processinggrpc "github.com/horizoonn/relay/content/internal/transport/grpc/processingv1"
	"github.com/horizoonn/relay/content/internal/usecase/outbox"
	"github.com/horizoonn/relay/content/internal/usecase/processing"
)

func TestCaptureProcessingWorkerBoundary(t *testing.T) {
	binary := buildProcessingWorker(t)
	f := newFixture(t)
	dsn, brokers := os.Getenv("RELAY_PROCESSING_TEST_DATABASE_URL"), os.Getenv("RELAY_PROCESSING_TEST_KAFKA_BROKERS")
	if brokers == "" {
		t.Fatal("RELAY_PROCESSING_TEST_KAFKA_BROKERS is required")
	}
	pool := testutil.OpenPool(t, "RELAY_PROCESSING_TEST_DATABASE_URL")
	var count int
	if err := pool.QueryRow(f.ctx, `SELECT count(*) FROM processing.runs`).Scan(&count); err != nil || count != 0 {
		t.Fatal("workflow requires a fresh Processing database", err)
	}
	tx := postgres.NewTxManager(f.pool)
	repo := newTestRepository(tx.Executor)
	address, token := serveWorkerContent(t, f, repo, tx)

	status, _, body := f.call(
		t,
		f.server,
		http.MethodPost,
		"/api/v1/items",
		`{"source_type":"url","url":"http://127.0.0.1/`+uuid.New().String()+`"}`,
		"application/json",
		"worker-boundary",
	)
	if status != http.StatusCreated {
		t.Fatal("Capture failed", status)
	}
	var captured struct {
		ItemID uuid.UUID `json:"item_id"`
	}
	if err := json.Unmarshal(body, &captured); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cleanProcessingWorker(t, pool, captured.ItemID) })
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		var state string
		var inbox, fetches, deliveries int
		diagnosticErr := pool.QueryRow(
			ctx,
			`SELECT COALESCE(max(state),'absent'),COALESCE(max(fetch_attempts),0),COALESCE(max(delivery_attempts),0),(SELECT count(*) FROM processing.inbox WHERE item_id=$1) FROM processing.runs WHERE item_id=$1`,
			captured.ItemID,
		).Scan(&state, &fetches, &deliveries, &inbox)
		t.Logf(
			"Processing state=%s fetches=%d deliveries=%d inbox=%d diagnostic_error=%v",
			state,
			fetches,
			deliveries,
			inbox,
			diagnosticErr,
		)
	})
	startProcessingWorker(t, binary, dsn, brokers, address, token)
	publisher, err := kafka.NewPublisher(strings.Split(brokers, ","))
	if err != nil {
		t.Fatal(err)
	}
	defer publisher.Close()
	if err = outbox.NewService(repo, publisher).PublishBatch(f.ctx); err != nil {
		t.Fatal("publish captured intent", err)
	}
	if err = f.pool.QueryRow(
		f.ctx,
		`SELECT count(*) FROM content.outbox WHERE aggregate_id=$1 AND published_at IS NOT NULL`,
		captured.ItemID,
	).Scan(&count); err != nil ||
		count != 1 {
		t.Fatal("captured intent was not broker-acknowledged", count, err)
	}
	waitWorkerBoundary(t, f.ctx, func() bool {
		status, _, body = f.call(t, f.server, http.MethodGet, "/api/v1/items/"+captured.ItemID.String(), "", "", "")
		var observed struct {
			Processing struct {
				State     string `json:"state"`
				ErrorCode string `json:"error_code"`
			} `json:"processing"`
		}
		if err = json.Unmarshal(body, &observed); err != nil {
			t.Fatal(err)
		}
		if observed.Processing.State == "failed" && observed.Processing.ErrorCode != "blocked_destination" {
			t.Fatal("unexpected terminal processing code", observed.Processing.ErrorCode)
		}
		return status == http.StatusOK &&
			observed.Processing.State == "failed" &&
			observed.Processing.ErrorCode == "blocked_destination"
	})
	waitWorkerBoundary(t, f.ctx, func() bool {
		var state, outcome string
		var fetches, deliveries, payloads, jobs int
		err = pool.QueryRow(f.ctx, `
			SELECT state, result_outcome, fetch_attempts, delivery_attempts,
				(SELECT count(*) FROM processing.results WHERE run_id = r.run_id),
				(SELECT count(*) FROM processing.river_job
					WHERE id IN (r.extract_job_id, r.delivery_job_id) AND state = 'completed')
			FROM processing.runs r
			WHERE item_id = $1
		`, captured.ItemID).Scan(&state, &outcome, &fetches, &deliveries, &payloads, &jobs)
		return err == nil &&
			state == "completed" &&
			outcome == "failed" &&
			fetches == 1 &&
			deliveries == 1 &&
			payloads == 0 &&
			jobs == 2
	})
	waitWorkerCommit(t, f.ctx, brokers, captured.ItemID)
}

func buildProcessingWorker(t *testing.T) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "processing")
	command := exec.CommandContext(t.Context(), "go", "build", "-race", "-o", binary, "./cmd/processing")
	command.Dir = filepath.Join("..", "..", "..", "processing")
	command.Env = append(os.Environ(), "GOWORK=off")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatal("build Processing executable", err, string(output))
	}
	return binary
}

func serveWorkerContent(
	t *testing.T,
	f *fixture,
	repo *contentpg.Repository,
	tx *postgres.TxManager,
) (string, string) {
	t.Helper()
	token := uuid.New().String()
	server, err := grpcserver.NewServer(grpcserver.Options{
		Services:        []grpcserver.ServicePolicy{processinggrpc.Policy(token)},
		AllowInsecure:   true,
		RequestTimeout:  5 * time.Second,
		MaxRecvMsgBytes: processinggrpc.MaxRecvMsgBytes,
		MaxSendMsgBytes: processinggrpc.MaxSendMsgBytes,
	}, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	if err = processinggrpc.Register(server, processinggrpc.NewHandler(processing.NewInternalService(repo, repo, tx))); err != nil {
		t.Fatal(err)
	}
	listener, err := (&net.ListenConfig{}).Listen(f.ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() {
		server.Stop()
		_ = listener.Close()
		if serveErr := <-done; serveErr != nil {
			t.Error(serveErr)
		}
	})
	return listener.Addr().String(), token
}

func startProcessingWorker(
	t *testing.T,
	binary, dsn, brokers, address, token string,
	overrides ...string,
) func() {
	t.Helper()
	parsed, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal("parse isolated Processing database")
	}
	db := parsed.ConnConfig
	processCtx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	t.Cleanup(cancel)
	command := exec.CommandContext(processCtx, binary)
	command.Env = append(
		os.Environ(),
		"PROCESSING_DB_HOST="+db.Host,
		"PROCESSING_DB_PORT="+strconv.Itoa(int(db.Port)),
		"PROCESSING_DB="+db.Database,
		"PROCESSING_APP_USER="+db.User,
		"PROCESSING_APP_PASSWORD="+db.Password,
		"PROCESSING_DB_SSLMODE=disable",
		"PROCESSING_KAFKA_BROKERS="+brokers,
		"PROCESSING_WORKERS_ENABLED=true",
		"PROCESSING_CONTENT_GRPC_ADDR="+address,
		"PROCESSING_CONTENT_GRPC_TOKEN="+token,
		"PROCESSING_CONTENT_GRPC_ALLOW_INSECURE=true",
		"PROCESSING_CONTENT_GRPC_CA_FILE=",
		"PROCESSING_CONTENT_GRPC_SERVER_NAME=",
		"PROCESSING_RECONCILIATION_ENABLED=false",
		"PROCESSING_HTTP_ADDR=127.0.0.1:0",
	)
	command.Env = append(command.Env, overrides...)
	if err = command.Start(); err != nil {
		t.Fatal("start Processing executable", err)
	}
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	stop := sync.OnceFunc(func() {
		_ = command.Process.Signal(syscall.SIGTERM)
		select {
		case stopErr := <-done:
			if stopErr != nil {
				t.Error("Processing failed to stop cleanly", stopErr)
			}
		case <-time.After(15 * time.Second):
			_ = command.Process.Kill()
			<-done
			t.Error("Processing shutdown exceeded deadline")
		}
	})
	t.Cleanup(stop)
	return stop
}

func waitWorkerBoundary(t *testing.T, ctx context.Context, ready func() bool) {
	t.Helper()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for !ready() {
		select {
		case <-ctx.Done():
			t.Fatal("worker boundary condition not observed before deadline")
		case <-ticker.C:
		}
	}
}

func waitWorkerCommit(t *testing.T, ctx context.Context, brokers string, itemID uuid.UUID) {
	t.Helper()
	versions := kversion.Stable()
	versions.SetMaxKeyVersion(9, 7)
	client, err := kgo.NewClient(
		kgo.SeedBrokers(strings.Split(brokers, ",")...),
		kgo.MaxVersions(versions),
		kgo.ConsumeTopics(events.ProcessingTopic),
		kgo.ConsumerGroup("worker-observer-"+uuid.New().String()),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
		kgo.DisableAutoCommit(),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	var record *kgo.Record
	for record == nil {
		fetches := client.PollRecords(ctx, 100)
		if ctx.Err() != nil || len(fetches.Errors()) > 0 {
			t.Fatal("published workflow record not observed")
		}
		for _, r := range fetches.Records() {
			if string(r.Key) == itemID.String() {
				record = r
				break
			}
		}
	}
	waitWorkerBoundary(t, ctx, func() bool {
		request := kmsg.NewPtrOffsetFetchRequest()
		request.Group = "processing-v1"
		request.Topics = []kmsg.OffsetFetchRequestTopic{{
			Topic:      events.ProcessingTopic,
			Partitions: []int32{record.Partition},
		}}
		response, requestErr := request.RequestWith(ctx, client)
		if requestErr != nil || response.ErrorCode != 0 {
			return false
		}
		for _, topic := range response.Topics {
			for _, partition := range topic.Partitions {
				if partition.ErrorCode == 0 && partition.Partition == record.Partition && partition.Offset >= record.Offset+1 {
					return true
				}
			}
		}
		return false
	})
}

func cleanProcessingWorker(t *testing.T, pool *pgxpool.Pool, itemID uuid.UUID) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, query := range []string{
		`DELETE FROM processing.river_job WHERE id IN (SELECT extract_job_id FROM processing.runs WHERE item_id=$1 UNION SELECT delivery_job_id FROM processing.runs WHERE item_id=$1)`,
		`DELETE FROM processing.inbox WHERE item_id=$1`,
		`DELETE FROM processing.runs WHERE item_id=$1`,
		`DELETE FROM processing.cancellations WHERE item_id=$1`,
	} {
		if _, err := pool.Exec(ctx, query, itemID); err != nil {
			t.Error("clean Processing fixture", err)
		}
	}
}
