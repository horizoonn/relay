package tlsconfig

import "testing"

func TestLoadServerAndClientValidation(t *testing.T) {
	t.Parallel()
	cfg, err := LoadServer("", "", true)
	if err != nil || cfg != nil {
		t.Fatalf("expected (nil, nil), got (%v, %v)", cfg, err)
	}
	if _, srvErr := LoadServer("", "", false); srvErr == nil {
		t.Fatal("expected error when TLS required without files")
	}
	if _, srvErr := LoadServer("cert.pem", "", true); srvErr == nil {
		t.Fatal("expected error on mismatched cert/key")
	}
	clientCfg, err := LoadClient("", "", true)
	if err != nil || clientCfg != nil {
		t.Fatalf("expected (nil, nil), got (%v, %v)", clientCfg, err)
	}
	clientCfg, err = LoadClient("", "content.internal", false)
	if err != nil || clientCfg == nil || clientCfg.ServerName != "content.internal" {
		t.Fatalf("unexpected client TLS config: %v, err=%v", clientCfg, err)
	}
}
