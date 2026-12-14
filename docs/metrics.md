# Prometheus metrics

[Runquill README](../README.md) · [한국어](metrics.ko.md)

Runquill can expose aggregate fleet metrics on a dedicated HTTP listener. Set `RUNQUILL_METRICS_ADDR` to enable it. A local listener works without credentials. Use a literal IP and port.

```sh
RUNQUILL_METRICS_ADDR=127.0.0.1:9090 ./runquill
curl --fail http://127.0.0.1:9090/metrics
```

Use the manager's usual GitHub App and runtime environment when starting it. The metrics listener is independent of the panel and webhook.

A non-loopback bind requires `RUNQUILL_METRICS_TOKEN_FILE`. Put a dedicated random token in that file and send it as a bearer token when scraping. Restrict the port to your collector and terminate TLS on a trusted reverse proxy if requests cross a network. Restart the manager after rotating the token.

For Compose, create the token file beside `compose.yaml`.

```sh
(umask 077; set -C; openssl rand -hex 32 > metrics-token)
```

Save this overlay as `compose.metrics.yaml`. Docker publishes the port on the host's loopback interface.

```yaml
services:
  manager:
    environment:
      RUNQUILL_METRICS_ADDR: 0.0.0.0:9090
      RUNQUILL_METRICS_TOKEN_FILE: /run/secrets/metrics-token
    secrets:
      - metrics-token
    ports:
      - "127.0.0.1:9090:9090"

secrets:
  metrics-token:
    file: ./metrics-token
```

Apply it with `docker compose -f compose.yaml -f compose.metrics.yaml up -d`, keeping any SSH or panel overlays you already use. For a published-image installation, add `--no-build`.

Configure a Prometheus scraper running on the host. The file path must be readable by Prometheus.

```yaml
scrape_configs:
  - job_name: runquill
    static_configs:
      - targets: ["127.0.0.1:9090"]
    authorization:
      credentials_file: /path/to/runquill/metrics-token
```

For K3s, add `RUNQUILL_METRICS_ADDR=127.0.0.1:9090` to the manager configuration and restart it. Use a collector in the same Pod or `kubectl -n runquill-system port-forward deployment/runquill 9090:9090` for local inspection. To scrape a non-loopback address, mount the token as a Kubernetes Secret and restrict network access to the collector. The bundled `runquill-manager` NetworkPolicy admits only ports 8080 and 8081, so add the metrics port to it with the collector as the allowed source.

