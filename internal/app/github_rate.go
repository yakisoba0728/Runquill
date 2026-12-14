package app

import (
	"net/http"
	"strconv"
	"sync"
	"time"
)

// githubRate follows the share of the GitHub REST rate limit left, from the X-RateLimit headers of
// every response, for the github.rate_remaining series. Installations have separate limits, so the
// sampler records the lowest share seen in each minute.
type githubRate struct {
	mu sync.Mutex
	// low is the lowest share since the sampler last read it; observed says there was a response since.
	low      float64
	observed bool
	// alertLow and alertObserved are low and observed for the alert watcher, which reads them on its own schedule.
	alertLow      float64
	alertObserved bool
	// last is the latest share and resetAt when its window ends, by the local clock.
	last    float64
	known   bool
	resetAt time.Time
}

// observe reads a response's rate limit headers. skew is how far GitHub's clock is ahead of the local
// one, since X-RateLimit-Reset is an epoch time by GitHub's clock.
func (r *githubRate) observe(header http.Header, now time.Time, skew time.Duration) {
	if resource := header.Get("X-RateLimit-Resource"); resource != "" && resource != "core" {
		return
	}
	remaining, err := strconv.ParseInt(header.Get("X-RateLimit-Remaining"), 10, 64)
	if err != nil || remaining < 0 {
		return
	}
	limit, err := strconv.ParseInt(header.Get("X-RateLimit-Limit"), 10, 64)
	if err != nil || limit <= 0 {
		return
	}
	share := min(1, float64(remaining)/float64(limit))
	resetAt := now.Add(time.Hour)
	if reset, err := strconv.ParseInt(header.Get("X-RateLimit-Reset"), 10, 64); err == nil {
		resetAt = time.Unix(reset, 0).Add(-skew)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.observed || share < r.low {
		r.low = share
	}
	if !r.alertObserved || share < r.alertLow {
		r.alertLow = share
	}
	r.observed, r.alertObserved = true, true
	r.last, r.known, r.resetAt = share, true, resetAt
}

// lowest is take for the alert watcher.
func (r *githubRate) lowest(now time.Time) (float64, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case r.alertObserved:
		r.alertObserved = false
		return r.alertLow, true
	case !r.known:
		return 0, false
	case now.Before(r.resetAt):
		return r.last, true
	default:
		return 1, true
	}
}

// take returns the lowest share since the previous call. Without a response since, the latest share
// stands until its window resets, and the whole limit is left after that. Before any response it reports nothing.
func (r *githubRate) take(now time.Time) (float64, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case r.observed:
		r.observed = false
		return r.low, true
	case !r.known:
		return 0, false
	case now.Before(r.resetAt):
		return r.last, true
	default:
		return 1, true
	}
}
