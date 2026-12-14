package app

import (
	"slices"
	"testing"
	"time"
)

func TestNotifySeriesSourceRecordsEachMinute(t *testing.T) {
	n := &notifier{env: &notifyTarget{}, targets: map[int64]*notifyTarget{3: {id: 3}, 7: {id: 7}}, counts: map[int64]*notifyCounts{}}
	env, three := &notifyCounts{}, &notifyCounts{}
	n.counts[0], n.counts[3] = env, three
	source := notifySeriesSource(n)

	sampler := newMetricSampler(nil, nil, nil)
	if err := sampler.register(source); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"notify.sent", "notify.failed", "incidents.open"} {
		if metricDefinition(sampler.definitions(), name) == nil {
			t.Fatalf("%s is not in the catalog", name)
		}
	}

	read := func() map[metricKey]float64 {
		t.Helper()
		values := map[metricKey]float64{}
		for _, v := range source.sample(time.Now()) {
			values[metricKey{v.name, v.scope}] = v.value
		}
		return values
	}
	env.sent.Add(2)
	three.sent.Add(5)
	three.failed.Add(1)
	got := read()
	want := map[metricKey]float64{
		{"notify.sent", "channel:env"}: 2, {"notify.failed", "channel:env"}: 0,
		{"notify.sent", "channel:3"}: 5, {"notify.failed", "channel:3"}: 1,
		// A configured channel that has sent nothing still gets a point, so a gap means the manager was down.
		{"notify.sent", "channel:7"}: 0, {"notify.failed", "channel:7"}: 0,
		{"incidents.open", ""}: 0,
	}
	if !mapsEqual(got, want) {
		t.Fatalf("first minute %v, want %v", got, want)
	}
	// The next minute counts only what happened since.
	three.sent.Add(1)
	got = read()
	if got[metricKey{"notify.sent", "channel:3"}] != 1 || got[metricKey{"notify.sent", "channel:env"}] != 0 || got[metricKey{"notify.failed", "channel:3"}] != 0 {
		t.Fatalf("second minute %v", got)
	}
	// A channel deleted with its counters stops getting points.
	delete(n.targets, 7)
	keys := []string{}
	for key := range read() {
		keys = append(keys, key.scope)
	}
	if slices.Contains(keys, "channel:7") {
		t.Fatalf("deleted channel still sampled: %v", keys)
	}
}

func TestMetricsQueryAcceptsChannelScopes(t *testing.T) {
	catalog := append(slices.Clone(metricBuiltins), notifySeriesSource(nil).defs...)
	now := time.Now()
	for _, scope := range []string{"channel:env", "channel:3", "channel:*"} {
		if _, err := parseMetricQuery(map[string][]string{"series": {"notify.sent"}, "scope": {scope}}, now, catalog); err != nil {
			t.Errorf("scope %s: %v", scope, err)
		}
	}
	if _, err := parseMetricQuery(map[string][]string{"series": {"queue.ready"}, "scope": {"channel:env"}}, now, catalog); err != errMetricScope {
		t.Errorf("queue.ready with a channel scope: %v", err)
	}
	if _, err := parseMetricQuery(map[string][]string{"series": {"notify.sent"}}, now, catalog); err != errMetricScope {
		t.Errorf("notify.sent for the fleet: %v", err)
	}
}

func mapsEqual(a, b map[metricKey]float64) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}
