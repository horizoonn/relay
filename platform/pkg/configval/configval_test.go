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
	brokers, err := HostPorts("a:9092, b:9093")
	if err != nil || len(brokers) != 2 || brokers[1] != "b:9093" {
		t.Fatalf("unexpected brokers: %v, err=%v", brokers, err)
	}
	if _, err := HostPorts(""); err == nil {
		t.Fatal("expected empty broker list error")
	}
	if err := HTTPSOrigin("https://relay.example:8443"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"http://relay.example", "https://relay.example/", "https://u@relay.example", "https://relay.example?a=1"} {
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
