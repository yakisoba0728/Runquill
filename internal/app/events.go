package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"
)

const (
	panelEventInterval  = 2 * time.Second
	panelEventHeartbeat = 15 * time.Second
	// Revoking a credential or changing its member ends a stream at once
	// (panelStreams); the lifetime is a backstop that makes EventSource
	// reconnect and re-authenticate in any case.
	panelEventLifetime = 10 * time.Minute
	// Each write extends the server's write deadline past the next heartbeat.
	panelEventWriteWindow    = panelEventHeartbeat + 15*time.Second
	panelEventMaxSubscribers = 64
	panelEventMaxPerUser     = 4
	// panelEventAdminReserve session streams are kept for administrators, so
	// viewers and operators filling the hub cannot lock them out of live data.
	panelEventAdminReserve = 8
)

var errPanelEventsFull = errors.New("Too many live connections. Close another panel tab and try again.")

type panelEvent struct {
	id   uint64
	data []byte
}

// panelSubscriber holds at most one pending event; a newer one replaces it so
// a slow client only ever misses intermediate snapshots.
type panelSubscriber struct {
	events chan panelEvent
}

// offer is called only with the hub lock held, so after draining the slot no
// other sender can refill it and the final send never blocks.
func (s *panelSubscriber) offer(event panelEvent) {
	select {
	case s.events <- event:
		return
	default:
	}
	select {
	case <-s.events:
	default:
	}
	s.events <- event
}

// panelEventHub builds the snapshot once per interval for every subscriber.
// One hub serves panel sessions and another API tokens, whose snapshot
// carries error codes; within a hub the snapshot does not vary by identity.
type panelEventHub struct {
	source     func() ([]byte, error)
	interval   time.Duration
	heartbeat  time.Duration
	lifetime   time.Duration
	maxTotal   int
	maxPerUser int
	// reserve of the maxTotal streams are open only to administrators.
	reserve int

	mu      sync.Mutex
	subs    map[*panelSubscriber]int64
	perUser map[int64]int
	stop    chan struct{} // nil while no broadcaster runs
	last    panelEvent
	nextID  uint64
	builds  int
}

func newPanelEventHub(source func() ([]byte, error), interval time.Duration) *panelEventHub {
	return &panelEventHub{source: source, interval: interval, heartbeat: panelEventHeartbeat,
		lifetime: panelEventLifetime, maxTotal: panelEventMaxSubscribers, maxPerUser: panelEventMaxPerUser,
		subs: make(map[*panelSubscriber]int64), perUser: make(map[int64]int),
		// Seeding from the clock keeps IDs increasing across manager restarts.
		nextID: uint64(time.Now().UnixMilli())}
}

func panelSnapshotSource(panel *panelState, classified bool) func() ([]byte, error) {
	return func() ([]byte, error) {
		panel.mu.RLock()
		snapshot := panel.snapshot
		panel.mu.RUnlock()
		if classified {
			snapshot = classifiedSnapshot(snapshot)
		}
		return json.Marshal(snapshot)
	}
}

// registerEventRoutes serves GET /api/events with the same permission as
// /snapshot. API tokens get their own hub, whose snapshots carry error codes.
func registerEventRoutes(mux *http.ServeMux, a *panelAccess, panel *panelState) {
	sessions := newPanelEventHub(panelSnapshotSource(panel, false), panelEventInterval)
	sessions.reserve = panelEventAdminReserve
	// The token hub keeps no reserve: token streams serve automation, never
	// count against the session hub, and an admin watches from a browser.
	tokens := newPanelEventHub(panelSnapshotSource(panel, true), panelEventInterval)
	mux.HandleFunc("GET /api/events", a.require("fleet:read", a.stream(serveEvents(sessions, tokens))))
}

// serveEvents sends API tokens to their own hub and browser sessions to the other.
func serveEvents(sessions, tokens *panelEventHub) panelAction {
	return func(w http.ResponseWriter, r *http.Request, user panelIdentity) {
		if user.Scope != "" {
			tokens.serve(w, r, user)
			return
		}
		sessions.serve(w, r, user)
	}
}

// panelStreams tracks open long-lived responses by the credential and member
// that opened them, so a revocation or role change ends them at once.
type panelStreams struct {
	mu   sync.Mutex
	open map[*panelStream]struct{}
}

type panelStream struct {
	user       int64
	token      bool
	credential [32]byte
	end        context.CancelFunc
}

func (s *panelStreams) add(stream *panelStream) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.open == nil {
		s.open = make(map[*panelStream]struct{})
	}
	s.open[stream] = struct{}{}
}

func (s *panelStreams) remove(stream *panelStream) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.open, stream)
}

// end cancels every stream that matches, after releasing the lock.
func (s *panelStreams) end(match func(*panelStream) bool) {
	s.mu.Lock()
	var ended []*panelStream
	for stream := range s.open {
		if match(stream) {
			delete(s.open, stream)
			ended = append(ended, stream)
		}
	}
	s.mu.Unlock()
	for _, stream := range ended {
		stream.end()
	}
}

// endCredential ends the streams opened with one session or API token.
func (s *panelStreams) endCredential(digest [32]byte) {
	s.end(func(stream *panelStream) bool { return stream.credential == digest })
}

// endMember ends every stream of a member whose role or access changed; the
// client reconnects and is authorized with the new role.
func (s *panelStreams) endMember(id int64) {
	s.end(func(stream *panelStream) bool { return stream.user == id })
}

