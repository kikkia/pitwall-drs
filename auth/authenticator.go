package auth

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"f1sockets/metrics"
	"f1sockets/valkeyclient"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

type authRequestPayload struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

type authResponsePayload struct {
	LoginSession struct {
		Expires           int64  `json:"expires"`
		SubscriptionToken string `json:"subscriptionToken"`
	} `json:"loginSession"`
}

var (
	tokenCache struct {
		sync.RWMutex
		token            string
		expires          time.Time
		rejectedEnvToken string
	}
	httpClient = &http.Client{Timeout: 90 * time.Second}
	valkey     *valkeyclient.ValkeyClient
)

func SetValkeyClient(client *valkeyclient.ValkeyClient) {
	valkey = client
}

func parseJWTExpiry(token string) (time.Time, bool) {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return time.Time{}, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}, false
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil || claims.Exp <= 0 {
		return time.Time{}, false
	}
	return time.Unix(claims.Exp, 0), true
}

func InvalidateToken(badToken string) {
	tokenCache.Lock()
	if badToken == "" || tokenCache.token == badToken {
		tokenCache.token = ""
		tokenCache.expires = time.Time{}
	}
	if badToken != "" && badToken == os.Getenv("F1_TV_TOKEN") {
		tokenCache.rejectedEnvToken = badToken
	}
	tokenCache.Unlock()

	if valkey != nil {
		if err := valkey.DeleteLoginSession(context.Background()); err != nil {
			fmt.Printf("Warning: Failed to delete invalidated login session from Valkey: %v\n", err)
		}
	}
}

func HasValidToken(minValidUntil time.Time) bool {
	if minValidUntil.IsZero() {
		minValidUntil = time.Now().Add(1 * time.Hour)
	}

	tokenCache.RLock()
	if tokenCache.token != "" && tokenCache.expires.After(minValidUntil) {
		tokenCache.RUnlock()
		return true
	}
	rejectedEnv := tokenCache.rejectedEnvToken
	tokenCache.RUnlock()

	if valkey != nil {
		session, err := valkey.GetLoginSession(context.Background())
		if err == nil && session != nil && time.Unix(session.Expires, 0).After(minValidUntil) {
			tokenCache.Lock()
			if tokenCache.token == "" || tokenCache.expires.Unix() < session.Expires {
				tokenCache.token = session.Session
				tokenCache.expires = time.Unix(session.Expires, 0)
			}
			tokenCache.Unlock()
			return true
		}
	}

	if envToken := os.Getenv("F1_TV_TOKEN"); envToken != "" && envToken != rejectedEnv {
		if exp, ok := parseJWTExpiry(envToken); ok && exp.After(minValidUntil) {
			return true
		}
	}

	return false
}

func IsConfigured() bool {
	return (os.Getenv("F1_EMAIL") != "" && os.Getenv("F1_PASSWORD") != "" && os.Getenv("F1_AUTH_URL") != "") ||
		os.Getenv("F1_TV_TOKEN") != ""
}

func Authenticate() (string, error) {
	return authenticate(time.Now().Add(1 * time.Hour))
}

func EnsureValidToken(minValidUntil time.Time) (string, error) {
	minDefault := time.Now().Add(1 * time.Hour)
	if minValidUntil.Before(minDefault) {
		minValidUntil = minDefault
	}
	return authenticate(minValidUntil)
}

