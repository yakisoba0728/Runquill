package app

import (
	"strconv"
	"time"
)

// notifySeriesSource records what the notifier did each minute: notify.sent and notify.failed for each
// channel (channel:env for RUNQUILL_NOTIFY_URL, channel:ID for a panel channel), and incidents.open for
// the fleet. The notifier's counters restart with the manager, so each minute records the difference
// from the previous one, which is never negative.
func notifySeriesSource(n *notifier) metricSource {
	last := map[int64][2]uint64{}
	return metricSource{
		defs: []metricDef{
			{name: "notify.sent", unit: "notifications", scopes: metricChannelOnly, aggs: metricSumOnly, kind: metricCounter},
			{name: "notify.failed", unit: "notifications", scopes: metricChannelOnly, aggs: metricSumOnly, kind: metricCounter},
			{name: "incidents.open", unit: "incidents", scopes: metricFleetOnly, aggs: metricMaxOnly},
		},
		sample: func(time.Time) []metricValue {
			counts := n.deliveryCounts()
			values := make([]metricValue, 0, 2*len(counts)+1)
			for id, now := range counts {
				before := last[id]
				scope := metricChannelScope(id)
				values = append(values,
					metricValue{"notify.sent", scope, float64(now[0] - min(before[0], now[0]))},
					metricValue{"notify.failed", scope, float64(now[1] - min(before[1], now[1]))})
			}
			last = counts
			return append(values, metricValue{"incidents.open", "", float64(n.incidents.current().Open)})
		},
	}
}

var metricChannelOnly = []string{"channel"}

func metricChannelScope(id int64) string {
	if id == 0 {
		return "channel:env"
	}
	return "channel:" + strconv.FormatInt(id, 10)
}

// deliveryCounts returns the sent and failed deliveries of each channel that is configured or has sent
// anything since the manager started.
func (n *notifier) deliveryCounts() map[int64][2]uint64 {
	counts := map[int64][2]uint64{}
	if n == nil {
		return counts
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.env != nil {
		counts[0] = [2]uint64{}
	}
	for id := range n.targets {
		counts[id] = [2]uint64{}
	}
	for id, c := range n.counts {
		counts[id] = [2]uint64{c.sent.Load(), c.failed.Load()}
	}
	return counts
}
