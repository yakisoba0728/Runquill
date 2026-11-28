package app

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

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
