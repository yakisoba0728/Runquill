package app

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// GET /api/metrics/catalog and GET /api/metrics/query serve the recorded time series, and the MCP
// fleet_trends tool summarizes them. The values are numbers and the scopes name only pools, hosts and
// repositories the snapshot already shows, so API tokens see the same data as signed-in users.

const (
	metricDefaultRange = 6 * time.Hour
	metricMaxRange     = 90 * 24 * 3600
	metricMaxScope     = 300
	metricTimeout      = 5 * time.Second
)

var (
	errMetricSeries = errors.New("Name 1 to 20 different series from GET /api/metrics/catalog.")
	errMetricScope  = errors.New("Use a scope that every requested series records: none for the fleet, pool:NAME, host:NAME, repo:OWNER/NAME, channel:env or channel:ID, or pool:*, host:*, repo:* or channel:* for every recorded scope of that kind.")
	errMetricRange  = errors.New("Use from and to as Unix seconds or RFC 3339 times, with from before to and at most 90 days apart.")
	errMetricStep   = errors.New("Use a step in seconds that is a multiple of the resolution and gives at most 1500 points.")
	errMetricAgg    = errors.New("Use an agg that every requested series supports, as GET /api/metrics/catalog lists.")
)

var metricScopeKinds = []string{"pool", "host", "repo", "channel"}

// metricQuery is a validated GET /api/metrics/query. Each scope is "" for the fleet, KIND:VALUE, or
// KIND:* for every recorded scope of a kind; every series is read in every scope. step 0 picks the
// finest step that fits the point limit.
type metricQuery struct {
	defs     []metricDef
	scopes   []string
	from, to int64
	step     int64
	agg      string
}

func parseMetricQuery(query url.Values, now time.Time, catalog []metricDef) (metricQuery, error) {
	var q metricQuery
	names := query["series"]
	if len(names) == 0 || len(names) > metricMaxSeries {
		return q, errMetricSeries
	}
	for _, name := range names {
		def := metricDefinition(catalog, name)
		if def == nil || slices.ContainsFunc(q.defs, func(d metricDef) bool { return d.name == name }) {
			return q, errMetricSeries
		}
		q.defs = append(q.defs, *def)
	}
	scopes := query["scope"]
	if len(scopes) == 0 {
		scopes = []string{""}
	}
	if len(scopes) > metricMaxSeries {
		return q, errMetricScope
	}
	for _, scope := range scopes {
		kind, value, scoped := strings.Cut(scope, ":")
		if scope != "" && (!scoped || value == "" || len(scope) > metricMaxScope || !slices.Contains(metricScopeKinds, kind) ||
			strings.IndexFunc(value, func(r rune) bool { return r < ' ' || r == 0x7f }) >= 0) {
			return q, errMetricScope
		}
		for _, def := range q.defs {
			if !slices.Contains(def.scopes, kind) {
				return q, errMetricScope
			}
		}
		if !slices.Contains(q.scopes, scope) {
			q.scopes = append(q.scopes, scope)
		}
	}
	var err error
	q.to = now.Unix()
	if raw := query.Get("to"); raw != "" {
		if q.to, err = parseMetricTime(raw); err != nil {
			return q, errMetricRange
		}
	}
	q.from = q.to - int64(metricDefaultRange/time.Second)
	if raw := query.Get("from"); raw != "" {
		if q.from, err = parseMetricTime(raw); err != nil {
			return q, errMetricRange
		}
	}
	if q.from >= q.to || q.to-q.from > metricMaxRange {
		return q, errMetricRange
	}
	if raw := query.Get("step"); raw != "" {
		if q.step, err = strconv.ParseInt(raw, 10, 64); err != nil || q.step <= 0 || q.step > metricMaxRange {
			return q, errMetricStep
		}
	}
	q.agg = query.Get("agg")
	for _, def := range q.defs {
		if q.agg != "" && !slices.Contains(def.aggs, q.agg) {
			return q, errMetricAgg
		}
	}
	return q, nil
}

// parseMetricTime reads Unix seconds or an RFC 3339 time between 1970 and 9999.
func parseMetricTime(raw string) (int64, error) {
	if seconds, err := strconv.ParseInt(raw, 10, 64); err == nil {
		if seconds < 0 || seconds > 253402300799 {
			return 0, errMetricRange
		}
		return seconds, nil
	}
	at, err := time.Parse(time.RFC3339, raw)
	if err != nil || at.Unix() < 0 {
		return 0, errMetricRange
	}
	return at.Unix(), nil
}

