package contentv1_test

import (
	"encoding/json/v2"
	"errors"
	"os"
	"strings"
	"testing"

	events "github.com/horizoonn/relay/shared/pkg/events/content/v1"
)

func TestEventFixturesAndPrivacy(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		decode func([]byte) error
	}{
		{
			name: "processing-requested",
			decode: func(data []byte) error {
				event, err := events.DecodeProcessingRequested(data)
				if err != nil {
					return err
				}
				return event.Validate()
			},
		},
		{
			name: "processing-completed",
			decode: func(data []byte) error {
				event, err := events.DecodeProcessingCompleted(data)
				if err != nil {
					return err
				}
				return event.Validate()
			},
		},
		{
			name: "item-enriched",
			decode: func(data []byte) error {
				event, err := events.DecodeItemEnriched(data)
				if err != nil {
					return err
				}
				return event.Validate()
			},
		},
		{
			name: "item-deleted",
			decode: func(data []byte) error {
				event, err := events.DecodeItemDeleted(data)
				if err != nil {
					return err
				}
				return event.Validate()
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			data, readErr := os.ReadFile("../../../../events/content/v1/examples/" + tt.name + ".json")
			if readErr != nil {
				t.Fatal(readErr)
			}
			if decodeErr := tt.decode(data); decodeErr != nil {
				t.Fatal(decodeErr)
			}
			var object map[string]any
			if unmarshalErr := json.Unmarshal(data, &object); unmarshalErr != nil {
				t.Fatal(unmarshalErr)
			}
			for _, field := range []string{"url", "original_url", "plain_text", "owner_id", "credentials"} {
				object[field] = "must never cross this boundary"
				encoded, marshalErr := json.Marshal(object)
				if marshalErr != nil {
					t.Fatal(marshalErr)
				}
				if decodeErr := tt.decode(encoded); !errors.Is(decodeErr, events.ErrInvalidEvent) {
					t.Fatalf("accepted private field %q: %v", field, decodeErr)
				}
				delete(object, field)
			}
			object["traceparent"] = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
			additive, additiveErr := json.Marshal(object)
			if additiveErr != nil {
				t.Fatal(additiveErr)
			}
			if decodeErr := tt.decode(additive); decodeErr != nil {
				t.Fatalf("rejected additive optional field: %v", decodeErr)
			}
			delete(object, "traceparent")
			object["correlation_id"] = strings.Repeat("я", 64)
			atLimit, marshalErr := json.Marshal(object)
			if marshalErr != nil {
				t.Fatal(marshalErr)
			}
			if decodeErr := tt.decode(atLimit); decodeErr != nil {
				t.Fatalf("rejected 128-byte correlation ID: %v", decodeErr)
			}
			object["correlation_id"] = strings.Repeat("я", 65)
			overLimit, marshalErr := json.Marshal(object)
			if marshalErr != nil {
				t.Fatal(marshalErr)
			}
			if decodeErr := tt.decode(overLimit); !errors.Is(decodeErr, events.ErrInvalidEvent) {
				t.Fatalf("accepted 130-byte correlation ID: %v", decodeErr)
			}
			object["correlation_id"] = "request"
			for _, field := range []string{
				"event_id",
				"event_type",
				"schema_version",
				"occurred_at",
				"item_id",
				"item_version",
				"correlation_id",
			} {
				value := object[field]
				delete(object, field)
				encoded, err := json.Marshal(object)
				if err != nil {
					t.Fatal(err)
				}
				if err := tt.decode(encoded); !errors.Is(err, events.ErrInvalidEvent) {
					t.Fatalf("accepted missing %q: %v", field, err)
				}
				object[field] = value
			}
		})
	}
}

