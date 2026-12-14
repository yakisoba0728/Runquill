package app

import (
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"time"
)

// Clients that keep presenting credentials that fail are refused cheaply.
// Every secret Runquill checks is 256-bit random, so the limit is about load
// and log noise, not guessing: it is high enough that an expired cookie or a
// misconfigured CLI never reaches it.
const (
	authFailureLimit  = 30
	authFailureWindow = time.Minute
	// authFailureKeys caps the clients tracked; past it the oldest is dropped.
	authFailureKeys = 4096
	// authTrustedLifetime is how long a credential that passed stays able to
	// pass a throttled address without waiting.
	authTrustedLifetime = time.Hour
	authTrustedKeys     = 1024
)

// authFailures counts failed authentication per client address and refuses an
// address that failed authFailureLimit times within authFailureWindow until the
// window passes. The address is r.RemoteAddr, IPv6 by /64: behind a reverse
// proxy or tunnel every client shares the proxy's address. A credential that
// passed recently is remembered by digest and still admitted from a refused
// address, so a valid user behind the same proxy is never locked out by other
// clients' failures.
type authFailures struct {
	surface string
	now     func() time.Time

	mu      sync.Mutex
	clients map[netip.Prefix]*authFailureCount
	trusted map[[32]byte]time.Time
}

type authFailureCount struct {
	start  time.Time
	count  int
	logged bool
}

func newAuthFailures(surface string) *authFailures {
	return &authFailures{surface: surface, now: time.Now,
		clients: make(map[netip.Prefix]*authFailureCount), trusted: make(map[[32]byte]time.Time)}
}

// authClient keys a request by its peer address: IPv4 as is, IPv6 by /64. An
// address that does not parse shares the zero key.
func authClient(r *http.Request) netip.Prefix {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Prefix{}
	}
	ip = ip.Unmap().WithZone("")
	bits := 32
	if ip.Is6() {
		bits = 64
	}
	prefix, _ := ip.Prefix(bits)
	return prefix
}

// refused reports whether the request's address is over the limit and how long
// it must wait. A presented credential trusted recently is never refused; a
// zero digest is never trusted.
func (l *authFailures) refused(r *http.Request, digest [32]byte) (time.Duration, bool) {
	if l == nil {
		return 0, false
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if expires, ok := l.trusted[digest]; ok && digest != ([32]byte{}) && now.Before(expires) {
		return 0, false
	}
	return l.wait(authClient(r), now)
}

// wait answers for key with l.mu held, forgetting a count whose window passed.
func (l *authFailures) wait(key netip.Prefix, now time.Time) (time.Duration, bool) {
	entry := l.clients[key]
	if entry == nil {
		return 0, false
	}
	end := entry.start.Add(authFailureWindow)
	if !now.Before(end) {
		delete(l.clients, key)
		return 0, false
	}
	return end.Sub(now), entry.count >= authFailureLimit
}

// fail records a failed attempt from the request's address and forgets digest
// as trusted. It reports whether the address was already over the limit, in
// which case the caller answers 429 instead of its usual refusal. The first
// attempt over the limit is logged once per window.
func (l *authFailures) fail(r *http.Request, digest [32]byte) (time.Duration, bool) {
	if l == nil {
		return 0, false
	}
	now := l.now()
	key := authClient(r)
	wait, over, first := l.record(key, digest, now)
	if first {
		// Outside the lock: the notifier writes to the database.
		notifyAuthRefused(l.surface, key.String(), now)
	}
	return wait, over
}

// record is fail with l.mu held; first reports the first attempt over the limit in this window.
func (l *authFailures) record(key netip.Prefix, digest [32]byte, now time.Time) (time.Duration, bool, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.trusted, digest)
	if wait, over := l.wait(key, now); over {
		entry := l.clients[key]
		first := !entry.logged
		if first {
			entry.logged = true
			slog.Warn("refusing a client that keeps failing authentication", "surface", l.surface,
				"client", key.String(), "failures", entry.count, "retry_after", wait.Round(time.Second))
		}
		return wait, true, first
	}
	entry := l.clients[key]
	if entry == nil {
		if len(l.clients) >= authFailureKeys {
			l.evict(now)
		}
		entry = &authFailureCount{start: now}
		l.clients[key] = entry
	}
	entry.count++
	return 0, false, false
}

// evict drops counts whose window passed and, when the table is still full,
// the oldest one, so the table stays within authFailureKeys.
func (l *authFailures) evict(now time.Time) {
	var oldest netip.Prefix
	var oldestStart time.Time
	for key, entry := range l.clients {
		if !now.Before(entry.start.Add(authFailureWindow)) {
			delete(l.clients, key)
			continue
		}
		if oldestStart.IsZero() || entry.start.Before(oldestStart) {
			oldest, oldestStart = key, entry.start
		}
	}
	if len(l.clients) >= authFailureKeys {
		delete(l.clients, oldest)
	}
}

// trust remembers a credential that passed, or was just issued, so it is
// admitted from an address that other clients pushed over the limit.
func (l *authFailures) trust(digest [32]byte) {
	if l == nil || digest == ([32]byte{}) {
		return
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.trusted[digest]; !ok && len(l.trusted) >= authTrustedKeys {
		var oldest [32]byte
		var oldestExpiry time.Time
		for key, expires := range l.trusted {
			if !now.Before(expires) {
				delete(l.trusted, key)
				continue
			}
			if oldestExpiry.IsZero() || expires.Before(oldestExpiry) {
				oldest, oldestExpiry = key, expires
			}
		}
		if len(l.trusted) >= authTrustedKeys {
			delete(l.trusted, oldest)
		}
	}
	l.trusted[digest] = now.Add(authTrustedLifetime)
}

// tooManyFailures sets Retry-After in whole seconds, at least one.
func tooManyFailures(w http.ResponseWriter, wait time.Duration) {
	w.Header().Set("Retry-After", strconv.Itoa(max(1, int(math.Ceil(wait.Seconds())))))
}
