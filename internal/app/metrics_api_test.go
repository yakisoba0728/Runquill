package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestMetricQueryValidation(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	twenty := make([]string, 0, metricMaxSeries+1)
	for _, def := range metricBuiltins[:metricMaxSeries+1] {
		twenty = append(twenty, def.name)
	}
	for _, c := range []struct {
		query string
		want  error
	}{
		{"", errMetricSeries},
		{"series=queue.unknown", errMetricSeries},
		{"series=queue.ready&series=queue.ready", errMetricSeries},
		{"series=" + strings.Join(twenty, "&series="), errMetricSeries},
		{"series=queue.ready&scope=pool", errMetricScope},
		{"series=queue.ready&scope=pool:", errMetricScope},
		{"series=queue.ready&scope=team:x", errMetricScope},
		{"series=queue.ready&scope=pool:a%01b", errMetricScope},
		{"series=queue.ready&scope=pool:" + strings.Repeat("a", metricMaxScope), errMetricScope},
		// Every series must record the scope's kind.
		{"series=queue.ready&scope=host:local", errMetricScope},
		{"series=queue.ready&series=slots.used&scope=pool:*", errMetricScope},
		{"series=slots.used&scope=host:a&scope=repo:b", errMetricScope},
		{"series=slots.used" + strings.Repeat("&scope=host:a", metricMaxSeries+1), errMetricScope},
		{"series=host.cpu_reserved", errMetricScope},
		{"series=queue.ready&from=yesterday", errMetricRange},
		{"series=queue.ready&to=-1", errMetricRange},
		{"series=queue.ready&from=100&to=100", errMetricRange},
		{"series=queue.ready&from=200&to=100", errMetricRange},
		{"series=queue.ready&from=0&to=" + strconv.Itoa(metricMaxRange+1), errMetricRange},
		{"series=queue.ready&step=0", errMetricStep},
		{"series=queue.ready&step=-60", errMetricStep},
		{"series=queue.ready&step=1m", errMetricStep},
		{"series=queue.ready&agg=p95", errMetricAgg},
		{"series=queue.ready&series=jobs.finished&agg=max", errMetricAgg},
	} {
		values, err := url.ParseQuery(c.query)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := parseMetricQuery(values, now, metricBuiltins); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.query, err, c.want)
		}
	}

	values, _ := url.ParseQuery("series=host.cpu_reserved&series=slots.used&scope=host:ssh://build&from=2026-12-14T08:00:00Z&to=2026-12-14T09:30:00%2B01:00&step=120&agg=max")
	q, err := parseMetricQuery(values, now, metricBuiltins)
	if err != nil || len(q.defs) != 2 || !slices.Equal(q.scopes, []string{"host:ssh://build"}) || q.from != now.Add(-2*time.Hour).Unix() ||
		q.to != now.Add(-90*time.Minute).Unix() || q.step != 120 || q.agg != "max" {
		t.Fatalf("parsed %+v, %v", q, err)
	}
	values, _ = url.ParseQuery("series=jobs.finished&scope=repo:*")
	if q, err = parseMetricQuery(values, now, metricBuiltins); err != nil || q.to != now.Unix() || q.to-q.from != 6*3600 || q.step != 0 {
		t.Fatalf("defaults %+v, %v", q, err)
	}
	// Without a scope the series is the fleet's; a repeated scope counts once.
	values, _ = url.ParseQuery("series=queue.ready")
	if q, err = parseMetricQuery(values, now, metricBuiltins); err != nil || !slices.Equal(q.scopes, []string{""}) {
		t.Fatalf("fleet %+v, %v", q, err)
	}
	values, _ = url.ParseQuery("series=slots.used&scope=host:a&scope=host:b&scope=host:a&scope=host:*")
	if q, err = parseMetricQuery(values, now, metricBuiltins); err != nil || !slices.Equal(q.scopes, []string{"host:a", "host:b", "host:*"}) {
		t.Fatalf("scopes %+v, %v", q, err)
	}
	// A registered series is queried like a built-in one.
	catalog := append(slices.Clone(metricBuiltins), metricDef{name: "notify.sent", scopes: metricFleetOnly, aggs: metricSumOnly, kind: metricCounter})
	values, _ = url.ParseQuery("series=notify.sent")
	if _, err := parseMetricQuery(values, now, catalog); err != nil {
		t.Fatal(err)
	}
}