// stream serves a long-lived response under a context that ends when its
// session or token is revoked or expires, or when its member changes.
func (a *panelAccess) stream(action panelAction) panelAction {
	return func(w http.ResponseWriter, r *http.Request, user panelIdentity) {
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		stream := &panelStream{user: user.GitHubID, token: user.Scope != "", credential: user.credential, end: cancel}
		a.streams.add(stream)
		defer a.streams.remove(stream)
		// A change committed before the stream was tracked ended nothing; see it here.
		current, err := a.identify(r)
		if err != nil && !errors.Is(err, errPanelUnauthorized) {
			http.Error(w, "Could not check panel access.", http.StatusServiceUnavailable)
			return
		}
		if err != nil || current.GitHubID != user.GitHubID || current.Role != user.Role {
			http.Error(w, "Your panel permissions changed. Reload and try again.", http.StatusForbidden)
			return
		}
		ctx, stop := context.WithDeadline(ctx, time.Unix(current.expires, 0))
		defer stop()
		action(w, r.WithContext(ctx), user)
	}
}

// subscribe admits a stream while the hub has room for it. Only administrators
// take the reserved streams. The count is of open streams alone, so ending a
// stream on unsubscribe, a role change included, frees its slot for anyone.
func (h *panelEventHub) subscribe(user int64, admin bool) (*panelSubscriber, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	limit := h.maxTotal
	if !admin {
		limit -= h.reserve
	}
	if len(h.subs) >= limit || h.perUser[user] >= h.maxPerUser {
		return nil, errPanelEventsFull
	}
	s := &panelSubscriber{events: make(chan panelEvent, 1)}
	h.subs[s] = user
	h.perUser[user]++
	if h.last.data != nil {
		s.events <- h.last
	}
	if h.stop == nil {
		h.stop = make(chan struct{})
		go h.run(h.stop)
	}
	return s, nil
}

func (h *panelEventHub) unsubscribe(s *panelSubscriber) {
	h.mu.Lock()
	defer h.mu.Unlock()
	user, ok := h.subs[s]
	if !ok {
		return
	}
	delete(h.subs, s)
	if h.perUser[user]--; h.perUser[user] <= 0 {
		delete(h.perUser, user)
	}
	if len(h.subs) == 0 && h.stop != nil {
		close(h.stop)
		h.stop = nil
	}
}

func (h *panelEventHub) run(stop chan struct{}) {
	ticker := time.NewTicker(h.interval)
	defer ticker.Stop()
	for {
		h.publish(stop)
		select {
		case <-ticker.C:
		case <-stop:
			return
		}
	}
}

func (h *panelEventHub) publish(stop chan struct{}) {
	select {
	case <-stop:
		return
	default:
	}
	data, err := h.source()
	if err != nil {
		slog.Warn("encode panel snapshot", "error", err)
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.builds++
	if h.stop != stop || bytes.Equal(data, h.last.data) {
		return
	}
	h.nextID++
	h.last = panelEvent{id: h.nextID, data: data}
	for s := range h.subs {
		s.offer(h.last)
	}
}

func (h *panelEventHub) serve(w http.ResponseWriter, r *http.Request, user panelIdentity) {
	sub, err := h.subscribe(user.GitHubID, user.Role == "admin")
	if err != nil {
		http.Error(w, err.Error(), http.StatusTooManyRequests)
		return
	}
	defer h.unsubscribe(sub)
	// A client that already holds the current snapshot skips its repeat.
	seen, _ := strconv.ParseUint(r.Header.Get("Last-Event-ID"), 10, 64)
	control := http.NewResponseController(w)
	write := func(chunks ...[]byte) bool {
		err := control.SetWriteDeadline(time.Now().Add(panelEventWriteWindow))
		if err != nil && !errors.Is(err, http.ErrNotSupported) {
			return false
		}
		for _, chunk := range chunks {
			if _, err := w.Write(chunk); err != nil {
				return false
			}
		}
		return control.Flush() == nil
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if !write([]byte("retry: 3000\n\n")) {
		return
	}
	heartbeat := time.NewTicker(h.heartbeat)
	defer heartbeat.Stop()
	lifetime := time.NewTimer(h.lifetime)
	defer lifetime.Stop()
	closing := panelServerClosing(r)
	for {
		select {
		case event := <-sub.events:
			if event.id == seen {
				continue
			}
			// json.Marshal never emits raw newlines, so one data line suffices.
			if !write([]byte("id: "+strconv.FormatUint(event.id, 10)+"\nevent: snapshot\ndata: "), event.data, []byte("\n\n")) {
				return
			}
		case <-heartbeat.C:
			if !write([]byte(": ping\n\n")) {
				return
			}
		case <-lifetime.C:
			return
		case <-closing:
			return
		case <-r.Context().Done():
			return
		}
	}
}

var panelClosing sync.Map // *http.Server -> chan struct{}

// panelServerClosing reports when the serving http.Server begins Shutdown,
// which otherwise waits for long-lived streams to finish on their own.
func panelServerClosing(r *http.Request) <-chan struct{} {
	server, _ := r.Context().Value(http.ServerContextKey).(*http.Server)
	if server == nil {
		return nil
	}
	closing := make(chan struct{})
	existing, loaded := panelClosing.LoadOrStore(server, closing)
	if !loaded {
		server.RegisterOnShutdown(func() { close(closing) })
	}
	return existing.(chan struct{})
}
