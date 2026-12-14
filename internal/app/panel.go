package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/yakisoba0728/Runquill/internal/webui"
)

// panelAssetName limits served files to flat, lower-case module and style
// names, so nothing outside the panel's own files can be requested.
var panelAssetName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*\.(?:js|css)$`)
var panelV2AssetName = regexp.MustCompile(`^(?:panel|chunk|demo)-[A-Za-z0-9_-]+\.(?:js|css)$`)

type panelSnapshot struct {
	Fleet         *statusReport    `json:"fleet"`
	Inventory     []panelRunner    `json:"runner_inventory"`
	Recent        []panelCompleted `json:"recent"`
	SampledAt     *time.Time       `json:"sampled_at,omitempty"`
	LastWebhook   *time.Time       `json:"last_webhook,omitempty"`
	LastPoll      *time.Time       `json:"last_poll,omitempty"`
	PollFailed    bool             `json:"poll_failed"`
	Polling       bool             `json:"polling"`
	Webhook       bool             `json:"webhook"`
	FirstJobSeen  bool             `json:"first_job_seen"`
	FirstJobClean *panelCompleted  `json:"first_job_clean,omitempty"`
	// Incidents summarizes the open incidents: how many, the highest
	// severity, and the most recent few.
	Incidents *incidentSummary `json:"incidents,omitempty"`
}

type panelCompleted struct {
	ID         int64            `json:"id"`
	Repository string           `json:"repository"`
	RunnerHost string           `json:"runner_host,omitempty"`
	Pool       string           `json:"pool,omitempty"`
	Workflow   string           `json:"workflow_name,omitempty"`
	URL        string           `json:"url,omitempty"`
	Timing     *statusJobTiming `json:"timing,omitempty"`
	FinishedAt *time.Time       `json:"finished_at,omitempty"`
	CleanedAt  *time.Time       `json:"cleaned_at"`
}

type panelState struct {
	mu               sync.RWMutex
	snapshot         panelSnapshot
	backend          string
	repositoryScope  string
	allowPublic      bool
	operations       *operations
	elastic          *elasticState
	maxPerRepository int
	disk             hostDiskCache
	engineRun        imageCommand // nil runs the engine CLI; tests replace it
	// hostSeen is when each host last answered, kept in memory: a restarted
	// manager shows no last-seen time until a host answers again.
	hostSeen map[string]time.Time
	// series records the time series the metrics API serves; nil serves the built-in catalog without points.
	series *metricSampler
	// notify sends notifications and tracks incidents; nil in tests that need neither.
	notify *notifier
}

func newPanel(cfg config) *panelState {
	return &panelState{
		repositoryScope:  cfg.repositoryScope,
		allowPublic:      cfg.allowPublic,
		maxPerRepository: cfg.maxPerRepository,
		snapshot:         panelSnapshot{Polling: cfg.pollInterval > 0, Webhook: cfg.secret != ""},
	}
}

func (p *panelState) markWebhook(at time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.snapshot.LastWebhook = &at
}

// setIncidents replaces the open-incident summary in the snapshot.
func (p *panelState) setIncidents(summary incidentSummary) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.snapshot.Incidents = &summary
}

func (p *panelState) markPoll(at time.Time, ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.snapshot.Polling {
		return
	}
	p.snapshot.PollFailed = !ok
	if ok {
		p.snapshot.LastPoll = &at
	}
}

func (p *panelState) capture(ctx context.Context, q *queue, hosts []hostCapacity, unassigned, limit int, pools workerPools, probeErr error) {
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	jobs, err := readStatusJobs(ctx, q.DB)
	if err != nil {
		slog.Warn("read panel jobs", "error", err)
		return
	}
	now := time.Now()
	var firstSeen bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (
        SELECT 1 FROM jobs WHERE route GLOB '*-first-job' AND discovered_at IS NOT NULL
    )`).Scan(&firstSeen); err != nil {
		slog.Warn("read first job progress", "error", err)
		return
	}
	recent, firstClean, err := readPanelCompleted(ctx, q, now, pools)
	if err != nil {
		slog.Warn("read panel job history", "error", err)
		return
	}
	report := summarizeStatus(jobs, hosts, unassigned, limit, now)
	placement := jobPlacementDiagnostics{repoCap: p.maxPerRepository}
	if p.operations != nil {
		runners := p.operations.current.Load().runners
		placement.images, placement.runtime = runners.images, runners.runtime
	}
	report.configure(p.backend, p.repositoryScope, pools, jobs, hosts, placement)
	report.PublicRepositories = p.allowPublic
	inventory := panelRunnerInventory(hosts, report.Jobs)
	if probeErr != nil {
		report.DockerError = "Runner host discovery failed. Check the manager logs."
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stampHostsSeen(&report, now)
	p.snapshot.Fleet = &report
	p.snapshot.Inventory = inventory
	p.snapshot.Recent = recent
	p.snapshot.SampledAt = &now
	p.snapshot.FirstJobSeen = firstSeen
	p.snapshot.FirstJobClean = firstClean
}

