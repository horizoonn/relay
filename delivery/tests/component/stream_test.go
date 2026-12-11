//go:build component

package component

import (
	"bufio"
	"context"
	"crypto/sha256"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
	"uuid"

	"github.com/horizoonn/relay/delivery/internal/domain"
)

func TestEventStreamExpiryAndPendingRecovery(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	f := newHTTPFixture(ctx, t)
	owner := uuid.New()
	cleanupOwner(t, f.pool, owner)
	client, err := f.service.Register(ctx, owner, "Laptop")
	if err != nil {
		t.Fatal(err)
	}
	repo := f.repo
	server := httptest.NewServer(f.handler)
	defer server.Close()

	issuedAt := time.Now()
	token, err := f.issuer.Issue(owner, uuid.New(), sha256.Sum256([]byte("csrf")), issuedAt.Add(7*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	path := server.URL + "/api/v1/delivery/clients/" + client.ID.String() + "/events"
	stream, err := http.NewRequestWithContext(ctx, http.MethodGet, path, nil)
	if err != nil {
		t.Fatal(err)
	}
	stream.AddCookie(&http.Cookie{
		Name:  "__Host-relay_access",
		Value: token.Raw,
	})
	response, err := server.Client().Do(stream)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("unexpected response: %s %v", response.Status, response.Header)
	}
	body := bufio.NewReader(response.Body)
	initial, err := body.ReadString('\n')
	if err != nil || initial != ": connected\n" {
		t.Fatalf("initial frame = %q, err = %v", initial, err)
	}
	if _, readErr := body.ReadString('\n'); readErr != nil {
		t.Fatal(readErr)
	}

	now := time.Now()
	for _, createdAt := range []time.Time{now, now.Add(-time.Minute)} {
		row := domain.Delivery{
			ID:        uuid.New(),
			ItemID:    uuid.New(),
			State:     domain.Pending,
			CreatedAt: createdAt,
		}
		if insertErr := repo.Insert(ctx, owner, client.ID, row); insertErr != nil {
			t.Fatal(insertErr)
		}
		readPendingFrame(t, body, row.ID)
	}
	tail, err := io.ReadAll(body)
	if err != nil || len(tail) != 0 {
		t.Fatalf("expiry tail = %q, err = %v", tail, err)
	}
	// JWT expiry has wall-clock precision. Measure the stream lifetime on the monotonic clock.
	wantLifetime := token.ExpiresAt.Sub(issuedAt)
	if lifetime := time.Since(issuedAt); lifetime < wantLifetime || lifetime > wantLifetime+time.Second {
		t.Fatalf("stream lifetime = %v, access lifetime = %v", lifetime, wantLifetime)
	}
}

func readPendingFrame(t *testing.T, body *bufio.Reader, id uuid.UUID) {
	t.Helper()
	for _, want := range []string{
		"event: delivery_pending\n",
		"data: {\"delivery_id\":\"" + id.String() + "\"}\n",
		"\n",
	} {
		line, err := body.ReadString('\n')
		if err != nil || line != want {
			t.Fatalf("pending frame line = %q, want %q, err = %v", line, want, err)
		}
	}
}
