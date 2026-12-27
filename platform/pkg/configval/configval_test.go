package configval

import (
	"strings"
	"testing"
)

func TestValidators(t *testing.T) {
	t.Parallel()
	if err := ListenAddr(":8080"); err != nil {
		t.Fatal(err)
	}
	if err := ListenAddr("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	if err := ListenAddr("invalid"); err == nil {
		t.Fatal("expected invalid listen addr error")
	}
	if err := HostPort("localhost:9092"); err != nil {
		t.Fatal(err)
	}
	if err := HostPort(":9092"); err == nil {
		t.Fatal("expected missing host error")
	}
	if err := HostPort("localhost:0"); err == nil {
		t.Fatal("expected port 0 error")
	}
	if err := KafkaBrokers([]string{"a:9092", "[::1]:9093"}, true); err != nil {
		t.Fatalf("unexpected KafkaBrokers error: %v", err)
	}
	if err := KafkaBrokers(nil, false); err != nil {
		t.Fatalf("unexpected optional KafkaBrokers error: %v", err)
	}
	if err := KafkaBrokers(nil, true); err == nil {
		t.Fatal("expected required empty broker list error")
	}
	for _, bad := range [][]string{
		{" a:9092"},
		{"user@kafka:9092"},
		{"kafka:0"},
		{"kafka"},
	} {
		if err := KafkaBrokers(bad, true); err == nil {
			t.Fatalf("expected KafkaBrokers error for %v", bad)
		}
	}
	for _, good := range []string{
		"https://relay.example",
		"https://relay.example:8443",
		"https://relay.example:1",
		"https://relay.example:65535",
		"https://[::1]:8443",
	} {
		if err := HTTPSOrigin(good); err != nil {
			t.Fatalf("unexpected HTTPSOrigin error for %q: %v", good, err)
		}
	}
	for _, bad := range []string{
		"",
		"http://relay.example",
		"https://relay.example/",
		"https://u@relay.example",
		"https://relay.example?a=1",
		"https://relay.example#frag",
		"https://relay.example:",
		"https://[::1]:",
		"https://*.relay.example",
		"https://*",
		"https://relay.example:0",
		"https://relay.example:65536",
		"https://relay.example:08443",
		"https://relay.example:abc",
	} {
		if err := HTTPSOrigin(bad); err == nil {
			t.Fatalf("expected HTTPSOrigin error for %q", bad)
		}
	}
	if err := ServiceToken(strings.Repeat("a", 32)); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"short", strings.Repeat("a", 513), strings.Repeat("a", 31) + " "} {
		if err := ServiceToken(bad); err == nil {
			t.Fatalf("expected ServiceToken error for %q", bad)
		}
	}
}
