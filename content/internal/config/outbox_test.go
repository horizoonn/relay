package config

import "testing"

func TestOutboxSubscriptionValidation(t *testing.T) {
	t.Parallel()
	if err := (OutboxConfig{}).validate(); err != nil {
		t.Fatal(err)
	}
	for _, brokers := range [][]string{
		nil,
		{"kafka"},
		{"kafka:0"},
		{"kafka:65536"},
		{"https://secret@kafka:9092"},
		{" kafka:9092"},
	} {
		if err := (OutboxConfig{
			Enabled: true,
			Brokers: brokers,
		}).validate(); err == nil {
			t.Fatalf("accepted %v", brokers)
		}
	}
	if err := (OutboxConfig{
		Enabled: true,
		Brokers: []string{"kafka:29092", "[::1]:9092"},
	}).validate(); err != nil {
		t.Fatal(err)
	}
}

func TestPendingRepublishRequiresPublisher(t *testing.T) {
	t.Parallel()
	if (OutboxConfig{RepublishEnabled: true}).validate() == nil {
		t.Fatal("republish enabled without publisher")
	}
	if err := (OutboxConfig{
		Enabled:          true,
		RepublishEnabled: true,
		Brokers:          []string{"kafka:29092"},
	}).validate(); err != nil {
		t.Fatal(err)
	}
}