// metricChooseResolution picks the finest resolution, no finer than finest, whose range limit covers
// the query and whose retention still reaches from.
func metricChooseResolution(from, to, now, finest int64) int64 {
	for _, r := range metricResolutions {
		if r.seconds >= finest && to-from <= r.maxRange && from >= now-r.retention {
			return r.seconds
		}
	}
	return metricHour
}

// metricBuckets counts the step-aligned buckets that cover [from, to).
func metricBuckets(from, to, step int64) int64 {
	return (to-1)/step - from/step + 1
}

// metricRef is one series a query returns; id 0 is a series never recorded.
type metricRef struct {
	def        metricDef
	scope      string
	id         int64
	resolution int64
	step       int64
}

// resolveMetricSeries finds the series a query names in each of its scopes, expanding a KIND:* scope
// to the recorded scopes. It returns at most metricMaxSeries and reports whether it left any out.
func resolveMetricSeries(ctx context.Context, db *sql.DB, q metricQuery) ([]metricRef, bool, error) {
	var refs []metricRef
	for _, def := range q.defs {
		for _, scope := range q.scopes {
			if len(refs) > metricMaxSeries {
				return refs[:metricMaxSeries], true, nil
			}
			prefix, wildcard := strings.CutSuffix(scope, "*")
			if !wildcard {
				ref := metricRef{def: def, scope: scope}
				err := db.QueryRowContext(ctx, `SELECT id FROM metric_series WHERE name = ? AND scope = ?`, def.name, scope).Scan(&ref.id)
				if err != nil && !errors.Is(err, sql.ErrNoRows) {
					return nil, false, err
				}
				refs = append(refs, ref)
				continue
			}
			rows, err := db.QueryContext(ctx, `SELECT id, scope FROM metric_series WHERE name = ? AND substr(scope, 1, ?) = ?
                ORDER BY scope LIMIT ?`, def.name, len(prefix), prefix, metricMaxSeries+1)
			if err != nil {
				return nil, false, err
			}
			for rows.Next() {
				ref := metricRef{def: def}
				if err := rows.Scan(&ref.id, &ref.scope); err != nil {
					rows.Close()
					return nil, false, err
				}
				refs = append(refs, ref)
			}
			if err := errors.Join(rows.Err(), rows.Close()); err != nil {
				return nil, false, err
			}
		}
	}
	if len(refs) > metricMaxSeries {
		return refs[:metricMaxSeries], true, nil
	}
	return refs, false, nil
}

// planMetricQuery picks each series' resolution and step. Without a step, each series gets the finest
// multiple of its resolution that keeps the response within metricMaxPoints.
func planMetricQuery(q metricQuery, refs []metricRef, now int64) error {
	budget := int64(metricMaxPoints / max(1, len(refs)))
	var total int64
	for i := range refs {
		ref := &refs[i]
		ref.resolution = metricChooseResolution(q.from, q.to, now, ref.def.finest())
		ref.step = q.step
		if ref.step == 0 {
			k := max(1, (q.to-q.from+ref.resolution*budget-1)/(ref.resolution*budget))
			for metricBuckets(q.from, q.to, k*ref.resolution) > budget {
				k++
			}
			ref.step = k * ref.resolution
		} else if ref.step%ref.resolution != 0 {
			return errMetricStep
		}
		total += metricBuckets(q.from, q.to, ref.step)
	}
	if total > metricMaxPoints {
		return errMetricStep
	}
	return nil
}

type metricQueryResponse struct {
	From   int64              `json:"from"`
	To     int64              `json:"to"`
	Series []metricSeriesData `json:"series"`
	// Truncated means the series and scopes, KIND:* scopes expanded, came to more than max_series series and the rest were left out.
	Truncated bool `json:"truncated,omitempty"`
}

type metricSeriesData struct {
	Name       string        `json:"name"`
	Scope      string        `json:"scope"`
	Unit       string        `json:"unit"`
	Agg        string        `json:"agg"`
	Resolution int64         `json:"resolution"`
	Step       int64         `json:"step"`
	Points     []metricPoint `json:"points"`
}

// metricPoint encodes as [unix_seconds, value], with null for a bucket without data.
type metricPoint struct {
	at    int64
	value *float64
}

func (p metricPoint) MarshalJSON() ([]byte, error) {
	out := strconv.AppendInt([]byte{'['}, p.at, 10)
	if p.value == nil {
		return append(out, ",null]"...), nil
	}
	out = append(out, ',')
	return append(strconv.AppendFloat(out, *p.value, 'g', -1, 64), ']'), nil
}

