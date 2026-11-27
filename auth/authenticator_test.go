package auth

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func makeTestJWT(exp time.Time) string {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	payloadBytes, _ := json.Marshal(map[string]int64{"exp": exp.Unix()})
	payload := base64.RawURLEncoding.EncodeToString(payloadBytes)
	return fmt.Sprintf("%s.%s.sig", header, payload)
}

func resetAuthState() {
	tokenCache.Lock()
	tokenCache.token = ""
	tokenCache.expires = time.Time{}
	tokenCache.rejectedEnvToken = ""
	tokenCache.Unlock()
	valkey = nil
}

func TestEnvTokenValidUsesRealExpiry(t *testing.T) {
	resetAuthState()
	exp := time.Now().Add(48 * time.Hour).Truncate(time.Second)
	envTok := makeTestJWT(exp)

	t.Setenv("F1_TV_TOKEN", envTok)
	t.Setenv("F1_AUTH_URL", "")

	tok, err := Authenticate()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if tok != envTok {
		t.Fatalf("expected env token, got %q", tok)
	}
	if !TokenExpiresAt().Equal(exp) {
		t.Fatalf("expected expiry %v, got %v", exp, TokenExpiresAt())
	}
}

func TestExpiredEnvTokenFallsBackToAuthService(t *testing.T) {
	resetAuthState()
	freshExp := time.Now().Add(72 * time.Hour).Unix()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"loginSession":{"expires":%d,"subscriptionToken":"fresh-service-token"}}`, freshExp)
	}))
	defer srv.Close()

	t.Setenv("F1_TV_TOKEN", makeTestJWT(time.Now().Add(-1*time.Hour)))
	t.Setenv("F1_EMAIL", "test@example.com")
	t.Setenv("F1_PASSWORD", "secret")
	t.Setenv("F1_AUTH_URL", srv.URL)

	tok, err := Authenticate()
	if err != nil {
		t.Fatalf("expected fallback to succeed, got error: %v", err)
	}
	if tok != "fresh-service-token" {
		t.Fatalf("expected fresh-service-token, got %q", tok)
	}
}

func TestInvalidatedEnvTokenFallsBackToAuthService(t *testing.T) {
	resetAuthState()
	freshExp := time.Now().Add(72 * time.Hour).Unix()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"loginSession":{"expires":%d,"subscriptionToken":"fallback-after-reject"}}`, freshExp)
	}))
	defer srv.Close()

	envTok := makeTestJWT(time.Now().Add(48 * time.Hour))
	t.Setenv("F1_TV_TOKEN", envTok)
	t.Setenv("F1_EMAIL", "test@example.com")
	t.Setenv("F1_PASSWORD", "secret")
	t.Setenv("F1_AUTH_URL", srv.URL)

	tok, err := Authenticate()
	if err != nil || tok != envTok {
		t.Fatalf("expected initial env token, got %q err=%v", tok, err)
	}

	InvalidateToken(envTok)

	tok2, err := Authenticate()
	if err != nil {
		t.Fatalf("expected fallback after invalidation, got err=%v", err)
	}
	if tok2 != "fallback-after-reject" {
		t.Fatalf("expected fallback-after-reject, got %q", tok2)
	}
}
