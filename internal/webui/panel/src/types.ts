// The parts of the server's JSON the panel reads (api/openapi.yaml). Only the fields in use, written by hand.

export type Role = "viewer" | "operator" | "admin";

export interface User {
  login: string;
  role: Role;
  github_id?: number;
}

export interface Host {
  name: string;
  pool?: string;
  status: string; // UP, OFFLINE, UNAVAILABLE
  cordoned?: boolean;
  slot_limit: number;
  occupied_slots: number;
  reserved_slots: number;
  image_status?: string; // ready, pulling, failed, missing
  last_seen?: string;
  error?: string;
  warm?: number;
  warm_target?: number;
  /** warm_target comes from a warm_schedule window, not the pool's warm setting. */
  warm_scheduled?: boolean;
  enrollment_available?: boolean;
  /** How a registered outbound worker authenticates: enrolled from the panel, or RUNQUILL_WORKER_AUTH_FILE. */
  worker_credential?: "enrolled" | "file";
}

/** status.go statusJobTiming: seconds, milliseconds and the moments behind them. */
export interface JobTiming {
  github_created_at?: string | null;
  discovered_at?: string | null;
  discovery_source?: string;
  provisioned_at?: string | null;
  github_started_at?: string | null;
  github_completed_at?: string | null;
  jit_requested_at?: string | null;
  jit_registered_at?: string | null;
  runner_launch_at?: string | null;
  creation_to_discovery_seconds?: number | null;
  runquill_queue_seconds?: number | null;
  provision_to_start_seconds?: number | null;
  scheduler_wait_millis?: number | null;
  jit_registration_millis?: number | null;
  runtime_launch_millis?: number | null;
  launch_to_github_start_seconds?: number | null;
  execution_seconds?: number | null;
}

/** A job in the snapshot: fleet.jobs (with a status), or recent (cleaned up, no status). */
export interface Job {
  id: number;
  repository: string;
  status?: string; // WAITING, RETRY, RUNNING, OFFLINE, CLEANUP; absent in recent
  pool?: string;
  pool_error?: string;
  runner?: string;
  runner_host?: string;
  runner_label?: string;
  runner_os?: string;
  /** The size__SIZE__ selector, when worker pools are configured. */
  runner_size?: string;
  runner_image?: string;
  workflow_name?: string;
  url?: string;
  queue_position?: number;
  retry_at?: string;
  retry_reason?: string;
  diagnostic?: { code?: string; message?: string };
  timing?: JobTiming;
  finished_at?: string;
  cleaned_at?: string;
}

export interface Runner {
  name: string;
  job_id?: number;
  host?: string;
  pool?: string;
  runtime_state?: string;
  runner_os?: string;
  runner_image?: string;
  /** Set while the stopped runner of a failed job is kept for debugging (kept_runners.go); it then holds no slot. */
  kept_until?: string;
}

/** A failed job's stopped runner kept for debugging (status.go statusKeptRunner). */
export interface KeptRunner {
  name: string;
  host: string;
  pool?: string;
  job_id: number;
  repository: string;
  workflow_name?: string;
  /** GitHub's result for the job: failure or timed_out. */
  conclusion: string;
  url?: string;
  kept_at: string;
  expires_at: string;
  runtime_state?: string;
  /** Commands that read the runner's logs and files, run where the operator has access to its host. */
  inspect_commands?: string[];
}

/** GET /api/jobs rows; GET /api/jobs/{id} adds timing and resources. */
export interface HistoryJob {
  id: number;
  repository: string;
  outcome: string; // waiting, running, finished, failed
  pool?: string;
  host?: string;
  runner_label?: string;
  runner_os?: string;
  runner_size?: string;
  url?: string;
  queued_at?: string;
  started_at?: string;
  finished_at?: string;
  cleaned_at?: string;
  wait_seconds?: number;
  failure?: string;
  github_conclusion?: string;
  workflow_name?: string;
  head_branch?: string;
  diagnostic?: { code?: string; message?: string };
  retry_at?: string;
  retry_reason?: string;
  timing?: JobTiming;
  resources?: JobResources | null;
}

