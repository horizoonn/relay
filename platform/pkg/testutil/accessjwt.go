package testutil

import (
	"crypto/ed25519"
	"testing"

	"github.com/horizoonn/relay/platform/pkg/security/accessjwt"
)

func NewAccessJWT(t *testing.T, keyID string) (*accessjwt.Issuer, *accessjwt.Verifier) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("generate Ed25519 keypair: %v", err)
	}
	issuer, err := accessjwt.NewIssuer(keyID, private)
	if err != nil {
		t.Fatalf("create access JWT issuer: %v", err)
	}
	verifier, err := accessjwt.NewVerifier(map[string]ed25519.PublicKey{keyID: public})
	if err != nil {
		t.Fatalf("create access JWT verifier: %v", err)
	}
	return issuer, verifier
}
