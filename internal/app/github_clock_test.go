package app

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestClockOffsetBeyondLimitIsLoggedOnEachChange(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	var ahead atomic.Int64
	gh := testGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Date", time.Now().Add(time.Duration(ahead.Load())).UTC().Format(http.TimeFormat))
		fmt.Fprint(w, `{}`)
	})
	for _, step := range []struct {
		ahead time.Duration
		logs  int
	}{
		{3 * time.Hour, 1},
		{3 * time.Hour, 1},
		{3*time.Hour + 10*time.Minute, 2},
		{2 * time.Minute, 3},
	} {
		ahead.Store(int64(step.ahead))
		if err := gh.request(t.Context(), http.MethodGet, "/app", "jwt", nil, nil); err != nil {
			t.Fatal(err)
		}
		if got := strings.Count(logs.String(), "local clock differs from GitHub"); got != step.logs {
			t.Fatalf("after GitHub %s ahead: %d clock log lines, want %d:\n%s", step.ahead, got, step.logs, logs.String())
		}
		if want := min(step.ahead, maxClockSkew); (gh.clockSkew() - want).Abs() > 2*time.Second {
			t.Fatalf("applied offset %s, want about %s", gh.clockSkew(), want)
		}
	}
	if !strings.Contains(logs.String(), "more than the correction limit") || !strings.Contains(logs.String(), "github_ahead_by=3h") {
		t.Fatalf("an offset beyond the limit must be logged unclamped and named:\n%s", logs.String())
	}
}

func TestClockOffsetIgnoresOtherHostsAfterRedirect(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Date", time.Now().Add(30*time.Minute).UTC().Format(http.TimeFormat))
		fmt.Fprint(w, `{}`)
	}))
	t.Cleanup(other.Close)
	gh := testGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusFound)
	})
	if err := gh.request(t.Context(), http.MethodGet, "/app", "jwt", nil, nil); err != nil {
		t.Fatal(err)
	}
	if skew := gh.clockSkew(); skew != 0 {
		t.Fatalf("learned %s from a host other than the configured API", skew)
	}
}

func TestAppJWTFollowsGitHubClock(t *testing.T) {
	for _, test := range []struct {
		name string
		// ahead is how far GitHub's clock is ahead of the local one; skew is what Runquill learns.
		ahead, skew time.Duration
		// recovers reports whether the next App JWT is accepted.
		recovers bool
	}{
		{"GitHub ahead", 15 * time.Minute, 15 * time.Minute, true},
		{"GitHub behind", -3 * time.Minute, -3 * time.Minute, true},
		{"beyond the bound", 3 * time.Hour, maxClockSkew, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			gh := testGitHub(t, func(w http.ResponseWriter, r *http.Request) {
				now := time.Now().Add(test.ahead)
				w.Header().Set("Date", now.UTC().Format(http.TimeFormat))
				// GitHub refuses an App JWT issued in its future or already expired by its clock.
				var claims struct{ Iat, Exp int64 }
				parts := strings.Split(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), ".")
				if len(parts) == 3 {
					payload, _ := base64.RawURLEncoding.DecodeString(parts[1])
					json.Unmarshal(payload, &claims)
				}
				if claims.Iat > now.Unix() || claims.Exp <= now.Unix() || claims.Exp-claims.Iat > 600 {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				fmt.Fprint(w, `{"token":"stub"}`)
			})
			mint := func() error {
				jwt, err := gh.jwt(time.Now())
				if err != nil {
					t.Fatal(err)
				}
				_, err = gh.mintToken(t.Context(), jwt, 1, nil)
				return err
			}
			if err := mint(); err == nil || !strings.Contains(err.Error(), "HTTP 401") {
				t.Fatalf("a drifted clock must make the first App JWT fail, got %v", err)
			}
			if skew := gh.clockSkew(); (skew - test.skew).Abs() > 2*time.Second {
				t.Fatalf("learned clock offset %s, want about %s", skew, test.skew)
			}
			if err := mint(); (err == nil) != test.recovers {
				t.Fatalf("App JWT after learning GitHub's clock: %v", err)
			}
		})
	}
}

// Installation token expiry is stated by GitHub's clock, so a cached token is judged on it too.
func TestInstallationTokenExpiryFollowsGitHubClock(t *testing.T) {
	for _, test := range []struct {
		name string
		// ahead is how far GitHub's clock is ahead of the local one, left the token's lifetime by GitHub's clock.
		ahead, left time.Duration
		// mints is how many tokens two cached requests mint.
		mints int32
	}{
		// By the local clock the token has 24 minutes left, by GitHub's only 4, inside the refresh margin.
		{"GitHub ahead", 20 * time.Minute, 4 * time.Minute, 2},
		// By the local clock the token has 4 minutes left, by GitHub's 24, so it is reused.
		{"GitHub behind", -20 * time.Minute, 24 * time.Minute, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			var mints atomic.Int32
			gh := testGitHub(t, func(w http.ResponseWriter, r *http.Request) {
				now := time.Now().Add(test.ahead)
				w.Header().Set("Date", now.UTC().Format(http.TimeFormat))
				mints.Add(1)
				fmt.Fprintf(w, `{"token":"stub","expires_at":%q}`, now.Add(test.left).UTC().Format(time.RFC3339))
			})
			for range 2 {
				if _, err := gh.mintCached(t.Context(), "jwt", 1, map[string]any{"repository_ids": []int64{2}}); err != nil {
					t.Fatal(err)
				}
			}
			if mints.Load() != test.mints {
				t.Fatalf("minted %d tokens, want %d", mints.Load(), test.mints)
			}
		})
	}
}

// X-RateLimit-Reset is an epoch time by GitHub's clock, so the pause it asks for is converted to the
// local clock like JWT times and token expiry.
func TestRateLimitResetFollowsGitHubClock(t *testing.T) {
	for _, ahead := range []time.Duration{0, 20 * time.Minute, -20 * time.Minute} {
		var reset int64
		gh := testGitHub(t, func(w http.ResponseWriter, r *http.Request) {
			github := time.Now().Add(ahead)
			reset = github.Add(5 * time.Minute).Unix()
			w.Header().Set("Date", github.UTC().Format(http.TimeFormat))
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset, 10))
			w.WriteHeader(http.StatusForbidden)
		})
		err := gh.request(t.Context(), http.MethodGet, "/repos/owner/repo", "stub", nil, nil)
		var apiErr *githubError
		if !errors.As(err, &apiErr) {
			t.Fatalf("ahead %s: %v", ahead, err)
		}
		// GitHub resets in five minutes by its own clock, which is five minutes from now locally.
		if wait := time.Until(apiErr.retryAt); wait < 4*time.Minute || wait > 6*time.Minute+2*time.Second {
			t.Errorf("ahead %s: rate limit lifts in %s locally, want about 5m (reset %d)", ahead, wait, reset)
		}
		if until := gh.backoffUntil(time.Now()); !until.Equal(apiErr.retryAt) {
			t.Errorf("ahead %s: backoff until %s, want %s", ahead, until, apiErr.retryAt)
		}
	}
}