func authenticate(minValidUntil time.Time) (string, error) {
	tokenCache.RLock()
	if tokenCache.token != "" && tokenCache.expires.After(minValidUntil) {
		fmt.Println("Using in-memory cached F1TV token.")
		token := tokenCache.token
		tokenCache.RUnlock()
		return token, nil
	}
	tokenCache.RUnlock()

	if valkey != nil {
		session, err := valkey.GetLoginSession(context.Background())
		if err != nil {
			fmt.Printf("Error getting login session from Valkey: %v\n", err)
		} else if session != nil && time.Unix(session.Expires, 0).After(minValidUntil) {
			fmt.Println("Using F1TV token from durable cache (Valkey).")
			// valkey -> in-mem
			tokenCache.Lock()
			if tokenCache.token == "" || tokenCache.expires.Unix() < session.Expires {
				tokenCache.token = session.Session
				tokenCache.expires = time.Unix(session.Expires, 0)
			}
			token := tokenCache.token
			tokenCache.Unlock()
			return token, nil
		}
	}

	tokenCache.Lock()
	defer tokenCache.Unlock()

	if tokenCache.token != "" && tokenCache.expires.After(minValidUntil) {
		fmt.Println("Using in-memory cached F1TV token (refreshed by another process).")
		return tokenCache.token, nil
	}

	if token := os.Getenv("F1_TV_TOKEN"); token != "" && token != tokenCache.rejectedEnvToken {
		if exp, ok := parseJWTExpiry(token); ok {
			if exp.After(minValidUntil) {
				fmt.Printf("Using F1_TV_TOKEN from environment variable (expires at %s).\n", exp.Format(time.RFC3339))
				tokenCache.token = token
				tokenCache.expires = exp
				return token, nil
			}
			fmt.Printf("F1_TV_TOKEN from environment expired or expiring before %s (%s); falling back to auth service.\n", minValidUntil.Format(time.RFC3339), exp.Format(time.RFC3339))
		} else {
			fmt.Println("Using F1_TV_TOKEN from environment variable (could not parse expiry; caching for 1h).")
			tokenCache.token = token
			tokenCache.expires = time.Now().Add(1 * time.Hour)
			return token, nil
		}
	}

	fmt.Println("No valid cached token found. Fetching new token from auth service.")
	metrics.TokenFetch()

	email := os.Getenv("F1_EMAIL")
	password := os.Getenv("F1_PASSWORD")
	authURL := os.Getenv("F1_AUTH_URL")

	if email == "" || password == "" || authURL == "" {
		err := fmt.Errorf("F1_EMAIL, F1_PASSWORD, and F1_AUTH_URL environment variables must be set")
		metrics.TokenFetchFailed(err.Error())
		return "", err
	}

	reqBody, err := json.Marshal(authRequestPayload{Email: email, Password: password})
	if err != nil {
		err = fmt.Errorf("failed to marshal auth request body: %w", err)
		metrics.TokenFetchFailed(err.Error())
		return "", err
	}

	req, err := http.NewRequest("POST", authURL, bytes.NewBuffer(reqBody))
	if err != nil {
		err = fmt.Errorf("failed to create auth request: %w", err)
		metrics.TokenFetchFailed(err.Error())
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := httpClient.Do(req)
	if err != nil {
		err = fmt.Errorf("failed to execute auth request: %w", err)
		metrics.TokenFetchFailed(err.Error())
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		bodyBytes, _ := io.ReadAll(resp.Body)
		err := fmt.Errorf("auth service returned non-OK status %d: %s", resp.StatusCode, string(bodyBytes))
		metrics.TokenFetchFailed(err.Error())
		return "", err
	}

	var respPayload authResponsePayload
	if err := json.NewDecoder(resp.Body).Decode(&respPayload); err != nil {
		err = fmt.Errorf("failed to decode auth response: %w", err)
		metrics.TokenFetchFailed(err.Error())
		return "", err
	}

	if respPayload.LoginSession.SubscriptionToken == "" {
		err := fmt.Errorf("auth service response did not contain a subscription token")
		metrics.TokenFetchFailed(err.Error())
		return "", err
	}

	tokenCache.token = respPayload.LoginSession.SubscriptionToken
	tokenCache.expires = time.Unix(respPayload.LoginSession.Expires, 0)

	if valkey != nil {
		fmt.Println("Storing new F1TV token in valkey cache.")
		err := valkey.StoreLoginSession(context.Background(), respPayload.LoginSession.SubscriptionToken, respPayload.LoginSession.Expires)
		if err != nil {
			fmt.Printf("Warning: Failed to store login session in Valkey: %v\n", err)
		}
	}

	fmt.Printf("Successfully fetched and cached new F1TV token. Expires at: %s\n", tokenCache.expires.Format(time.RFC3339))
	metrics.TokenFetchSuccess()

	return tokenCache.token, nil
}

func TokenExpiresAt() time.Time {
	tokenCache.RLock()
	defer tokenCache.RUnlock()
	return tokenCache.expires
}
