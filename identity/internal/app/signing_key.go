package app

import (
	"crypto/ed25519"
	"fmt"

	"github.com/horizoonn/relay/platform/pkg/security/accessjwt"

	"github.com/horizoonn/relay/identity/internal/config"
)

func newSigning(cfg config.SigningConfig) (*accessjwt.Issuer, *accessjwt.Verifier, error) {
	key, err := accessjwt.LoadPrivateKey(cfg.KeyFile)
	if err != nil {
		return nil, nil, fmt.Errorf("load Identity signing key: %w", err)
	}
	issuer, err := accessjwt.NewIssuer(cfg.KeyID, key)
	if err != nil {
		return nil, nil, fmt.Errorf("initialize access issuer: %w", err)
	}
	verifier, err := newAccessVerifier(cfg, key)
	if err != nil {
		return nil, nil, fmt.Errorf("initialize access verifier: %w", err)
	}
	return issuer, verifier, nil
}

func newAccessVerifier(
	cfg config.SigningConfig,
	private ed25519.PrivateKey,
) (*accessjwt.Verifier, error) {
	keys := map[string]ed25519.PublicKey{cfg.KeyID: private.Public().(ed25519.PublicKey)}
	for keyID, path := range cfg.PublicKeyFiles {
		public, err := accessjwt.LoadPublicKey(path)
		if err != nil {
			return nil, fmt.Errorf("load previous access public key: %w", err)
		}
		keys[keyID] = public
	}
	return accessjwt.NewVerifier(keys)
}
