// Home's series (panel-v3.md §5.1, §8), shared by the screen and its chart chunk. Fleet gauges and counters share one
// request (their default aggregation); the wait percentiles and the per-host slots take one each, as the API applies
// agg and scope to a whole request.
import type { SeriesQuery } from "../../series";

export const fleetSeries = ["queue.ready", "queue.retry", "queue.oldest_wait", "runners.running", "slots.used", "slots.limit",
  "jobs.finished.success", "jobs.finished.failure", "jobs.finished.cancelled", "jobs.finished.expired"] as const;

export const homeQueries: SeriesQuery[] = [
  ...fleetSeries.map((series) => ({ series })),
  { series: "latency.scheduler_wait", agg: "p50" },
  { series: "latency.scheduler_wait", agg: "p95" },
  { series: "slots.used", scope: "host:*", agg: "max" },
];

/** The results of jobs.finished.*, in the order the charts stack them. */
export const outcomes = ["success", "failure", "cancelled", "expired"] as const;
