package httpmiddleware

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
)

const (
	AccessCookieName  = "__Host-relay_access"
	RefreshCookieName = "__Secure-relay_refresh"
	CSRFCookieName    = "__Host-relay_csrf"
)

func ValidateCSRF(
	r *http.Request,
	allowedOrigin string,
	headerToken string,
	expectedHash [32]byte,
) bool {
	if r == nil {
		return false
	}
	cookies := r.CookiesNamed(CSRFCookieName)
	if len(r.Header.Values("Origin")) != 1 || r.Header.Get("Origin") != allowedOrigin ||
		len(r.Header.Values("X-CSRF-Token")) != 1 || len(cookies) != 1 ||
		len(headerToken) != 43 ||
		subtle.ConstantTimeCompare([]byte(cookies[0].Value), []byte(headerToken)) != 1 {
		return false
	}
	hash := sha256.Sum256([]byte(headerToken))
	return subtle.ConstantTimeCompare(hash[:], expectedHash[:]) == 1
}