// readMetrics answers a query. It returns errMetricStep when an explicit step does not fit.
func readMetrics(ctx context.Context, db *sql.DB, q metricQuery, now time.Time) (metricQueryResponse, error) {
	response := metricQueryResponse{From: q.from, To: q.to, Series: []metricSeriesData{}}
	refs, truncated, err := resolveMetricSeries(ctx, db, q)
	if err != nil {
		return response, err
	}
	response.Truncated = truncated
	if err := planMetricQuery(q, refs, now.Unix()); err != nil {
		return response, err
	}
	for _, ref := range refs {
		agg := q.agg
		if agg == "" {
			agg = ref.def.aggs[0]
		}
		data := metricSeriesData{Name: ref.def.name, Scope: ref.scope, Unit: ref.def.unit, Agg: agg,
			Resolution: ref.resolution, Step: ref.step}
		first := q.from / ref.step * ref.step
		count := metricBuckets(q.from, q.to, ref.step)
		buckets := make([]metricBucket, count)
		if ref.id != 0 {
			if err := readMetricPoints(ctx, db, ref, first, buckets); err != nil {
				return response, err
			}
		}
		data.Points = make([]metricPoint, count)
		for i := range buckets {
			data.Points[i] = metricPoint{at: first + int64(i)*ref.step, value: buckets[i].value(agg)}
		}
		response.Series = append(response.Series, data)
	}
	return response, nil
}

// metricBucket merges the stored points that fall into one response bucket.
type metricBucket struct {
	metricAggregate
	// p50 and p95 of several stored points are averaged, weighted by their job counts.
	p50Sum, p95Sum, pWeight float64
}

func (b *metricBucket) add(p metricAggregate) {
	b.metricAggregate.merge(p)
	if p.p50.Valid && p.p95.Valid && p.n > 0 {
		b.p50Sum += p.p50.Float64 * float64(p.n)
		b.p95Sum += p.p95.Float64 * float64(p.n)
		b.pWeight += float64(p.n)
	}
}

func (b *metricBucket) value(agg string) *float64 {
	if b.n == 0 {
		return nil
	}
	var v float64
	switch agg {
	case "avg":
		v = b.avg
	case "min":
		v = b.min
	case "max":
		v = b.max
	case "sum":
		v = b.sum
	case "p50", "p95":
		if b.pWeight == 0 {
			return nil
		}
		v = b.p50Sum / b.pWeight
		if agg == "p95" {
			v = b.p95Sum / b.pWeight
		}
	default:
		return nil
	}
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	return &v
}