// metricFleetSeries names the built-in series recorded for the whole fleet.
func metricFleetSeries() []string {
	var names []string
	for _, def := range metricBuiltins {
		if slices.Contains(def.scopes, "") {
			names = append(names, def.name)
		}
	}
	return names
}

func TestMetricQueryChoosesResolutionWithinThePointLimit(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC).Unix()
	hour, day := int64(3600), int64(24*3600)
	for _, c := range []struct {
		from, to, finest, want int64
	}{
		{now - 6*hour, now, metricMinute, metricMinute},
		{now - 6*hour - 60, now, metricMinute, metricFive},
		{now - 7*day, now, metricMinute, metricFive},
		{now - 7*day - 300, now, metricMinute, metricHour},
		{now - 90*day, now, metricMinute, metricHour},
		// One-minute points are kept for a day and five-minute points for a week.
		{now - 25*hour, now - 24*hour - 60, metricMinute, metricFive},
		{now - 8*day, now - 8*day + hour, metricMinute, metricHour},
		// Latency has no one-minute points.
		{now - hour, now, metricFive, metricFive},
	} {
		if got := metricChooseResolution(c.from, c.to, now, c.finest); got != c.want {
			t.Errorf("range %d to %d from %ds: resolution %d, want %d", c.from-now, c.to-now, c.finest, got, c.want)
		}
	}

	refs := func(names ...string) []metricRef {
		var out []metricRef
		for _, name := range names {
			out = append(out, metricRef{def: *metricDefinition(metricBuiltins, name)})
		}
		return out
	}
	many := metricFleetSeries()
	if len(many) != metricMaxSeries {
		t.Fatalf("%d fleet series", len(many))
	}
	for _, c := range []struct {
		name              string
		from, to, step    int64
		series            []string
		resolution, steps int64
		err               error
	}{
		{"six hours by the minute", now - 6*hour, now, 0, []string{"queue.ready"}, 60, 60, nil},
		{"a day of five minutes", now - day, now, 0, []string{"queue.ready"}, 300, 300, nil},
		{"90 days of hours fit as two hours", now - 90*day, now, 0, []string{"queue.ready"}, 3600, 7200, nil},
		{"twenty series share the limit", now - 6*hour, now, 0, many, 60, 300, nil},
		{"an explicit step", now - 6*hour, now, 600, []string{"queue.ready", "latency.execution"}, 0, 600, nil},
		{"an explicit step over the limit", now - 6*hour, now, 60, many, 0, 0, errMetricStep},
		{"an explicit step finer than latency", now - 6*hour, now, 60, []string{"latency.execution"}, 0, 0, errMetricStep},
		{"a step that is no multiple", now - 6*hour, now, 90, []string{"queue.ready"}, 0, 0, errMetricStep},
		{"an unaligned range", now - 6*hour - 59, now - 1, 0, []string{"queue.ready"}, 300, 300, nil},
	} {
		q := metricQuery{from: c.from, to: c.to, step: c.step}
		r := refs(c.series...)
		err := planMetricQuery(q, r, now)
		if !errors.Is(err, c.err) {
			t.Errorf("%s: %v, want %v", c.name, err, c.err)
			continue
		}
		if err != nil {
			continue
		}
		var total int64
		for _, ref := range r {
			if c.resolution != 0 && ref.def.finest() == metricMinute && ref.resolution != c.resolution || ref.step != c.steps {
				t.Errorf("%s: %s at %ds in steps of %ds", c.name, ref.def.name, ref.resolution, ref.step)
			}
			total += metricBuckets(c.from, c.to, ref.step)
		}
		if total > metricMaxPoints {
			t.Errorf("%s: %d points", c.name, total)
		}
	}
}

