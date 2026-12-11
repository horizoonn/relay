//go:build integration

package integration

import (
	"testing"
	"uuid"

	"github.com/horizoonn/relay/content/internal/domain"
	"github.com/horizoonn/relay/content/internal/usecase/processing"
	"github.com/horizoonn/relay/content/internal/usecase/search"
)

func TestAcceptedSearchRankingAndKeysetPagination(t *testing.T) {
	f, ctx := newProcessingRepositoryFixture(t)
	expected := make(map[uuid.UUID]search.MatchTier)
	for _, kind := range []string{
		"display_exact",
		"extracted_exact",
		"prefix",
		"substring",
		"text",
		"url",
		"description",
		"body",
	} {
		id := uuid.New()
		rawURL := "https://example.com/" + id.String()
		if kind == "url" {
			rawURL = "https://example.com/quartz/" + id.String()
		}
		source, err := domain.NewURLSource(rawURL)
		if kind == "text" {
			source, err = domain.NewTextSource("quartz")
		}
		if err != nil {
			t.Fatal(err)
		}
		item, err := domain.NewItem(id, f.item.OwnerID(), source, f.now)
		if err != nil {
			t.Fatal(err)
		}
		if kind == "display_exact" {
			if _, err = item.SetDisplayTitle("quartz", f.now); err != nil {
				t.Fatal(err)
			}
		}
		if created, err := f.repo.Create(ctx, item); err != nil || !created {
			t.Fatal(created, err)
		}
		tier := search.MatchTitleExact
		if kind == "text" {
			expected[id] = search.MatchTextExact
			continue
		}
		result := repositoryProcessingResult()
		result.Metadata.Title, result.Metadata.Description, result.PlainText = "Different accepted title", "quartz descriptions", "quartz articles"
		switch kind {
		case "display_exact":
		case "extracted_exact":
			result.Metadata.Title = "QUARTZ"
		case "prefix":
			result.Metadata.Title = "quartz notes"
			tier = search.MatchTitlePrefix
		case "substring":
			result.Metadata.Title = "notes about quartz"
			tier = search.MatchTitleSubstring
		case "url":
			tier = search.MatchURLSubstring
		case "description":
			result.Metadata.Description = "quartz descriptions"
			tier = search.MatchDescription
		case "body":
			result.Metadata.Description = "Unrelated description"
			result.PlainText = "quartz articles"
			tier = search.MatchBody
		}
		intent := processingIntentFixture(t, id, uuid.New(), f.now)
		if err := f.repo.CreateProcessingIntent(ctx, intent); err != nil {
			t.Fatal(err)
		}
		service := processing.NewInternalService(f.repo, f.repo, f.tx)
		attempt := domain.ProcessingAttempt{
			ItemID:     id,
			RunID:      intent.State().RunID,
			Generation: 1,
			Number:     1,
			Token:      uuid.New(),
			Phase:      domain.ProcessingDeliver,
		}
		if _, err := service.Begin(ctx, attempt); err != nil {
			t.Fatal(err)
		}
		command := processingApplyCommand(attempt)
		command.Completion.Result = result
		if _, err := service.Apply(ctx, command); err != nil {
			t.Fatal(err)
		}
		expected[id] = tier
	}
	params := search.Params{
		OwnerID: f.item.OwnerID(),
		Query:   "quartz",
		Limit:   2,
	}
	seen := make(map[uuid.UUID]bool)
	lastTier := search.MatchTitleExact
	for range len(expected) {
		page, err := f.repo.Search(ctx, params)
		if err != nil {
			t.Fatal(err)
		}
		for _, card := range page.Items {
			tier, exists := expected[card.ID]
			if !exists || seen[card.ID] || tier < lastTier {
				t.Fatal("Search duplicated or misranked accepted data", card.ID, tier, lastTier)
			}
			seen[card.ID], lastTier = true, tier
		}
		if page.Next == nil {
			break
		}
		if page.Next.Tier != lastTier {
			t.Fatal("cursor lost enrichment match tier", page.Next)
		}
		params.After = page.Next
	}
	if len(seen) != len(expected) {
		t.Fatal("keyset pagination omitted results", len(seen), len(expected))
	}
	short, err := f.repo.Search(ctx, search.Params{
		OwnerID: f.item.OwnerID(),
		Query:   "qu",
		Limit:   100,
	})
	if err != nil || len(short.Items) != 3 {
		t.Fatal("short query included body/description/source", short, err)
	}
	title, err := f.repo.Search(ctx, search.Params{
		OwnerID: f.item.OwnerID(),
		Query:   "Different accepted title",
		Limit:   100,
	})
	if err != nil || len(title.Items) != 4 {
		t.Fatal("accepted title hidden by user title", len(title.Items), err)
	}
}