export interface JobResources {
  samples: number;
  cpu_limit?: number;
  cpu_limit_max?: number;
  cpu_peak?: number;
  cpu_average?: number;
  memory_limit_mib?: number;
  memory_limit_max_mib?: number;
  memory_peak_mib?: number;
  oom_killed?: boolean;
}

export interface UsageTotals {
  jobs: number;
  failed: number;
  github_succeeded: number;
  github_failed: number;
  runner_seconds: number;
  wait_count: number;
  wait_avg_seconds: number;
  wait_p50_seconds: number;
  wait_p95_seconds: number;
  /** Present only when a rate of the kind is set (usage_cost.go finishCost). */
  cost?: number;
  cost_partial?: boolean;
  github_cost?: number;
  github_cost_partial?: boolean;
  savings?: number;
}

/** Operator-set cost rates (usage_cost.go usageCost). */
export interface UsageCost {
  currency: string;
  runner_hour?: number;
  github_minute?: number;
  pools?: Record<string, { runner_hour?: number; github_minute?: number }>;
  /** Runner cost per UTC day and month that the cost_budget alert reports once passed. */
  daily_budget?: number;
  monthly_budget?: number;
}

export interface UsageReport {
  from: string;
  to: string;
  group: string;
  truncated?: boolean;
  totals: UsageTotals;
  series: (UsageTotals & { key: string })[];
  cost_rates?: UsageCost;
}

export interface RightsizingResource {
  limit: number;
  peak_max: number;
  peak_ratio?: number;
  verdict: string; // tight, oversized, ok, too_few_jobs, unlimited
  /** For a tight or oversized limit, a limit that fits the peaks: cores in steps of 0.25 or MiB in steps of 256. */
  suggested?: number;
}

export interface RightsizingGroup {
  key: string;
  /** For the pool group: the worker pool (absent without worker pools) and the runner size jobs selected, if any. */
  pool?: string;
  size?: string;
  jobs: number;
  sampled_jobs: number;
  oom_kills: number;
  cpu?: RightsizingResource;
  memory?: RightsizingResource;
}

export interface RightsizingReport {
  group: string;
  days: number;
  truncated?: boolean;
  groups: RightsizingGroup[];
}

/** GET /api/hosts/resources (panel_resources.go). */
export interface ResourceReport {
  disk_measuring?: boolean;
  disk_measured_at?: string;
  hosts?: {
    host: string;
    unavailable?: string; // agent, kubernetes
    error?: string;
    cpus?: number;
    memory_bytes?: number;
    reserved?: { runners: number; runner_cpus: number; runner_memory_bytes: number; cpus: number; memory_bytes: number };
    usage?: { cpus: number; memory_bytes: number };
    disk?: { images: number; image_bytes: number; cache_volumes: number; cache_bytes?: number | null };
    disk_error?: string;
  }[];
}

/** GET /api/elastic (elastic.go report). */
export interface ElasticReport {
  mode: string; // off, observe, apply
  interval_seconds?: number;
  hosts?: {
    host: string; cpus: number; memory_mib: number; held_slots: number; surplus_cpus: number; lent_cpus: number;
    surplus_memory_mib: number; extra_memory_mib: number; memory_overcommitted?: boolean;
  }[];
  runners?: {
    host: string; runner: string; cpus: number; guarantee_cpus: number; memory_mib: number; guarantee_memory_mib: number;
    cpu_usage: number; memory_usage_mib: number;
  }[];
  decisions?: {
    at: string; host: string; runner: string; resource: string; from: number; to: number; reason?: string;
    applied?: boolean; forced?: boolean; error?: string;
  }[];
}

export interface Fleet {
  schema_version?: number;
  slot_limit: number;
  backend?: string;
  repository_scope?: string;
  public_repositories?: boolean;
  docker_error?: string;
  hosts?: Host[];
  jobs?: Job[];
  runners?: {
    known_running?: number;
    occupied_slots?: number;
    reserved_slots?: number;
    unassigned_reserved_slots?: number;
    offline_hosts?: number;
  };
  /** Each configured worker pool's warm settings (status.go statusPool). */
  pools?: StatusPool[];
  kept_runners?: KeptRunner[];
}

/** One window of a pool's warm_schedule: days it starts on ("mon-fri", "sat,sun", empty for every day), HH:MM times. */
export interface WarmWindow {
  days?: string;
  from: string;
  to: string;
  warm: number;
}