func TestMetricSummaries(t *testing.T) {
	value := func(v float64) *float64 { return &v }
	points := func(values ...*float64) []metricPoint {
		out := make([]metricPoint, len(values))
		for i, v := range values {
			out[i] = metricPoint{at: int64(i) * 60, value: v}
		}
		return out
	}
	for _, c := range []struct {
		points            []metricPoint
		trend             string
		count             int
		low, high, latest float64
	}{
		{points(value(1), nil, value(3), value(5)), "rising", 3, 1, 5, 5},
		{points(value(9), value(6), nil, value(3)), "falling", 3, 3, 9, 3},
		{points(value(100), value(101), value(100), value(101)), "flat", 4, 100, 101, 101},
		{points(nil, value(4), nil), "unknown", 1, 4, 4, 4},
	} {
		got := summarizeMetricSeries(metricSeriesData{Points: c.points})
		if got.Trend != c.trend || got.Points != c.count || *got.Min != c.low || *got.Max != c.high || *got.Last != c.latest ||
			got.LastAt == nil {
			t.Errorf("%v: %+v", c.points, got)
		}
	}
	if got := summarizeMetricSeries(metricSeriesData{Points: points(nil, nil)}); got.Trend != "unknown" || got.Points != 0 ||
		got.Min != nil || got.Last != nil {
		t.Errorf("empty series: %+v", got)
	}
	data, err := json.Marshal(points(value(1.5), nil))
	if err != nil || string(data) != "[[0,1.5],[60,null]]" {
		t.Fatalf("points encode as %s, %v", data, err)
	}
}

// UnmarshalJSON reads a point back as MarshalJSON writes it.
func (p *metricPoint) UnmarshalJSON(data []byte) error {
	var pair [2]*float64
	if err := json.Unmarshal(data, &pair); err != nil || pair[0] == nil {
		return fmt.Errorf("point %s: %v", data, err)
	}
	p.at, p.value = int64(*pair[0]), pair[1]
	return nil
}

