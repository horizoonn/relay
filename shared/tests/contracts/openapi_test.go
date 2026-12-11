package contracts_test

import (
	"bytes"
	"strings"
	"testing"

	contentapi "github.com/horizoonn/relay/shared/pkg/openapi/content/v1"
)

const enrichmentSummaryJSON = `{"run_id":"00000000-0000-0000-0000-000000000001","generation":1,"result_id":"00000000-0000-0000-0000-000000000002","metadata":{"title":"Article"},"coverage":{"metadata_available":true,"body_available":true,"text_truncated":false},"limitations":[],"extractor_version":"v1","processed_at":"2026-10-10T10:00:00Z"}`

func TestOpenAPIEnrichmentSeparatesBodyFromSummary(t *testing.T) {
	t.Parallel()
	detailJSON := strings.TrimSuffix(enrichmentSummaryJSON, "}") + `,"plain_text":"Article body"}`
	var detail contentapi.ItemEnrichment
	if err := detail.UnmarshalJSON([]byte(detailJSON)); err != nil {
		t.Fatal(err)
	}
	if err := detail.Validate(); err != nil {
		t.Fatal(err)
	}
	if value, ok := detail.PlainText.Get(); !ok || value != "Article body" {
		t.Fatal("detail lost body")
	}
	var summary contentapi.ItemEnrichmentSummary
	if err := summary.UnmarshalJSON([]byte(detailJSON)); err == nil {
		t.Fatal("summary accepted body")
	}
	if err := summary.UnmarshalJSON([]byte(enrichmentSummaryJSON)); err != nil {
		t.Fatal(err)
	}
	if err := summary.Validate(); err != nil {
		t.Fatal(err)
	}
	encoded, err := summary.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encoded, []byte("plain_text")) || bytes.Contains(encoded, []byte("Article body")) {
		t.Fatal("summary exposed body")
	}
}

func TestOpenAPIProcessingPendingNulls(t *testing.T) {
	t.Parallel()
	var pending contentapi.ItemProcessing
	const input = `{"run_id":"00000000-0000-0000-0000-000000000001","generation":1,"state":"pending","outcome":null,"limitations":[],"error_code":null}`
	if err := pending.UnmarshalJSON([]byte(input)); err != nil {
		t.Fatal(err)
	}
	if err := pending.Validate(); err != nil {
		t.Fatal(err)
	}
	if !pending.Outcome.IsNull() || !pending.ErrorCode.IsNull() {
		t.Fatal("pending nulls were lost")
	}
	encoded, err := pending.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"outcome":null`, `"error_code":null`, `"limitations":[]`} {
		if !bytes.Contains(encoded, []byte(field)) {
			t.Fatalf("missing %s", field)
		}
	}
}

func TestOpenAPIEnrichmentRejectsInvalidShape(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ name, input string }{
		{
			name:  "missing generation",
			input: strings.Replace(enrichmentSummaryJSON, `"generation":1,`, "", 1),
		},
		{
			name:  "unknown field",
			input: strings.TrimSuffix(enrichmentSummaryJSON, "}") + `,"source_url":"https://example.com"}`,
		},
		{
			name:  "invalid generation",
			input: strings.Replace(enrichmentSummaryJSON, `"generation":1`, `"generation":0`, 1),
		},
		{
			name:  "unknown limitation",
			input: strings.Replace(enrichmentSummaryJSON, `"limitations":[]`, `"limitations":["unknown"]`, 1),
		},
		{
			name:  "duplicate limitation",
			input: strings.Replace(enrichmentSummaryJSON, `"limitations":[]`, `"limitations":["parser_error","parser_error"]`, 1),
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var value contentapi.ItemEnrichmentSummary
			if err := value.UnmarshalJSON([]byte(tt.input)); err == nil && value.Validate() == nil {
				t.Fatal("invalid enrichment accepted")
			}
		})
	}
}
