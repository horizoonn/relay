//go:build integration

package integration

import (
	"context"
	"errors"
	"testing"
	"time"
	"uuid"

	"github.com/horizoonn/relay/content/internal/domain"
	"github.com/horizoonn/relay/content/internal/usecase/search"
)

func TestAcceptedSearchKeepsFieldAndLanguageBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, description, body, query string
		match                          bool
	}{
		{
			name:        "split fields",
			description: "amber",
			body:        "cobalt",
			query:       "amber cobalt",
			match:       false,
		},
		{
			name:        "mixed language terms",
			description: "neutral",
			body:        "running машины",
			query:       "runs машина",
			match:       true,
		},
		{
			name:        "russian stemming",
			description: "neutral",
			body:        "машины",
			query:       "машина",
			match:       true,
		},
		{
			name:        "english stemming",
			description: "neutral",
			body:        "running workers",
			query:       "runs worker",
			match:       true,
		},
		{
			name:        "simple identifiers",
			description: "neutral",
			body:        "HTTPTransport GRPCHandler",
			query:       "httptransport grpchandler",
			match:       true,
		},
		{
			name:        "all terms required",
			description: "neutral",
			body:        "amber",
			query:       "amber cobalt",
			match:       false,
		},
		{
			name:        "punctuation",
			description: "neutral",
			body:        "amber",
			query:       "!!!",
			match:       false,
		},
		{
			name:        "empty language query",
			description: "neutral",
			body:        "amber",
			query:       "the",
			match:       false,
		},
		{
			name:        "short query",
			description: "neutral",
			body:        "amber",
			query:       "am",
			match:       false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, ctx := newProcessingRepositoryFixture(t)
			result := repositoryProcessingResult()
			result.Metadata.Title = "Saved card"
			result.Metadata.Description = tc.description
			result.PlainText = tc.body
			completeReadFixture(t, ctx, f, result, nil)
			page, err := f.repo.Search(ctx, search.Params{
				OwnerID: f.item.OwnerID(),
				Query:   tc.query,
				Limit:   20,
			})
			if err != nil || (len(page.Items) == 1) != tc.match {
				t.Fatal("accepted search semantics changed", len(page.Items), tc.match, err)
			}
			foreign, err := f.repo.Search(ctx, search.Params{
				OwnerID: uuid.New(),
				Query:   tc.query,
				Limit:   20,
			})
			if err != nil || len(foreign.Items) != 0 {
				t.Fatal("foreign accepted text was exposed", foreign, err)
			}
		})
	}
}

func TestAcceptedSearchProjectionFollowsSnapshotWrites(t *testing.T) {
	f, ctx := newProcessingRepositoryFixture(t)
	result := repositoryProcessingResult()
	result.Metadata.Title = "Saved card"
	result.Metadata.Description = "oldamber"
	result.PlainText = "oldcobalt"
	snapshot := completeReadFixture(t, ctx, f, result, nil)
	assertMatch := func(query string, want bool) {
		t.Helper()
		page, err := f.repo.Search(ctx, search.Params{
			OwnerID: f.item.OwnerID(),
			Query:   query,
			Limit:   20,
		})
		if err != nil || (len(page.Items) == 1) != want {
			t.Fatal(query, len(page.Items), want, err)
		}
	}
	assertMatch("oldamber", true)
	assertMatch("oldcobalt", true)
	result.Metadata.Description = "newamber"
	result.PlainText = "newcobalt"
	next, err := domain.NewEnrichmentSnapshot(f.item.ID(), uuid.New(), 2, uuid.New(), result, f.now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	injected := context.Canceled
	err = f.tx.WithinTransaction(ctx, func(ctx context.Context) error {
		if saveErr := f.repo.SaveEnrichmentSnapshot(ctx, next); saveErr != nil {
			return saveErr
		}
		return injected
	})
	if !errors.Is(err, injected) {
		t.Fatal(err)
	}
	assertMatch("oldamber", true)
	assertMatch("newcobalt", false)
	if err := f.repo.SaveEnrichmentSnapshot(ctx, next); err != nil {
		t.Fatal(err)
	}
	assertMatch("oldamber", false)
	assertMatch("oldcobalt", false)
	assertMatch("newamber", true)
	assertMatch("newcobalt", true)
	if _, err := f.pool.Exec(ctx, `DELETE FROM content.items WHERE id=$1`, snapshot.ItemID); err != nil {
		t.Fatal(err)
	}
	assertMatch("newcobalt", false)
}