func TestMetricsAPI(t *testing.T) {
	f := newPanelFixture(t)
	if err := migrateMetricSeries(t.Context(), f.q.DB); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	// Fill the ten minutes before the last five-minute boundary, leaving out the third newest.
	end := now / 300 * 300
	fakeMetricPoints(t, f.q.DB, "queue.ready", "", metricMinute, end, 10, func(i int) float64 { return float64(i) })
	if _, err := f.q.Exec(`DELETE FROM metric_points WHERE ts = ?`, end-180); err != nil {
		t.Fatal(err)
	}
	fakeMetricPoints(t, f.q.DB, "queue.ready", "pool:gpu", metricMinute, end, 2, func(int) float64 { return 4 })
	fakeMetricPoints(t, f.q.DB, "queue.ready", "pool:default", metricMinute, end, 2, func(int) float64 { return 2 })
	for i := range metricMaxSeries + 2 {
		fakeMetricPoints(t, f.q.DB, "slots.used", fmt.Sprintf("host:h%02d", i), metricMinute, end, 1, func(int) float64 { return 1 })
	}
	read, write := mcpToken(t, f.q, 102, "fleet:read"), mcpToken(t, f.q, 103, "hosts:write")

	for _, path := range []string{"/api/metrics/catalog", "/api/metrics/query?series=queue.ready"} {
		f.expect(f.call(http.MethodGet, path, "", "", false), http.StatusUnauthorized)
		f.expect(f.call(http.MethodGet, path, "", write, false), http.StatusForbidden)
		f.expect(f.call(http.MethodGet, path, "", read, false), http.StatusOK)
		f.expect(f.call(http.MethodGet, path, "", "viewer", false), http.StatusOK)
	}

	rec := f.call(http.MethodGet, "/api/metrics/catalog", "", "viewer", false)
	var catalog metricCatalogResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &catalog); err != nil {
		t.Fatal(err)
	}
	if catalog.MaxPoints != 1500 || catalog.MaxSeries != 20 || len(catalog.Resolutions) != 3 ||
		catalog.Resolutions[0] != (metricResolutionInfo{60, 86400, 21600}) || len(catalog.Series) != len(metricBuiltins) {
		t.Fatalf("catalog %s", rec.Body)
	}
	for _, s := range catalog.Series {
		switch s.Name {
		case "queue.ready":
			if fmt.Sprintf("%q %v %v %s %v", s.Scopes, s.ScopeKinds, s.Aggs, s.Kind, s.Resolutions) != `["" "pool:default" "pool:gpu"] [fleet pool] [avg max] gauge [60 300 3600]` {
				t.Errorf("queue.ready in the catalog: %+v", s)
			}
		case "latency.execution":
			if fmt.Sprintf("%v %v %s %v %s", s.Scopes, s.Aggs, s.Kind, s.Resolutions, s.Unit) != "[] [p50 p95] latency [300 3600] seconds" {
				t.Errorf("latency.execution in the catalog: %+v", s)
			}
		}
	}

	query := func(who, raw string, code int) metricQueryResponse {
		t.Helper()
		rec := f.call(http.MethodGet, "/api/metrics/query?"+raw, "", who, false)
		f.expect(rec, code)
		var response metricQueryResponse
		if code == http.StatusOK {
			if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
		}
		return response
	}
	from, to := end-600, end
	response := query(read, fmt.Sprintf("series=queue.ready&from=%d&to=%d", from, to), http.StatusOK)
	if len(response.Series) != 1 || response.From != from || response.To != to || response.Truncated {
		t.Fatalf("query %+v", response)
	}
	got := response.Series[0]
	if got.Name != "queue.ready" || got.Scope != "" || got.Agg != "avg" || got.Unit != "jobs" || got.Resolution != 60 || got.Step != 60 ||
		len(got.Points) != 10 {
		t.Fatalf("series %+v", got)
	}
	for i, p := range got.Points {
		minutesAgo := 10 - i
		if p.at != from+int64(i)*60 || (minutesAgo == 3) != (p.value == nil) || p.value != nil && *p.value != float64(minutesAgo-1) {
			t.Errorf("point %d is %d %v", i, p.at, p.value)
		}
	}
	// A coarser explicit step merges the stored points.
	response = query("viewer", fmt.Sprintf("series=queue.ready&from=%d&to=%d&step=300&agg=max", from, to), http.StatusOK)
	if points := response.Series[0].Points; len(points) != 2 || *points[0].value != 9 || *points[1].value != 4 {
		t.Fatalf("five-minute steps %s", fmt.Sprint(points[0].value, points[1].value))
	}
	// pool:* returns every recorded pool; a series never recorded returns null points.
	response = query("viewer", fmt.Sprintf("series=queue.ready&series=runners.running&scope=pool:*&from=%d&to=%d", from, to), http.StatusOK)
	if len(response.Series) != 2 || response.Series[0].Scope != "pool:default" || response.Series[1].Scope != "pool:gpu" {
		t.Fatalf("wildcard %+v", response.Series)
	}
	response = query("viewer", fmt.Sprintf("series=runners.running&scope=pool:none&from=%d&to=%d", from, to), http.StatusOK)
	if len(response.Series) != 1 || len(response.Series[0].Points) != 10 || response.Series[0].Points[9].value != nil {
		t.Fatalf("unrecorded series %+v", response.Series)
	}
	response = query("viewer", fmt.Sprintf("series=slots.used&scope=host:*&from=%d&to=%d", from, to), http.StatusOK)
	if len(response.Series) != metricMaxSeries || !response.Truncated || response.Series[19].Scope != "host:h19" {
		t.Fatalf("a wildcard over the series limit: %d series, truncated %t", len(response.Series), response.Truncated)
	}
	// Several scopes in one request reach the hosts the wildcard left out, in the order asked.
	response = query("viewer", fmt.Sprintf("series=slots.used&scope=host:h21&scope=host:h20&from=%d&to=%d", from, to), http.StatusOK)
	if len(response.Series) != 2 || response.Truncated || response.Series[0].Scope != "host:h21" || response.Series[1].Scope != "host:h20" ||
		response.Series[0].Points[9].value == nil {
		t.Fatalf("listed scopes %+v", response.Series)
	}

	// Twenty series over 90 days stay within the point limit, and so the response does too.
	var many []string
	for _, name := range metricFleetSeries() {
		many = append(many, "series="+name)
	}
	// Pin to: the handler's clock runs on, and a range one second past 90 days is refused.
	response = query("viewer", strings.Join(many, "&")+"&from="+strconv.FormatInt(now-90*24*3600, 10)+"&to="+strconv.FormatInt(now, 10), http.StatusOK)
	total := 0
	for _, s := range response.Series {
		total += len(s.Points)
	}
	if len(response.Series) != metricMaxSeries || total > metricMaxPoints || total < metricMaxPoints/2 {
		t.Fatalf("%d series hold %d points", len(response.Series), total)
	}

	for raw, message := range map[string]string{
		"":                                   errMetricSeries.Error(),
		"series=queue.ready&agg=sum":         errMetricAgg.Error(),
		"series=queue.ready&from=x":          errMetricRange.Error(),
		"series=queue.ready&scope=a:b":       errMetricScope.Error(),
		strings.Join(many, "&") + "&step=60": errMetricStep.Error(),
		"series=queue.ready&step=90":         errMetricStep.Error(),
	} {
		rec := f.call(http.MethodGet, "/api/metrics/query?"+raw, "", "viewer", false)
		if rec.Code != http.StatusBadRequest || strings.TrimSpace(rec.Body.String()) != message {
			t.Errorf("%s: HTTP %d %s", raw, rec.Code, rec.Body)
		}
	}
}

