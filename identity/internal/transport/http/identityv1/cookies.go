package identityv1

import (
	"net/http"
	"time"

	"github.com/horizoonn/relay/platform/pkg/httpmiddleware"
)

const (
	accessCookieName  = httpmiddleware.AccessCookieName
	refreshCookieName = httpmiddleware.RefreshCookieName
	csrfCookieName    = httpmiddleware.CSRFCookieName
)

type cookieSpec struct {
	name     string
	path     string
	httpOnly bool
}

var (
	accessCookieSpec  = cookieSpec{name: accessCookieName, path: "/", httpOnly: true}
	refreshCookieSpec = cookieSpec{name: refreshCookieName, path: "/api/v1/auth", httpOnly: true}
	csrfCookieSpec    = cookieSpec{name: csrfCookieName, path: "/", httpOnly: false}
)

func formatCookie(spec cookieSpec, value string, maxAge int, expires time.Time) string {
	return (&http.Cookie{ //nolint:gosec // CSRF cookie is intentionally JS-readable; auth cookies set HttpOnly=true.
		Name:     spec.name,
		Value:    value,
		Path:     spec.path,
		Secure:   true,
		HttpOnly: spec.httpOnly,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   maxAge,
		Expires:  expires,
	}).String()
}

func sessionCookies(
	access string,
	refresh string,
	csrf string,
	accessExpiry time.Time,
	sessionExpiry time.Time,
) []string {
	now := time.Now().UTC()
	accessMaxAge := max(1, int(accessExpiry.Sub(now).Seconds()))
	sessionMaxAge := max(1, int(sessionExpiry.Sub(now).Seconds()))
	return []string{
		formatCookie(accessCookieSpec, access, accessMaxAge, accessExpiry),
		formatCookie(refreshCookieSpec, refresh, sessionMaxAge, sessionExpiry),
		formatCookie(csrfCookieSpec, csrf, sessionMaxAge, sessionExpiry),
	}
}

func clearSessionCookies() []string {
	expired := time.Unix(1, 0)
	return []string{
		formatCookie(accessCookieSpec, "", -1, expired),
		formatCookie(refreshCookieSpec, "", -1, expired),
		formatCookie(csrfCookieSpec, "", -1, expired),
	}
}
