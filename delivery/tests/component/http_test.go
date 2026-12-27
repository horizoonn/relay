//go:build component

package component

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"uuid"
)

func TestClientRegistrationSecurity(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	f := newHTTPFixture(t, ctx.Done())
	ownerID := uuid.New()
	cleanupOwner(t, f.pool, ownerID)
	csrf := strings.Repeat("b", 43)
	token, err := f.issuer.Issue(ownerID, uuid.New(), sha256.Sum256([]byte(csrf)), time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	handler := f.handler
	for _, tc := range []struct {
		name, access, origin, header string
		expected                     int
	}{
		{
			name:     "missing access",
			access:   "",
			origin:   "https://relay.example",
			header:   csrf,
			expected: 401,
		},
		{
			name:     "missing CSRF",
			access:   token.Raw,
			origin:   "https://relay.example",
			header:   "",
			expected: 403,
		},
		{
			name:     "foreign origin",
			access:   token.Raw,
			origin:   "https://other.example",
			header:   csrf,
			expected: 403,
		},
		{
			name:     "valid registration",
			access:   token.Raw,
			origin:   "https://relay.example",
			header:   csrf,
			expected: 201,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(
				ctx,
				http.MethodPost,
				"/api/v1/delivery/clients",
				strings.NewReader(`{"name":"Laptop"}`),
			)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", tc.origin)
			if tc.access != "" {
				req.AddCookie(&http.Cookie{
					Name:  "__Host-relay_access",
					Value: tc.access,
				})
			}
			if tc.header != "" {
				req.AddCookie(&http.Cookie{
					Name:  "__Host-relay_csrf",
					Value: csrf,
				})
				req.Header.Set("X-Csrf-Token", tc.header)
			}
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, req)
			if recorder.Code != tc.expected {
				t.Fatalf("got %d, want %d: %s", recorder.Code, tc.expected, recorder.Body.String())
			}
			if tc.expected >= 400 {
				var problem struct {
					Status    int    `json:"status"`
					Type      string `json:"type"`
					Detail    string `json:"detail"`
					RequestID string `json:"request_id"`
				}
				if decodeErr := json.Unmarshal(recorder.Body.Bytes(), &problem); decodeErr != nil {
					t.Fatal(decodeErr)
				}
				if problem.Status != recorder.Code || !strings.HasPrefix(problem.Type, "urn:relay:problem:") ||
					problem.Detail == "" ||
					problem.RequestID == "" ||
					problem.RequestID != recorder.Header().Get("X-Request-Id") {
					t.Fatalf("invalid Problem response: %+v", problem)
				}
			}
		})
	}
}