// stampHostsSeen records when each reachable host answered and gives each
// offline host the last time it did. The caller holds p.mu.
func (p *panelState) stampHostsSeen(report *statusReport, now time.Time) {
	if p.hostSeen == nil {
		p.hostSeen = make(map[string]time.Time)
	}
	for i := range report.Hosts {
		host := &report.Hosts[i]
		if host.Status != "OFFLINE" {
			p.hostSeen[host.Name] = now
		} else if seen, ok := p.hostSeen[host.Name]; ok {
			host.LastSeen = &seen
		}
	}
}

func readPanelCompleted(ctx context.Context, q *queue, now time.Time, pools workerPools) ([]panelCompleted, *panelCompleted, error) {
	rows, err := q.QueryContext(ctx, `WITH relevant AS (
        SELECT job_id FROM (
            SELECT job_id FROM jobs WHERE runner_cleaned_at IS NOT NULL
            ORDER BY runner_cleaned_at DESC, sequence DESC LIMIT 8
        )
        UNION SELECT job_id FROM (
            SELECT job_id FROM jobs WHERE runner_cleaned_at IS NOT NULL
            AND github_started_at IS NOT NULL AND route GLOB '*-first-job'
            ORDER BY runner_cleaned_at DESC, sequence DESC LIMIT 1
        )
    )
        SELECT job_id, repository, route, changed_at,
        coalesce(runner_cleaned_host, ''), runner_cleaned_at, coalesce(github_created_at, 0),
        coalesce(discovered_at, 0), coalesce(discovery_source, ''), coalesce(provisioned_at, 0),
        coalesce(github_started_at, 0), `+jobLaunchTimingColumns+`, coalesce(workflow_name, '')
        FROM jobs JOIN relevant USING (job_id)
        ORDER BY runner_cleaned_at DESC, sequence DESC`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	recent := make([]panelCompleted, 0, 8)
	var firstClean *panelCompleted
	for rows.Next() {
		var j job
		var cleanedAt int64
		if err := rows.Scan(&j.id, &j.repository, &j.route, &j.changedAt, &j.runnerHost, &cleanedAt,
			&j.githubCreatedAt, &j.discoveredAt, &j.discoverySource, &j.provisionedAt, &j.githubStartedAt,
			&j.jitRequestedMS, &j.jitRegisteredMS, &j.runnerLaunchMS, &j.workflowName); err != nil {
			return nil, nil, err
		}
		j.phase = completed
		pool, _ := pools.forJob(j)
		record := panelCompleted{ID: j.id, Repository: j.repository, URL: jobURL(j),
			RunnerHost: j.runnerHost, Pool: pool, Workflow: j.workflowName, Timing: jobTiming(j, now),
			FinishedAt: statusTime(j.changedAt), CleanedAt: statusTime(cleanedAt)}
		if len(recent) < cap(recent) {
			recent = append(recent, record)
		}
		if firstClean == nil && j.githubStartedAt != 0 && strings.HasSuffix(j.route, "-first-job") {
			firstClean = &record
		}
	}
	return recent, firstClean, rows.Err()
}

func panelHTTPServer(panel *panelState, access *panelAccess) (*http.Server, error) {
	v2 := true
	if value := strings.TrimSpace(os.Getenv("RUNQUILL_PANEL_V2")); value != "" {
		var err error
		v2, err = strconv.ParseBool(value)
		if err != nil {
			return nil, errors.New("RUNQUILL_PANEL_V2 must be true or false")
		}
	}
	if !v2 {
		slog.Warn("RUNQUILL_PANEL_V2 selects deprecated panel v1; the opt-out will be removed in the next release")
	}
	return &http.Server{
		Handler: panelHandler(panel, access, v2), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 8 * time.Second,
		WriteTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10,
	}, nil
}

func panelHandler(panel *panelState, access *panelAccess, v2 bool) http.Handler {
	assets := webui.Panel()
	if v2 {
		assets = webui.PanelV2()
	}
	files := http.FileServerFS(assets)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		if panel == nil {
			files.ServeHTTP(w, r)
			return
		}
		page, err := fs.ReadFile(assets, "index.html")
		if err != nil {
			http.Error(w, "Panel page unavailable", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, strings.Replace(string(page), `data-mode="demo"`, `data-mode="live"`, 1))
	})
	// serve answers one embedded file: a shared top-level module named by its
	// route, or views/{file} and demo/{file}. Live panels never send sample data.
	serve := func(dir string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			name := r.PathValue("file")
			if dir == "" {
				name = strings.TrimPrefix(r.URL.Path, "/")
			}
			if !panelAssetName.MatchString(name) {
				http.Error(w, "Use a panel file name.", http.StatusBadRequest)
				return
			}
			if _, err := fs.Stat(assets, dir+name); err != nil || dir == "demo/" && panel != nil {
				http.NotFound(w, r)
				return
			}
			http.ServeFileFS(w, r, assets, dir+name)
		}
	}
	mux.HandleFunc("GET /theme.js", serve(""))
	if v2 {
		mux.HandleFunc("GET /assets/{file}", func(w http.ResponseWriter, r *http.Request) {
			name := r.PathValue("file")
			if !panelV2AssetName.MatchString(name) {
				http.Error(w, "Use a panel file name.", http.StatusBadRequest)
				return
			}
			file := "assets/" + name
			// ServeFileFS drops Cache-Control when it handles a missing file.
			if _, err := fs.Stat(assets, file); err != nil || panel != nil && strings.HasPrefix(name, "demo-") {
				http.NotFound(w, r)
				return
			}
			http.ServeFileFS(w, r, assets, file)
		})
	} else {
		mux.HandleFunc("GET /panel.css", serve(""))
		mux.HandleFunc("GET /app.js", serve(""))
		mux.HandleFunc("GET /api.js", serve(""))
		mux.HandleFunc("GET /ui.js", serve(""))
		mux.HandleFunc("GET /fleet.js", serve(""))
		mux.HandleFunc("GET /i18n.js", serve(""))
		mux.HandleFunc("GET /views/{file}", serve("views/"))
		mux.HandleFunc("GET /demo/{file}", serve("demo/"))
		if panel == nil {
			mux.HandleFunc("GET /demo.js", serve(""))
		}
	}
	if panel != nil && access != nil {
		access.register(mux, panel)
		registerElasticRoutes(mux, access, panel.elastic)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = r.Host
		}
		validHost := isPanelLoopback(host)
		if access != nil {
			validHost = panelHostMatches(r.Host, access.cfg)
		}
		if !validHost {
			http.Error(w, "Use the configured panel address.", http.StatusForbidden)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")
		// HSTS ignores ports, so a loopback panel would pin every other localhost service to HTTPS.
		if (r.TLS != nil || access != nil && access.cfg.secure) && !isPanelLoopback(host) {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000")
		}
		mux.ServeHTTP(w, r)
	})
}

// panelHostMatches compares a request's Host with the configured host, which
// parsePanelURL stored without the scheme's default port. Only a well-formed
// host:port whose port is that default loses it.
func panelHostMatches(requestHost string, cfg panelOAuthConfig) bool {
	defaultPort := "80"
	if cfg.secure {
		defaultPort = "443"
	}
	// Brackets are kept for, and only for, an IPv6 literal.
	host, port, err := net.SplitHostPort(requestHost)
	ipv6 := strings.Contains(host, ":")
	if err == nil && port == defaultPort && ipv6 == strings.HasPrefix(requestHost, "[") {
		requestHost = host
		if ipv6 {
			requestHost = "[" + host + "]"
		}
	}
	return strings.EqualFold(requestHost, cfg.host)
}

func runPanelDemo(ctx context.Context, port uint) error {
	server, err := panelHTTPServer(nil, nil)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.FormatUint(uint64(port), 10)))
	if err != nil {
		return err
	}
	fmt.Printf("Runquill panel demo at http://%s\n", listener.Addr())
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		err := server.Shutdown(shutdown)
		if err != nil {
			return errors.Join(err, server.Close())
		}
		return nil
	}
}