export interface StatusPool {
  name: string;
  warm?: number;
  /** IANA zone of the schedule's days and times; absent means UTC. */
  warm_timezone?: string;
  warm_schedule?: WarmWindow[];
}

export interface Snapshot {
  sampled_at?: string;
  webhook?: boolean;
  polling?: boolean;
  last_webhook?: string;
  last_poll?: string;
  poll_failed?: boolean;
  first_job_seen?: boolean;
  first_job_clean?: { id: number; url?: string } | null;
  runner_inventory?: Runner[];
  recent?: Job[];
  fleet?: Fleet;
  /** The open incidents; absent until the notifier starts. */
  incidents?: IncidentSummary;
}

export type Severity = "critical" | "warning" | "info";

/** IncidentBrief: an open incident in the snapshot's summary. */
export interface IncidentBrief {
  id: number;
  kind: string; // queue_stalled, host_offline, job_failed, backup_failed, github_unreachable
  /** host:NAME, repo:OWNER/NAME, or empty for the whole manager. */
  scope: string;
  severity: Severity;
  /** Server text: the kind's name ("Host offline"), translated with serverText. */
  title: string;
  opened_at: string;
  last_seen_at: string;
  occurrences: number;
  acked: boolean;
}

export interface IncidentSummary {
  open: number;
  severity?: Severity;
  /** The five most recently opened open incidents. */
  recent: IncidentBrief[];
}

/** GET /api/incidents rows. */
export interface Incident extends Omit<IncidentBrief, "acked"> {
  status: "open" | "resolved";
  detail: { event?: string; host?: string; repository?: string; job?: string; job_id?: number; reason?: string;
    waiting_seconds?: number; threshold_seconds?: number; pool?: string; subject?: string; value?: number; limit?: number;
    count?: number; rule?: number };
  resolved_at?: string;
  flapping: boolean;
  acked_by?: number;
  acked_login?: string;
  acked_at?: string;
  /** Until when a silence or maintenance window holds its notifications back. */
  silenced_until?: string;
}

export interface IncidentPage {
  incidents: Incident[];
  next?: number;
}

export interface IncidentNote {
  id: number;
  author: number;
  author_login?: string;
  at: string;
  body: string;
}

/** GET /api/incidents/{id}: the incident, its notes (oldest first) and the series that show its kind. */
export interface IncidentDetail extends Incident {
  notes: IncidentNote[];
  series: string[];
}

/** GET /api/notify/deliveries rows (admin). */
export interface NotifyDelivery {
  id: number;
  delivery: string;
  /** 0 is RUNQUILL_NOTIFY_URL. */
  channel: number;
  event: string;
  kind: string;
  severity: Severity;
  incident?: number;
  status: "pending" | "sending" | "sent" | "failed" | "dropped";
  attempts: number;
  response_code?: number;
  duration_ms?: number;
  error?: string;
  created_at: string;
  updated_at: string;
  next_attempt_at?: string;
}

export interface NotifyDeliveryPage {
  deliveries: NotifyDelivery[];
  next?: number;
}

/** GET /api/notify/channels rows, the fields the panel reads. */
export interface NotifyChannelBrief {
  id: number;
  name: string;
  kind: string;
  enabled: boolean;
  needs_secret: boolean;
}

/** GET /api/silences rows; empty matchers match everything. */
export interface AlertSilence {
  id: number;
  kind: string;
  host: string;
  pool: string;
  repository: string;
  comment: string;
  ends_at: string;
  created_by: number;
  created_at: string;
}

/** GET /api/metrics/catalog. */
export interface MetricCatalogSeries {
  name: string;
  /** jobs, seconds, runners, slots, hosts, notifications, incidents or ratio (0 to 1). */
  unit: string;
  kind: "gauge" | "counter" | "latency";
  /** The first is the default. */
  aggs: string[];
  scope_kinds: ("fleet" | "pool" | "host" | "repo" | "channel")[];
  resolutions: number[];
  /** Recorded so far: "" for the fleet, then pool:NAME, host:NAME, repo:OWNER/NAME, channel:ID. */
  scopes: string[];
}

export interface MetricCatalog {
  max_points: number;
  max_series: number;
  series: MetricCatalogSeries[];
}
