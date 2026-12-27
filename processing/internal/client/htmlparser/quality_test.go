package htmlparser

import (
	"strings"
	"testing"

	"github.com/horizoonn/relay/processing/internal/domain"
)

func TestPasswordlessAuthenticationScreensAreNotUsefulCards(t *testing.T) {
	t.Parallel()
	for _, source := range []string{
		`<title>Sign in</title><meta name="description" content="Sign in to continue"><main><h1>Sign in</h1><form action="/oauth/google"><button>Continue with Google</button></form></main>`,
		`<title>Войти</title><meta name="description" content="Вход"><main><a href="/sso">Войти через Google</a></main>`,
		`<title>Sign in</title><form><input type="EMAIL"><button>Send a sign-in link</button></form>`,
		`<title>Enter verification code</title><meta name="description" content="Check your email"><form><input autocomplete="ONE-TIME-CODE"></form>`,
		`<title>Login</title><form action="https://accounts.example.com/oauth2/authorize"><button>Authenticate</button></form>`,
	} {
		result := parseSource(t, source)
		if result.Outcome != domain.OutcomeFailed ||
			result.ErrorCode != domain.ErrorNoUsefulContent ||
			result.Metadata.HasValues() ||
			result.Coverage != (domain.Coverage{}) ||
			result.PlainText != "" {
			t.Fatalf("auth screen retained a snapshot: %+v", result)
		}
	}
}

func TestAuthenticationControlsPreserveRealArticlesAndMetadata(t *testing.T) {
	t.Parallel()
	for _, source := range []string{
		`<title>API documentation</title><nav><a href="/oauth/google">Continue with Google</a></nav><main><p>Use a signed token to authenticate API requests.</p><pre><code>client.Authenticate(token)</code></pre></main>`,
		`<title>Sign in</title><article><p>This guide explains passwordless authentication and its security properties.</p><p>Use a random one-time token and validate its expiry before accepting the request.</p><pre><code>verify(token)</code></pre></article><form action="/oauth/google"><button>Continue with Google</button></form>`,
		`<title>Sign in</title><article></article><article><p>An authentication guide can contain login controls without becoming a login screen.</p><p>The article explains tokens, expiration, replay protection and the implementation.</p></article><form action="/sso"><button>Continue with SSO</button></form>`,
		`<title>A useful product</title><meta name="description" content="Product details"><nav><form><input type="password"></form></nav>`,
		`<title>A useful song</title><meta name="description" content="Listen to this song"><div hidden><form><input type="password"></form></div>`,
		`<title>A useful video</title><meta name="description" content="Video description"><div aria-hidden="true"><h1>Sign in</h1><form action="/oauth/google"><button>Continue with Google</button></form></div>`,
	} {
		result := parseSource(t, source)
		if result.Outcome != domain.OutcomeReady {
			t.Fatalf("valid content rejected: %+v", result)
		}
	}
}

func TestAuthenticationSignalsRequireVisibleControls(t *testing.T) {
	t.Parallel()
	for _, source := range []string{
		`<title>Sign in</title><article><p>A short guide to signing in with a token.</p></article><nav><button>Continue with Google</button></nav>`,
		`<title>Sign in</title><meta name="description" content="Authentication documentation"><div hidden><input type="email"></div>`,
		`<title>Login</title><meta name="description" content="Authentication documentation"><aside><form action="/oauth/google"></form></aside>`,
	} {
		if result := parseSource(t, source); result.Outcome != domain.OutcomeReady {
			t.Fatal("hidden/navigation login controls blocked valid metadata")
		}
	}
	for _, action := range []string{"/oauth-docs", "/not-authentication", "//[invalid", "/product?next=/oauth/google"} {
		if authenticationAction(action) {
			t.Fatal("non-auth action classified as login", action)
		}
	}
}

func TestCachedContentMatchersPreserveAncestorFiltering(t *testing.T) {
	t.Parallel()
	result := parseSource(
		t,
		`<title>Short note</title><nav>`+strings.Repeat(`<p>Navigation</p>`, 1000)+`</nav><article><p>Useful text after navigation.</p></article>`,
	)
	if result.Outcome != domain.OutcomeReady ||
		!result.Coverage.BodyAvailable ||
		!strings.Contains(result.PlainText, "Useful text after navigation.") {
		t.Fatal("content after excluded navigation lost")
	}
}