func TestProcessingRequestedValidationAndRoundTrip(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("../../../../events/content/v1/examples/processing-requested.json")
	if err != nil {
		t.Fatal(err)
	}
	event, err := events.DecodeProcessingRequested(data)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := events.DecodeProcessingRequested(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if replayed != event {
		t.Fatal("event changed after JSON round trip")
	}
	for _, tt := range []struct {
		name   string
		change func(*events.ProcessingRequested)
	}{
		{
			name:   "version",
			change: func(e *events.ProcessingRequested) { e.SchemaVersion = 2 },
		},
		{
			name:   "generation",
			change: func(e *events.ProcessingRequested) { e.Generation = 0 },
		},
		{
			name:   "item version",
			change: func(e *events.ProcessingRequested) { e.ItemVersion = -1 },
		},
		{
			name:   "operation",
			change: func(e *events.ProcessingRequested) { e.Operation = "ocr" },
		},
		{
			name:   "correlation trailing newline",
			change: func(e *events.ProcessingRequested) { e.CorrelationID = "request\n" },
		},
		{
			name:   "correlation newline",
			change: func(e *events.ProcessingRequested) { e.CorrelationID = "request\nsecret" },
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			changed := event
			tt.change(&changed)
			if !errors.Is(changed.Validate(), events.ErrInvalidEvent) {
				t.Fatal("invalid event accepted")
			}
		})
	}
}

func TestItemEnrichedOutcomeDecisionPairs(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("../../../../events/content/v1/examples/item-enriched.json")
	if err != nil {
		t.Fatal(err)
	}
	event, err := events.DecodeItemEnriched(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		outcome, decision string
		valid             bool
	}{
		{
			outcome:  "ready",
			decision: "accepted",
			valid:    true,
		},
		{
			outcome:  "ready",
			decision: "retained",
			valid:    true,
		},
		{
			outcome:  "ready",
			decision: "none",
			valid:    false,
		},
		{
			outcome:  "failed",
			decision: "accepted",
			valid:    false,
		},
		{
			outcome:  "failed",
			decision: "retained",
			valid:    true,
		},
		{
			outcome:  "failed",
			decision: "none",
			valid:    true,
		},
		{
			outcome:  "partial",
			decision: "accepted",
			valid:    false,
		},
		{
			outcome:  "ready",
			decision: "unknown",
			valid:    false,
		},
	} {
		t.Run(tt.outcome+"/"+tt.decision, func(t *testing.T) {
			t.Parallel()
			changed := event
			changed.Outcome, changed.SnapshotDecision = tt.outcome, tt.decision
			err := changed.Validate()
			if (err == nil) != tt.valid {
				t.Fatalf("Validate() = %v", err)
			}
		})
	}
}

func TestEventSchemaAndDTOFieldsAgree(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"processing-requested", "processing-completed", "item-enriched", "item-deleted"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			folder := "../../../../events/content/v1/"
			data, err := os.ReadFile(folder + "examples/" + name + ".json")
			if err != nil {
				t.Fatal(err)
			}
			var dto any
			switch name {
			case "processing-requested":
				dto, err = events.DecodeProcessingRequested(data)
			case "processing-completed":
				dto, err = events.DecodeProcessingCompleted(data)
			case "item-enriched":
				dto, err = events.DecodeItemEnriched(data)
			case "item-deleted":
				dto, err = events.DecodeItemDeleted(data)
			}
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(dto)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]any
			if decodeErr := json.Unmarshal(encoded, &fields); decodeErr != nil {
				t.Fatal(decodeErr)
			}
			schemaData, err := os.ReadFile(folder + name + ".schema.json")
			if err != nil {
				t.Fatal(err)
			}
			var schema struct {
				AdditionalProperties bool     `json:"additionalProperties"`
				Required             []string `json:"required"`
				Properties           map[string]struct {
					Const any `json:"const"`
				} `json:"properties"`
			}
			if err := json.Unmarshal(schemaData, &schema); err != nil {
				t.Fatal(err)
			}
			if schema.AdditionalProperties || len(fields) != len(schema.Properties) || len(fields) != len(schema.Required) {
				t.Fatal("schema permits fields outside the technical DTO or misses required members")
			}
			for _, field := range schema.Required {
				if _, ok := fields[field]; !ok {
					t.Fatalf("schema requires absent DTO field %q", field)
				}
				if _, ok := schema.Properties[field]; !ok {
					t.Fatalf("required member %q has no schema", field)
				}
			}
			if schema.Properties["event_type"].Const != fields["event_type"] ||
				schema.Properties["schema_version"].Const != fields["schema_version"] {
				t.Fatal("schema identity differs from DTO")
			}
		})
	}
}