// readMetricPoints reads the points of one series into the buckets that start at first, metricBatch at a time.
func readMetricPoints(ctx context.Context, db *sql.DB, ref metricRef, first int64, buckets []metricBucket) error {
	from, to := first, first+int64(len(buckets))*ref.step
	for {
		rows, err := db.QueryContext(ctx, `SELECT ts, avg, min, max, sum, p50, p95, n FROM metric_points
            WHERE series = ? AND resolution = ? AND ts >= ? AND ts < ? ORDER BY ts LIMIT ?`,
			ref.id, ref.resolution, from, to, metricBatch)
		if err != nil {
			return err
		}
		read := 0
		for rows.Next() {
			var ts int64
			var avg, low, high, sum sql.NullFloat64
			var p metricAggregate
			if err := rows.Scan(&ts, &avg, &low, &high, &sum, &p.p50, &p.p95, &p.n); err != nil {
				rows.Close()
				return err
			}
			read++
			from = ts + 1
			if !avg.Valid || !low.Valid || !high.Valid || !sum.Valid {
				continue
			}
			p.avg, p.min, p.max, p.sum = avg.Float64, low.Float64, high.Float64, sum.Float64
			buckets[(ts-first)/ref.step].add(p)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		if read < metricBatch {
			return nil
		}
	}
}

type metricCatalogResponse struct {
	MaxPoints   int                    `json:"max_points"`
	MaxSeries   int                    `json:"max_series"`
	Resolutions []metricResolutionInfo `json:"resolutions"`
	Series      []metricCatalogSeries  `json:"series"`
}

type metricResolutionInfo struct {
	Seconds          int64 `json:"seconds"`
	RetentionSeconds int64 `json:"retention_seconds"`
	MaxRangeSeconds  int64 `json:"max_range_seconds"`
}

type metricCatalogSeries struct {
	Name string `json:"name"`
	Unit string `json:"unit"`
	// Kind is gauge (sampled each minute), counter (events per interval) or latency (finished jobs' stage durations).
	Kind string   `json:"kind"`
	Aggs []string `json:"aggs"`
	// ScopeKinds lists fleet, pool, host, repo or channel; Scopes lists the recorded scopes, with "" for the fleet.
	ScopeKinds  []string `json:"scope_kinds"`
	Resolutions []int64  `json:"resolutions"`
	Scopes      []string `json:"scopes"`
}

func readMetricCatalog(ctx context.Context, db *sql.DB, catalog []metricDef) (metricCatalogResponse, error) {
	response := metricCatalogResponse{MaxPoints: metricMaxPoints, MaxSeries: metricMaxSeries,
		Resolutions: make([]metricResolutionInfo, 0, len(metricResolutions)), Series: make([]metricCatalogSeries, 0, len(catalog))}
	for _, r := range metricResolutions {
		response.Resolutions = append(response.Resolutions, metricResolutionInfo{r.seconds, r.retention, r.maxRange})
	}
	index := make(map[string]int, len(catalog))
	for _, def := range catalog {
		series := metricCatalogSeries{Name: def.name, Unit: def.unit, Kind: []string{"gauge", "counter", "latency"}[def.kind],
			Aggs: slices.Clone(def.aggs), Scopes: []string{}}
		for _, kind := range def.scopes {
			series.ScopeKinds = append(series.ScopeKinds, cmp.Or(kind, "fleet"))
		}
		for _, r := range metricResolutions {
			if r.seconds >= def.finest() {
				series.Resolutions = append(series.Resolutions, r.seconds)
			}
		}
		index[def.name] = len(response.Series)
		response.Series = append(response.Series, series)
	}
	rows, err := db.QueryContext(ctx, `SELECT name, scope FROM metric_series ORDER BY name, scope LIMIT 10000`)
	if err != nil {
		return response, err
	}
	defer rows.Close()
	for rows.Next() {
		var name, scope string
		if err := rows.Scan(&name, &scope); err != nil {
			return response, err
		}
		if i, ok := index[name]; ok {
			response.Series[i].Scopes = append(response.Series[i].Scopes, scope)
		}
	}
	return response, rows.Err()
}

func registerMetricRoutes(mux *http.ServeMux, a *panelAccess, panel *panelState) {
	mux.HandleFunc("GET /api/metrics/catalog", a.require("fleet:read", func(w http.ResponseWriter, r *http.Request, _ panelIdentity) {
		ctx, cancel := context.WithTimeout(r.Context(), metricTimeout)
		defer cancel()
		catalog, err := readMetricCatalog(ctx, a.db, panel.metricDefinitions())
		if err != nil {
			http.Error(w, "Could not read metrics.", http.StatusServiceUnavailable)
			return
		}
		panelJSON(w, http.StatusOK, catalog)
	}))
	mux.HandleFunc("GET /api/metrics/query", a.require("fleet:read", func(w http.ResponseWriter, r *http.Request, _ panelIdentity) {
		now := time.Now()
		query, err := parseMetricQuery(r.URL.Query(), now, panel.metricDefinitions())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), metricTimeout)
		defer cancel()
		response, err := readMetrics(ctx, a.db, query, now)
		if errors.Is(err, errMetricStep) {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err != nil {
			http.Error(w, "Could not read metrics.", http.StatusServiceUnavailable)
			return
		}
		panelJSON(w, http.StatusOK, response)
	}))
}

// metricTrendWindows are the windows fleet_trends summarizes, ending now.
var metricTrendWindows = map[string]time.Duration{"1h": time.Hour, "6h": 6 * time.Hour, "24h": 24 * time.Hour,
	"7d": 7 * 24 * time.Hour, "30d": 30 * 24 * time.Hour, "90d": 90 * 24 * time.Hour}

// metricOverview is what fleet_trends summarizes without a series.
var metricOverview = []struct{ name, agg string }{
	{"queue.ready", "avg"}, {"queue.oldest_wait", "max"}, {"slots.used", "avg"}, {"runners.running", "avg"},
	{"hosts.offline", "max"}, {"jobs.finished", "sum"}, {"jobs.finished.failure", "sum"},
	{"latency.scheduler_wait", "p95"}, {"github.rate_remaining", "min"},
}

type metricTrend struct {
	Name       string `json:"name"`
	Scope      string `json:"scope"`
	Unit       string `json:"unit"`
	Agg        string `json:"agg"`
	Resolution int64  `json:"resolution"`
	Step       int64  `json:"step"`
	// Points counts the buckets with a value: what GET /api/metrics/query returns for the window, without gaps.
	Points int        `json:"points"`
	Min    *float64   `json:"min"`
	Max    *float64   `json:"max"`
	Mean   *float64   `json:"mean"`
	Last   *float64   `json:"last"`
	LastAt *time.Time `json:"last_at,omitempty"`
	// Trend is rising, falling or flat by a least-squares line through the points, or unknown with fewer than two.
	Trend string `json:"trend"`
	// Change is how much that line moves from the first point to the last.
	Change *float64 `json:"change,omitempty"`
}

