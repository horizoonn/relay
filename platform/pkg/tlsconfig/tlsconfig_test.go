package tlsconfig

import "testing"

func TestLoadServerAndClientValidation(t *testing.T) {
	t.Parallel()
	cfg, enabled, err := LoadServer("", "", true)
	if err != nil || enabled || cfg != nil {
		t.Fatalf("expected (nil, false, nil), got (%v, %v, %v)", cfg, enabled, err)
	}
	if _, _, srvErr := LoadServer("", "", false); srvErr == nil {
		t.Fatal("expected error when TLS required without files")
	}
	if _, _, srvErr := LoadServer("cert.pem", "", true); srvErr == nil {
		t.Fatal("expected error on mismatched cert/key")
	}
	clientCfg, clientTLS, err := LoadClient("", "", true)
	if err != nil || clientTLS || clientCfg != nil {
		t.Fatalf("expected (nil, false, nil), got (%v, %v, %v)", clientCfg, clientTLS, err)
	}
	clientCfg, clientTLS, err = LoadClient("", "content.internal", false)
	if err != nil || !clientTLS || clientCfg == nil || clientCfg.ServerName != "content.internal" {
		t.Fatalf("unexpected client TLS config: %v, enabled=%v, err=%v", clientCfg, clientTLS, err)
	}
}