func TestMCPFleetTrends(t *testing.T) {
	f := newMCPFixture(t)
	if err := migrateMetricSeries(t.Context(), f.q.DB); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	fakeMetricPoints(t, f.q.DB, "queue.ready", "", metricMinute, now, 60, func(i int) float64 { return float64(60 - i) })
	fakeMetricPoints(t, f.q.DB, "queue.ready", "pool:gpu", metricMinute, now, 30, func(int) float64 { return 2 })
	fakeMetricPoints(t, f.q.DB, "queue.ready", "", metricFive, now, 12, func(i int) float64 { return float64(12 - i) })
	fakeMetricPoints(t, f.q.DB, "jobs.finished", "", metricFive, now, 12, func(int) float64 { return 5 })

	type trends struct {
		Window    string        `json:"window"`
		From      time.Time     `json:"from"`
		To        time.Time     `json:"to"`
		Series    []metricTrend `json:"series"`
		Truncated bool          `json:"truncated"`
	}
	var out trends
	f.toolOK("fleet_trends", map[string]any{"series": "queue.ready", "window": "1h", "agg": "max"}, &out)
	if out.Window != "1h" || len(out.Series) != 1 {
		t.Fatalf("named series %+v", out)
	}
	// The minute may turn between writing the points and the call.
	s := out.Series[0]
	if s.Name != "queue.ready" || s.Agg != "max" || s.Resolution != 60 || s.Points < 59 || *s.Max != 60 || *s.Last != 60 ||
		*s.Min > 2 || s.Trend != "rising" || s.Change == nil || *s.Change < 55 {
		t.Fatalf("queue.ready trend %+v", s)
	}

	out = trends{}
	f.toolOK("fleet_trends", map[string]any{}, &out)
	if out.Window != "24h" || len(out.Series) != len(metricOverview) {
		t.Fatalf("overview %+v", out)
	}
	for i, s := range out.Series {
		if s.Name != metricOverview[i].name || s.Agg != metricOverview[i].agg {
			t.Errorf("overview %d is %s %s", i, s.Name, s.Agg)
		}
		switch s.Name {
		case "queue.ready":
			if s.Points < 11 || s.Resolution != 300 || s.Trend != "rising" {
				t.Errorf("queue.ready over a day %+v", s)
			}
		case "jobs.finished":
			if s.Points < 11 || *s.Max != 5 || s.Trend != "flat" {
				t.Errorf("jobs.finished over a day %+v", s)
			}
		default:
			if s.Points != 0 || s.Trend != "unknown" || s.Last != nil {
				t.Errorf("%s has no points: %+v", s.Name, s)
			}
		}
	}

	out = trends{}
	f.toolOK("fleet_trends", map[string]any{"scope": "pool:*", "window": "6h"}, &out)
	names := make([]string, 0, len(out.Series))
	for _, s := range out.Series {
		names = append(names, s.Name+"@"+s.Scope)
	}
	if fmt.Sprint(names) != "[queue.ready@pool:gpu]" {
		t.Fatalf("pool overview %v", names)
	}

	f.toolFails("fleet_trends", map[string]any{"agg": "max"}, "agg needs series.")
	f.toolFails("fleet_trends", map[string]any{"series": "queue.size"}, "Unknown series. Use one of queue.ready, queue.retry")
	f.toolFails("fleet_trends", map[string]any{"series": "queue.ready", "scope": "host:local"}, errMetricScope.Error())
	f.toolFails("fleet_trends", map[string]any{"series": "jobs.finished", "agg": "p95"}, errMetricAgg.Error())
}