Metric values describe the fleet as a whole. Samples carry no repository, job or runner identifiers. Only the elastic gauges below carry a host label, only the job stage histograms carry pool and backend labels, and only the notification counters carry a channel label. `runquill_build_info` carries the manager version, and `runquill_jobs_finished_total` a fixed set of [job outcomes](#freshness-and-job-outcomes).

| Gauge | Meaning |
| --- | --- |
| `runquill_queue_ready_jobs`, `runquill_queue_retry_jobs` | Queued jobs without a runner, split by whether their retry delay has elapsed. |
| `runquill_queue_oldest_job_age_seconds` | Age of the oldest queued job without a runner. |
| `runquill_runner_slot_limit`, `runquill_runner_occupied_slots`, `runquill_runner_reserved_slots` | Fleet limit, slots observed occupied, and slots held for offline hosts or unassigned leases. |
| `runquill_runners_running`, `runquill_hosts_offline` | Runner runtimes observed running and hosts whose inventory could not be read. |
| `runquill_fleet_snapshot_timestamp_seconds` | Timestamp of the last successful sample. Gauges are absent until that sample is ready. |

Counters `runquill_runner_starts_total`, `runquill_runner_launch_errors_total`, `runquill_runner_lease_releases_total`, and `runquill_scheduler_tick_errors_total` reset on manager restart. Lease releases include cleanup before a retry and can include jobs that did not finish successfully.

With [notification channels](notifications.md) configured, `runquill_notifications_sent_total`, `runquill_notifications_failed_total` and `runquill_notifications_dropped_total` count notifications delivered, notifications not delivered after all attempts, and notifications discarded because a channel had 500 waiting or the manager was stopping. Each channel has its own series, labelled `channel="env"` for `RUNQUILL_NOTIFY_URL` and with the channel ID for a channel added in the panel, so `sum()` gives the totals earlier releases reported. The counters are absent while no channel is configured and also reset on manager restart.

`runquill_incidents_open{severity="critical"|"warning"|"info"}` reports the [incidents](notifications.md#events-and-incidents) that are open, whether or not a channel is configured.

The [elastic limits](elastic-limits.md) loop adds `runquill_elastic_changes_total{applied="true"|"false"}` for applied and observed-only decisions and `runquill_elastic_update_errors_total` for changes Docker rejected. With `RUNQUILL_ELASTIC` set to `observe` or `apply`, the gauges `runquill_elastic_surplus_cpus`, `runquill_elastic_lent_cpus`, `runquill_elastic_surplus_memory_bytes`, `runquill_elastic_extra_memory_bytes` and `runquill_elastic_held_slots` report each managed local host, labelled `host`, when its pool sets `cpus` or `memory_mib`. The counters reset on manager restart.

## Freshness and job outcomes

`runquill_build_info{version="v0.5.0"} 1` reports the version of the running manager, or `dev` for a source build. Use it to see which managers an upgrade has reached.

| Gauge | Present when | Meaning |
| --- | --- | --- |
| `runquill_last_webhook_timestamp_seconds` | The [panel](panel.md) is enabled, the App uses webhooks and a webhook has arrived | Unix time the manager last recorded a workflow job from a webhook delivery. |
| `runquill_last_poll_timestamp_seconds` | The panel is enabled, polling is on and a poll has succeeded | Unix time of the last successful GitHub poll. |
| `runquill_backup_last_success_timestamp_seconds` | [Scheduled backups](backups.md) are configured and a backup exists | Unix time of the newest successful scheduled backup in `RUNQUILL_BACKUP_DIR`. S3 uploads are not included. |

Each gauge is left out until its time is known, so a `time() - …` alert never compares against 0. The webhook and poll gauges appear after the first delivery or successful poll since the manager started. The manager records these times for the panel, so they are absent without `RUNQUILL_PANEL_ADDR`. After a restart, the backup gauge reads the time in the newest backup file's name until the next scheduled backup succeeds, ignoring a name dated in the future. It is absent until the first backup exists.

`runquill_jobs_finished_total{outcome, conclusion}` counts each job once, when it is completed and its runner has been cleaned up, at the same moment the [usage statistics](panel.md#usage-statistics) count it. `outcome` is `failed` when Runquill gave up on the job or it was cancelled in the panel, and `finished` otherwise, as in the job history. `conclusion` is GitHub's result: `success`, `failure`, `cancelled`, `timed_out`, `skipped`, `neutral`, `action_required`, `stale` or `startup_failure`, `none` when GitHub reported none, such as for a job Runquill gave up on, and `other` for any other value. All 22 series are present at 0 from start-up, so `rate()` and `increase()` also count the first jobs after a restart. The counter resets on manager restart.

For example, these expressions alert on a daily backup that is a day late, a poller that has not succeeded for 10 minutes, and more than 20% of the last hour's jobs failing on GitHub:

```promql
time() - runquill_backup_last_success_timestamp_seconds > 2 * 86400
time() - runquill_last_poll_timestamp_seconds > 600
sum(rate(runquill_jobs_finished_total{conclusion=~"failure|timed_out|startup_failure"}[1h]))
  / sum(rate(runquill_jobs_finished_total[1h])) > 0.2
```

The timestamp rules stay silent while their gauge is absent. To also catch a manager whose first backup or first poll since start never succeeds, add `absent(runquill_backup_last_success_timestamp_seconds)` or `absent(runquill_last_poll_timestamp_seconds)` with a `for:` duration longer than the backup interval or a few poll intervals. Add these only for managers that schedule backups or poll.

## Job stage histograms

Five histograms split a job's latency into the stages it passes through, so you can tell whether slowness comes from the scheduler, GitHub, image pulls or the job itself. Each sample is labelled `pool` (the worker pool from the job's label, `default` without a pool selector, empty on K3s) and `backend` (`docker` or `kubernetes`).

| Histogram | Stage | Job `timing` field |
| --- | --- | --- |
| `runquill_job_scheduler_wait_seconds` | Runquill discovering the job to claiming a runner lease for it. Includes waiting for a free slot, retry delays, repository caps and, on Docker hosts, waiting for the runner image to be pulled. | `scheduler_wait_millis` |
| `runquill_job_jit_registration_seconds` | GitHub creating the just-in-time runner configuration. | `jit_registration_millis` |
| `runquill_job_runtime_launch_seconds` | Registration to the runtime starting the container on a Docker host, which uses an image already pulled, or creating the Pod on Kubernetes. | `runtime_launch_millis` |
| `runquill_job_github_assign_seconds` | Runner start to GitHub reporting the job in progress: runner startup, connection and job assignment. On Kubernetes this includes the kubelet pulling the image and starting the Pod. | `launch_to_github_start_seconds` |
| `runquill_job_execution_seconds` | GitHub's job start to its completion. | `execution_seconds` |

Buckets are 0.5, 1, 2, 5, 10, 20, 30, 60, 120, 300, 600, 1800 and 3600 seconds for the first four stages and 30, 60, 120, 300, 600, 900, 1800, 3600, 7200, 14400 and 21600 seconds for execution, each with `+Inf`.

A job is observed once, when its runner lease is released after GitHub reports the job completed, using the timestamps of the runner that ran it. A job still waiting in the queue therefore appears only in `runquill_queue_oldest_job_age_seconds`. Jobs Runquill never gave a runner, runners released while their job was queued, and stages with a missing timestamp are not observed. The GitHub assignment and execution stages use GitHub's timestamps, which have one-second precision; assignment compares them with the manager's clock and is skipped when that difference is negative. The histograms reset on manager restart. The same stage durations for one job are in the `timing` object of `GET /api/jobs/{id}` and in `runquill jobs show`.

For example, the 90th percentile of each startup stage over the last hour:

```promql
histogram_quantile(0.9, sum by (le, pool) (rate(runquill_job_runtime_launch_seconds_bucket[1h])))
histogram_quantile(0.9, sum by (le, pool) (rate(runquill_job_scheduler_wait_seconds_bucket[1h])))
```

## Example query

For example, this query finds managers with ready jobs and all configured slots occupied or reserved. Use `time() - runquill_fleet_snapshot_timestamp_seconds` to detect stale values.

```promql
runquill_queue_ready_jobs > 0
and (runquill_runner_occupied_slots + runquill_runner_reserved_slots >= runquill_runner_slot_limit)
```

[Prometheus scrape configuration](https://prometheus.io/docs/prometheus/latest/configuration/configuration/)

## Grafana dashboard and alert rules

The repository has a Grafana dashboard, [`deploy/grafana/runquill.json`](../deploy/grafana/runquill.json), and example Prometheus alerting rules, [`deploy/prometheus/runquill-rules.yaml`](../deploy/prometheus/runquill-rules.yaml). They use only the metrics and labels on this page, and a test checks them against the manager's `/metrics` output.

To add the dashboard, open **Dashboards**, **New**, **Import** in Grafana, upload `runquill.json` and pick the Prometheus data source that scrapes the manager. Its UID is fixed at `runquill`, so importing a newer copy with **Overwrite** replaces the same dashboard. A [dashboard provider](https://grafana.com/docs/grafana/latest/administration/provisioning/#dashboards) can load the file unchanged. The variables at the top choose the data source, the managers by their Prometheus `job` and `instance` labels, the pools for the job stage panels, and the window for increases, failure shares and percentiles. The rows cover the queue, runners and slots, hosts, job outcomes and stage p50 and p95, GitHub webhook and poll freshness, backups, notifications by channel and open incidents by severity. A Grafana panel shows no data while its gauge is absent, such as webhook age on a manager without `RUNQUILL_PANEL_ADDR` or backup age without scheduled backups.

To load the rules, copy the file beside the Prometheus configuration, list it under `rule_files` and reload Prometheus. `promtool check rules runquill-rules.yaml` validates it first.

```yaml
rule_files:
  - runquill-rules.yaml
```

Each rule carries `severity: critical` or `severity: warning` for Alertmanager routing and keeps the target's `instance` and `job` labels. The thresholds follow Runquill's defaults, and a comment above each rule names the setting it follows. Change the rule when you change that setting.

| Alert | Severity | Fires when |
| --- | --- | --- |
| `RunquillMetricsDown` | critical | `up{job="runquill"}` has been 0 for 5 minutes. Use your scrape job's name if it is not `runquill`. |
| `RunquillFleetSampleStale` | critical | The fleet sample has been over 2 minutes old for 5 minutes. The queue, slot and host gauges are then frozen. |
| `RunquillQueueStalled` | warning | The oldest queued job has waited over 10 minutes, the default `RUNQUILL_NOTIFY_STALL_AFTER`. The gauge also counts jobs held back by a repository's runner cap, which `queue_stalled` leaves out. |
| `RunquillHostsOffline` | critical | A host has been offline for 5 minutes. |
| `RunquillSlotsSaturated` | warning | The [example query](#example-query) has held for 15 minutes. |
| `RunquillRunnerLaunchErrors` | warning | More than two runner launches failed in 10 minutes, for 5 minutes. |
| `RunquillPollStale` | critical | No poll has succeeded for 10 minutes, the delay before `github_unreachable`. |
| `RunquillWebhooksStale` | warning | No webhook has arrived for an hour although jobs finished in the last 30 minutes, for 15 minutes. |
| `RunquillBackupStale` | warning | The newest scheduled backup is over two days old, twice a daily `RUNQUILL_BACKUP_INTERVAL`. Use twice your interval. |
| `RunquillNotificationsFailing`, `RunquillNotificationsDropped` | warning | A channel failed to deliver or dropped a notification in the last 30 minutes. |
| `RunquillCriticalIncidentOpen` | critical | A critical incident is open. It overlaps `RunquillHostsOffline`, so inhibit one in Alertmanager if both page. |

Like the expressions under [freshness](#freshness-and-job-outcomes), the poll, webhook and backup rules stay silent while their gauge is absent.

The [built-in time series](#built-in-time-series) are a separate store. They need no Prometheus, cover one manager, keep up to 90 days in the queue database and feed the panel, the metrics API and MCP `fleet_trends`. Prometheus keeps what its own retention allows, combines several managers and sends alerts through Alertmanager. Some values are only on one side: the built-in series split the queue by pool and runners by pool and host, and add warm runners, host CPU and memory reservation and the GitHub rate limit, while `/metrics` adds runner start and launch error counters, jobs by GitHub conclusion and dropped notifications. Grafana estimates percentiles from the histogram buckets, but the built-in latency series are exact, so the two can differ.

## Built-in time series

While the [panel](panel.md) is enabled, the manager also keeps its own time series in the queue database, without Prometheus or `RUNQUILL_METRICS_ADDR`. Once a minute it reads the fleet snapshot the scheduler already built and stores one point per series, then rolls the points up into 5-minute and hourly points. It keeps 1-minute points for 24 hours, 5-minute points for 7 days and hourly points for 90 days. Minutes when the manager was stopped, or when the snapshot was more than 2 minutes old, stay empty instead of reading 0. [Queue backups](backups.md) keep only the hourly points.

| Series | Scopes | Meaning |
| --- | --- | --- |
| `queue.ready`, `queue.retry` | fleet, pool | Queued jobs without a runner, split by whether their retry delay has elapsed. |
| `queue.oldest_wait` | fleet, pool | Seconds the oldest of those jobs has waited since Runquill found it. |
| `runners.running`, `runners.warm_idle` | fleet, pool, host | Runners observed running, and idle warm runners. |
| `slots.used`, `slots.limit`, `slots.reserved` | fleet, host | Occupied slots, the slot limit and reserved slots. |
| `hosts.offline` | fleet | Hosts whose inventory could not be read. |
| `host.cpu_reserved`, `host.memory_reserved` | host | CPU and memory reserved for runners as a share of the host's capacity, as **Hosts** shows it. Only local and `ssh://` Docker hosts whose capacity Runquill has already read. |
| `jobs.finished` | fleet, pool, repo | Jobs finished, counted when the [usage statistics](panel.md#usage-statistics) count them. Repository scopes cover the 20 repositories with the most jobs over the last 7 days, and `repo:other` counts the rest. |
| `jobs.finished.success`, `jobs.finished.failure`, `jobs.finished.cancelled`, `jobs.finished.expired` | fleet, pool | The same jobs by result. `success` and `failure` follow GitHub's conclusion, and `failure` also counts `timed_out`, `startup_failure` and jobs Runquill gave up on. `cancelled` is a job cancelled in the panel or on GitHub, and `expired` one not started within 24 hours. A job with another conclusion, such as `skipped`, counts only in `jobs.finished`. |
| `latency.scheduler_wait`, `latency.github_assign`, `latency.execution` | fleet, pool | p50 and p95 of the [job stages](#job-stage-histograms) of the same name, computed exactly from the jobs that finished in each 5-minute or hourly interval. These series have no 1-minute points. |
| `github.rate_remaining` | fleet | The lowest share of the GitHub REST rate limit left in each minute, from the `X-RateLimit-Remaining` and `X-RateLimit-Limit` headers of GitHub's responses. |
| `freshness.webhook`, `freshness.poll` | fleet | Seconds since the last webhook and the last successful poll. |
| `notify.sent`, `notify.failed` | channel | Notifications each [channel](notifications.md#channels) delivered, and those it gave up on after every attempt. `channel:env` is `RUNQUILL_NOTIFY_URL` and `channel:ID` a panel channel. |
| `incidents.open` | fleet | Open [incidents](notifications.md#events-and-incidents). |

`GET /api/metrics/catalog` lists every series with its unit, aggregations, resolutions and the scopes recorded so far. `GET /api/metrics/query` returns points. Repeat `series` for up to 20 series, and add these parameters as needed:

- `scope`: omit it for the whole fleet, or use `pool:NAME`, `host:NAME`, `repo:OWNER/NAME`, `channel:env` or `channel:ID`. `pool:*`, `host:*`, `repo:*` and `channel:*` return every recorded scope of that kind. Repeat `scope` to read every series in several scopes at once, such as `scope=host:a&scope=host:b`. A query returns at most 20 series in all.
- `from` and `to`: Unix seconds or RFC 3339 times, at most 90 days apart. The default is the last 6 hours.
- `step`: seconds per point, a multiple of the resolution.
- `agg`: `avg`, `min`, `max`, `sum`, `p50` or `p95`. Each series uses its first aggregation by default.

Ranges up to 6 hours read 1-minute points, ranges up to 7 days 5-minute points, and longer ranges hourly points. One response holds at most 1500 points, and without `step` Runquill picks the finest step that fits. Each point is `[unix_seconds, value]`, with `null` for an interval without data. When a step spans several stored points, p50 and p95 are their average weighted by job count, so treat them as estimates. Both routes need the `fleet:read` permission, so viewers and `fleet:read` [API tokens](panel.md#roles-and-tokens) can read them. The MCP [`fleet_trends`](mcp.md#tools) tool summarizes the same points.

```sh
curl --fail -H "Authorization: Bearer $TOKEN" \
  "https://runquill.example.com/api/metrics/query?series=queue.ready&scope=pool:*&agg=max"
```