func (s *mcpServer) fleetTrends(ctx context.Context, args mcpArgs) (any, error) {
	window, ok, err := args.text("window")
	if err != nil {
		return nil, err
	}
	if !ok {
		window = "24h"
	}
	span, known := metricTrendWindows[window]
	if !known {
		return nil, mcpToolError("window must be 1h, 6h, 24h, 7d, 30d or 90d.")
	}
	series, named, err := args.text("series")
	if err != nil {
		return nil, err
	}
	scope, _, err := args.text("scope")
	if err != nil {
		return nil, err
	}
	agg, hasAgg, err := args.text("agg")
	if err != nil {
		return nil, err
	}
	if hasAgg && !named {
		return nil, mcpToolError("agg needs series.")
	}
	now := s.now()
	catalog := s.panel.metricDefinitions()
	base := url.Values{"to": {strconv.FormatInt(now.Unix(), 10)}, "from": {strconv.FormatInt(now.Add(-span).Unix(), 10)}}
	if scope != "" {
		base.Set("scope", scope)
	}
	type request struct{ name, agg string }
	var requests []request
	if named {
		requests = []request{{series, agg}}
	} else {
		kind, _, _ := strings.Cut(scope, ":")
		for _, entry := range metricOverview {
			if def := metricDefinition(catalog, entry.name); def != nil && (scope == "" || slices.Contains(def.scopes, kind)) {
				requests = append(requests, request{entry.name, entry.agg})
			}
		}
	}
	out := struct {
		Window    string        `json:"window"`
		From      time.Time     `json:"from"`
		To        time.Time     `json:"to"`
		Series    []metricTrend `json:"series"`
		Truncated bool          `json:"truncated,omitempty"`
	}{Window: window, From: now.Add(-span).UTC().Truncate(time.Second), To: now.UTC().Truncate(time.Second), Series: []metricTrend{}}
	for _, req := range requests {
		values := url.Values{"series": {req.name}}
		for key, value := range base {
			values[key] = value
		}
		if req.agg != "" {
			values.Set("agg", req.agg)
		}
		query, err := parseMetricQuery(values, now, catalog)
		if errors.Is(err, errMetricSeries) {
			names := make([]string, len(catalog))
			for i, def := range catalog {
				names[i] = def.name
			}
			return nil, mcpToolError("Unknown series. Use one of " + strings.Join(names, ", ") + ".")
		}
		if err != nil {
			return nil, mcpToolError(err.Error())
		}
		response, err := readMetrics(ctx, s.db, query, now)
		if err != nil {
			return nil, err
		}
		out.Truncated = out.Truncated || response.Truncated
		for _, data := range response.Series {
			out.Series = append(out.Series, summarizeMetricSeries(data))
		}
	}
	return out, nil
}

func summarizeMetricSeries(data metricSeriesData) metricTrend {
	trend := metricTrend{Name: data.Name, Scope: data.Scope, Unit: data.Unit, Agg: data.Agg,
		Resolution: data.Resolution, Step: data.Step, Trend: "unknown"}
	var sumT, sumV, sumTT, sumTV, low, high float64
	var firstAt, lastAt int64
	for _, p := range data.Points {
		if p.value == nil {
			continue
		}
		v := *p.value
		if trend.Points == 0 {
			firstAt, low, high = p.at, v, v
		}
		t := float64(p.at - firstAt)
		trend.Points++
		sumT, sumV, sumTT, sumTV = sumT+t, sumV+v, sumTT+t*t, sumTV+t*v
		low, high, lastAt = min(low, v), max(high, v), p.at
		last := v
		trend.Last = &last
	}
	if trend.Points == 0 {
		return trend
	}
	n := float64(trend.Points)
	mean := sumV / n
	at := time.Unix(lastAt, 0).UTC()
	trend.Min, trend.Max, trend.Mean, trend.LastAt = &low, &high, &mean, &at
	denominator := n*sumTT - sumT*sumT
	if trend.Points < 2 || denominator == 0 {
		return trend
	}
	change := (n*sumTV - sumT*sumV) / denominator * float64(lastAt-firstAt)
	trend.Change = &change
	trend.Trend = "flat"
	if threshold := 0.05 * max(math.Abs(low), math.Abs(high)); math.Abs(change) > threshold && change > 0 {
		trend.Trend = "rising"
	} else if math.Abs(change) > threshold {
		trend.Trend = "falling"
	}
	return trend
}
