// Sample answers for the screens' GET requests, the same shapes as the server's (ported from panelweb/demo/*.js).
// Built into demo-* only, like the rest of src/demo. answer() is registered with api.ts by main.tsx.
import type { ElasticReport, HistoryJob, JobResources, ResourceReport, RightsizingReport, UsageCost, UsageReport } from "../types";
import { metricsAnswer } from "./metrics";

const at = (seconds: number) => new Date(Date.now() - seconds * 1000).toISOString();

// GET /api/jobs and /api/jobs/{id}.
function rows(): HistoryJob[] {
  const workflows: Record<string, string> = { papertrail: "CI", "pattern-kit": "Lint", forecast: "Nightly forecast", "first-workflow": "First job" };
  const row = (id: number, repository: string, outcome: string, extra: Partial<HistoryJob> = {}): HistoryJob => ({
    id, repository: "garden-lab/" + repository, outcome, runner_label: "runquill-18062-1-" + repository,
    workflow_name: workflows[repository], head_branch: "main",
    url: "https://github.com/garden-lab/" + repository + "/actions/runs/18062/job/" + id, ...extra,
  });
  return [
    row(4828, "pattern-kit", "waiting", { pool: "build", runner_os: "ubuntu2004", queued_at: at(58), wait_seconds: 58,
      runner_label: "runquill-18062-1-os__ubuntu2004__check", retry_at: at(-300),
      retry_reason: 'select runner image: runner image "ubuntu2004" is not in the runner image catalogue; add it to RUNQUILL_RUNNER_IMAGES' }),
    row(4826, "papertrail", "running", { pool: "default", host: "local", queued_at: at(119), started_at: at(110), wait_seconds: 5 }),
    row(4824, "pattern-kit", "running", { pool: "build", runner_os: "ubuntu2204", host: "builder-west",
      runner_label: "runquill-18061-1-os__ubuntu2204__lint", queued_at: at(221), started_at: at(213), wait_seconds: 4 }),
    row(4823, "forecast", "finished", { pool: "default", host: "local", queued_at: at(2300), started_at: at(2290),
      finished_at: at(1720), cleaned_at: at(1716), wait_seconds: 4, github_conclusion: "success" }),
    row(4821, "forecast", "failed", { pool: "default", queued_at: at(90000), finished_at: at(3600), wait_seconds: 86400,
      failure: "not started within 24 hours" }),
    row(4819, "pattern-kit", "failed", { pool: "build", runner_size: "large", runner_label: "runquill-18059-1-pool__build__size__large__package",
      queued_at: at(5400), finished_at: at(5100), wait_seconds: 300,
      failure: "cancelled by @garden-admin", github_conclusion: "cancelled" }),
    row(4817, "first-workflow", "finished", { pool: "default", host: "local", queued_at: at(506), started_at: at(494),
      finished_at: at(479), cleaned_at: at(475), wait_seconds: 6, github_conclusion: "failure" }),
  ];
}

function history(query: URLSearchParams) {
  const outcome = query.get("outcome");
  const repository = query.get("repository")?.toLowerCase();
  const since = Number(query.get("since")) * 1000;
  return {
    jobs: rows().filter((job) => (!outcome || job.outcome === outcome) && (!repository || job.repository === repository) &&
      (!since || Date.parse(job.queued_at!) >= since)),
  };
}

// Seconds before now of each recorded moment: created, discovered, provisioned, started, completed.
const timings: Record<number, number[]> = {
  4817: [510, 506, 500, 494, 479], 4823: [2302, 2300, 2296, 2290, 1720], 4824: [221, 220, 217, 213],
  4825: [900, 899, 896, 890, 24], 4826: [120, 119, 114, 110],
};

const resources: Record<number, JobResources> = {
  4817: { samples: 3, cpu_limit: 2, memory_limit_mib: 4096, cpu_peak: 0.41, cpu_average: 0.22, memory_peak_mib: 612, oom_killed: false },
  4823: { samples: 57, cpu_limit: 2, memory_limit_mib: 4096, cpu_limit_max: 2, memory_limit_max_mib: 4096,
    cpu_peak: 1.97, cpu_average: 1.41, memory_peak_mib: 4096, oom_killed: true },
  4825: { samples: 87, cpu_limit: 2, memory_limit_mib: 4096, cpu_peak: 1.12, cpu_average: 0.74, memory_peak_mib: 4096, oom_killed: true },
  4826: { samples: 11, cpu_limit: 2, memory_limit_mib: 4096, cpu_limit_max: 3, memory_limit_max_mib: 5120,
    cpu_peak: 2.71, cpu_average: 1.62, memory_peak_mib: 4710 },
};

// Every job in the sample snapshots has a record, as on a live panel; any other id is not found.
const known = [4817, 4819, 4821, 4823, 4824, 4825, 4826, 4827, 4828, 4831, 4835, 4836, 4838, 4840];

function detail(id: number) {
  if (!known.includes(id)) return undefined;
  const job = rows().find((candidate) => candidate.id === id) ??
    { id, repository: "garden-lab/sample", runner_label: "runquill-18062-1-sample", outcome: "running" };
  const moments = timings[id];
  const [created, found, provisioned, started, completed] = moments ?? [];
  return {
    ...job,
    timing: moments && {
      discovery_source: "webhook", github_created_at: at(created), discovered_at: at(found), provisioned_at: at(provisioned),
      // The JIT request 2.4 s and the registration 1.1 s before the launch, as in the sample snapshots.
      jit_requested_at: at(provisioned + 2.4), jit_registered_at: at(provisioned + 1.1), runner_launch_at: at(provisioned),
      scheduler_wait_millis: Math.round((found - provisioned - 2.4) * 1000), jit_registration_millis: 1300, runtime_launch_millis: 1100,
      launch_to_github_start_seconds: provisioned - started,
      github_started_at: at(started), creation_to_discovery_seconds: created - found, runquill_queue_seconds: found - provisioned,
      provision_to_start_seconds: provisioned - started,
      ...(completed ? { github_completed_at: at(completed), execution_seconds: started - completed } : {}),
    },
    // Omitted when no sample was recorded (panel_jobs.go Resources omitempty).
    ...(resources[id] ? { resources: resources[id] } : {}),
  };
}

// GET /api/usage: jobs generated deterministically per UTC day, so a range always shows the same numbers and every
// grouping adds up to the same totals.
const repositories = [
  { name: "garden-lab/papertrail", pool: "default", hosts: ["local"], perDay: 14 },
  { name: "garden-lab/pattern-kit", pool: "build", hosts: ["builder-west"], perDay: 9 },
  { name: "garden-lab/forecast", pool: "default", hosts: ["local", "builder-west"], perDay: 6 },
  { name: "garden-lab/first-workflow", pool: "default", hosts: ["local"], perDay: 2 },
];

function random(seed: number) {
  let x = seed | 0;
  return () => {
    x = (x + 0x6d2b79f5) | 0;
    let v = Math.imul(x ^ (x >>> 15), 1 | x);
    v = (v + Math.imul(v ^ (v >>> 7), 61 | v)) ^ v;
    return ((v ^ (v >>> 14)) >>> 0) / 4294967296;
  };
}

interface UsageJob { day: string; repository: string; pool: string; host: string; failed: boolean; runner: number; wait: number; conclusion: string }

function jobsOn(day: string): UsageJob[] {
  const index = Math.floor(Date.parse(day + "T00:00:00Z") / 86400000);
  const weekend = [0, 6].includes(new Date(index * 86400000).getUTCDay());
  return repositories.flatMap((repository, r) => {
    const next = random(index * 31 + r);
    const count = Math.round(repository.perDay * (weekend ? 0.3 : 1) * (0.6 + next() * 0.8));
    return Array.from({ length: count }, () => {
      const failed = next() < 0.06;
      const neverStarted = failed && next() < 0.5;
      const host = neverStarted ? "" : repository.hosts[Math.floor(next() * repository.hosts.length)];
      const runner = neverStarted ? 0 : Math.round(60 + next() * 900);
      // Derived from the runner time so the random sequence, and the other sample numbers, stay as they were.
      const conclusion = neverStarted ? "" : failed ? "cancelled" : runner % 9 === 0 ? "failure" : "success";
      return {
        day, repository: repository.name, pool: repository.pool, failed,
        host, runner, conclusion,
        wait: neverStarted ? 300 + Math.round(next() * 3000) : Math.round(2 + next() ** 3 * 240),
      };
    });
  });
}

// Sample cost rates: the build pool's larger machines cost more per hour. Not real prices. The budgets sit above a usual
// day and month, so the cost tab shows them part used.
const costRates: UsageCost = { currency: "USD", runner_hour: 0.04, github_minute: 0.008, pools: { build: { runner_hour: 0.09 } },
  daily_budget: 0.5, monthly_budget: 10 };
const round = (value: number) => Math.round(value * 1e4) / 1e4;

function costs(jobs: UsageJob[]) {
  const cost = round(jobs.reduce((sum, job) => sum + job.runner / 3600 * (costRates.pools?.[job.pool]?.runner_hour ?? costRates.runner_hour!), 0));
  const githubCost = round(jobs.reduce((sum, job) => sum + Math.ceil(job.runner / 60) * costRates.github_minute!, 0));
  return { cost, github_cost: githubCost, savings: round(githubCost - cost) };
}

const percentile = (sorted: number[], p: number) => (sorted.length ? sorted[Math.min(sorted.length, Math.max(1, Math.ceil(p * sorted.length))) - 1] : 0);

function totals(jobs: UsageJob[]) {
  const waits = jobs.map((job) => job.wait).sort((a, b) => a - b);
  return {
    jobs: jobs.length,
    failed: jobs.filter((job) => job.failed).length,
    github_succeeded: jobs.filter((job) => job.conclusion === "success").length,
    github_failed: jobs.filter((job) => job.conclusion === "failure").length,
    runner_seconds: jobs.reduce((sum, job) => sum + job.runner, 0),
    wait_count: waits.length,
    wait_avg_seconds: waits.length ? Math.floor(waits.reduce((a, b) => a + b, 0) / waits.length) : 0,
    wait_p50_seconds: percentile(waits, 0.5),
    wait_p95_seconds: percentile(waits, 0.95),
    ...costs(jobs),
  };
}

function usage(query: URLSearchParams): UsageReport {
  const today = new Date().toISOString().slice(0, 10);
  const to = query.get("to") || today;
  const from = query.get("from") || new Date(Date.parse(to + "T00:00:00Z") - 29 * 86400000).toISOString().slice(0, 10);
  const group = (query.get("group") || "day") as "day" | "repository" | "pool" | "host";
  const repository = (query.get("repository") || "").trim().toLowerCase();
  const days: string[] = [];
  for (let t = Date.parse(from + "T00:00:00Z"); t <= Date.parse(to + "T00:00:00Z") && days.length < 400; t += 86400000) {
    days.push(new Date(t).toISOString().slice(0, 10));
  }
  const jobs = days.filter((day) => day <= today).flatMap(jobsOn).filter((job) => !repository || job.repository === repository);
  const groups = new Map<string, UsageJob[]>(group === "day" ? days.map((day) => [day, []]) : []);
  for (const job of jobs) groups.set(job[group], [...(groups.get(job[group]) ?? []), job]);
  const series = [...groups].map(([key, list]) => ({ key, ...totals(list) }));
  if (group === "day") series.sort((a, b) => a.key.localeCompare(b.key));
  else series.sort((a, b) => b.jobs - a.jobs || a.key.localeCompare(b.key));
  return { from, to, group, totals: totals(jobs), series, cost_rates: costRates };
}

// GET /api/usage/rightsizing (job_resources.go readRightsizing).
function rightsizing(query: URLSearchParams): RightsizingReport {
  const group = query.get("group") === "job" ? "job" : "pool";
  const days = Math.min(7, Math.max(1, Number(query.get("days")) || 7));
  const scale = (n: number) => Math.max(1, Math.round((n * days) / 7));
  // suggested: what rightsizingResource.suggest gives these peaks and limits.
  const resource = (limit: number, peak: number, ratio: number | null, verdict: string, suggested?: number) =>
    ({ limit, peak_max: peak, ...(ratio === null ? {} : { peak_ratio: ratio }), verdict, ...(suggested ? { suggested } : {}) });
  const groups = group === "pool" ? [
    { key: "default", pool: "default", jobs: scale(148), sampled_jobs: scale(131), oom_kills: 2,
      cpu: resource(2, 1.97, 0.99, "tight", 3.5), memory: resource(4096, 4096, 1, "tight", 6912) },
    { key: "build", pool: "build", jobs: scale(61), sampled_jobs: 0, oom_kills: 0 },
    { key: "build large", pool: "build", size: "large", jobs: scale(12), sampled_jobs: scale(12), oom_kills: 0,
      cpu: resource(8, 1.1, 0.14, "oversized", 2), memory: resource(16384, 3100, 0.19, "oversized", 5376) },
  ] : [
    { key: "garden-lab/papertrail runquill-18062-1-test", jobs: scale(90), sampled_jobs: scale(84), oom_kills: 0,
      cpu: resource(2, 0.38, 0.19, "oversized", 0.75), memory: resource(4096, 702, 0.17, "oversized", 1280) },
    { key: "garden-lab/forecast runquill-18060-1-forecast", jobs: scale(40), sampled_jobs: scale(35), oom_kills: 2,
      cpu: resource(2, 1.97, 0.99, "tight", 3.5), memory: resource(4096, 4096, 1, "tight", 6912) },
    { key: "garden-lab/pattern-kit runquill-18061-1-os__ubuntu2204__lint", jobs: scale(61), sampled_jobs: 0, oom_kills: 0 },
    { key: "garden-lab/first-workflow runquill-17990-1-first-job", jobs: 2, sampled_jobs: 2, oom_kills: 0,
      cpu: resource(2, 0.41, 0.21, "too_few_jobs"), memory: resource(0, 612, null, "unlimited") },
  ];
  return { group, days, groups };
}

// GET /api/elastic.
function elastic(): ElasticReport {
  const decision = (seconds: number, runner: string, resource: string, from: number, to: number, reason: string, extra = {}) =>
    ({ at: at(seconds), host: "local", runner, resource, from, to, reason, applied: true, ...extra });
  return {
    mode: "apply",
    interval_seconds: 10,
    hosts: [
      { host: "builder-west", cpus: 8, memory_mib: 16384, held_slots: 0, surplus_cpus: 3, lent_cpus: 0, surplus_memory_mib: 7680, extra_memory_mib: 0 },
      { host: "local", cpus: 8, memory_mib: 16384, held_slots: 1, surplus_cpus: 1, lent_cpus: 1, surplus_memory_mib: 3584, extra_memory_mib: 1024 },
    ],
    // The runners the loop watches: 4826 borrows a CPU and 1 GiB on local, 4824 runs on its guarantee.
    runners: [
      { host: "builder-west", runner: "runquill-demo-4824", cpus: 2, guarantee_cpus: 2, memory_mib: 4096, guarantee_memory_mib: 4096,
        cpu_usage: 0.62, memory_usage_mib: 1180 },
      { host: "local", runner: "runquill-demo-4826", cpus: 3, guarantee_cpus: 2, memory_mib: 5120, guarantee_memory_mib: 4096,
        cpu_usage: 2.41, memory_usage_mib: 4710.5 },
    ],
    decisions: [
      decision(40, "runquill-demo-4826", "cpu", 2, 3, "busy at 1.92 of 2.00 CPUs; borrowing 1.00 unused host CPUs"),
      decision(310, "runquill-demo-4826", "memory", 4096, 5120, "memory at 93% of 4096 MiB; adding 1024 MiB no other runner was promised"),
      decision(900, "runquill-demo-4817", "cpu", 3, 2, "idle at 0.40 of 2.00 guaranteed CPUs; returning 1.00 borrowed CPUs"),
      decision(1500, "runquill-demo-4810", "cpu", 4, 3, "host surplus is 1.00 CPUs but 2.00 are lent; returning 1.00 borrowed CPUs", { forced: true }),
    ],
  };
}

// GET /api/hosts/resources. Disk use appears once the viewer asks for it (?disk=1), as on a live panel.
let diskMeasuredAt: string | undefined;
function hostResources(query: URLSearchParams): ResourceReport {
  if (query.get("disk") === "1") diskMeasuredAt ??= new Date().toISOString();
  // Byte counts are int64 on the server.
  const gib = (n: number) => Math.round(n * 1024 ** 3);
  const disk = (images: number, imageBytes: number, volumes: number, cacheBytes: number) =>
    diskMeasuredAt ? { disk: { images, image_bytes: gib(imageBytes), cache_volumes: volumes, cache_bytes: gib(cacheBytes) } } : {};
  const reserved = (runners: number, cpus: number, memory: number) =>
    ({ runners, runner_cpus: cpus, runner_memory_bytes: gib(memory), cpus: runners * cpus, memory_bytes: gib(runners * memory) });
  return {
    disk_measuring: false,
    disk_measured_at: diskMeasuredAt,
    hosts: [
      { host: "local", cpus: 8, memory_bytes: gib(16), reserved: { ...reserved(1, 3, 5), runner_cpus: 2, runner_memory_bytes: gib(4) },
        usage: { cpus: 1.92, memory_bytes: gib(4.6) }, ...disk(2, 3.1, 4, 2.4) },
      { host: "builder-west", cpus: 8, memory_bytes: gib(16), reserved: reserved(1, 2, 4), ...disk(1, 1.6, 2, 0.8) },
      { host: "builder-east", cpus: 16, memory_bytes: gib(32), reserved: reserved(0, 2, 4), ...disk(0, 0, 0, 0) },
      { host: "agent://edge-1", unavailable: "agent", reserved: reserved(0, 0, 0) },
    ],
  };
}

// GET /api/runners/{name}/logs: the runner container's output as plain text with Docker timestamps. The sample panel
// cannot stream, so every runner answers with the same fixed lines (v1 demo/logs.js).
function logs(name: string, query: URLSearchParams) {
  const tail = Math.min(2000, Number(query.get("tail") ?? 200));
  const start = Date.now() - 180 * 1000;
  const stamp = (seconds: number) => new Date(start + seconds * 1000).toISOString().replace("Z", "000000Z");
  const job = name.replace(/^runquill-demo-/, "");
  const lines: [number, string][] = [
    [0, "Runquill runner entrypoint: configuring ephemeral runner " + name],
    [1, "\u001b[1m√ Connected to GitHub\u001b[0m"],
    [2, ""],
    [2, "Current runner version: '2.329.0'"],
    [2, "2026-11-19 09:14:02Z: Listening for Jobs"],
    [4, "2026-11-19 09:14:04Z: Running job: build (job " + job + ")"],
    [5, "\u001b[32m[RUNNER 2026-11-19 09:14:05Z INFO JobDispatcher]\u001b[0m Successfully renew job request " + job + ", job is valid till 2026-11-19 09:24:05Z"],
    [35, "\u001b[32m[RUNNER 2026-11-19 09:14:35Z INFO JobDispatcher]\u001b[0m Successfully renew job request " + job + ", job is valid till 2026-11-19 09:24:35Z"],
    [65, "\u001b[33m[WORKER 2026-11-19 09:15:05Z WARN ProcessInvokerWrapper]\u001b[0m Process exited with code 0 after 59.8s"],
    [95, "\u001b[32m[RUNNER 2026-11-19 09:15:35Z INFO JobDispatcher]\u001b[0m Successfully renew job request " + job + ", job is valid till 2026-11-19 09:25:35Z"],
  ];
  return lines.slice(-tail || lines.length).map(([at, text]) => stamp(at) + " " + text).join("\n") + "\n";
}

// GET /api/backups/status (v1 demo/backups.js).
function backups() {
  const at = (seconds: number) => new Date(Date.now() - seconds * 1000).toISOString();
  return {
    scheduled: true,
    interval_seconds: 86400,
    directory: "/var/lib/runquill/backups",
    keep: 7,
    sealing: true,
    remote: { configured: true, bucket: "garden-lab-backups", endpoint_host: "s3.example.com", region: "us-east-1", keep: 30 },
    last: {
      last_attempt: at(5400), last_success: at(5400), name: "runquill-queue-20261119T030000Z.sqlite3.sealed", size: 2883584, sealed: true,
      remote: "uploaded", remote_at: at(5390),
    },
    verification: { name: "runquill-queue-20261119T030000Z.sqlite3.sealed", checked_at: at(1800), ok: true },
  };
}

// The migration preview (v1 demo/migrate.js). The sample panel answers GET only, so this stands in for a
// POST /api/migrate/preview answer (same shape). The Go rewriter (rewriteWorkflow, unifiedDiff) produced it for the mapping
// ubuntu-latest -> default, ubuntu-24.04 -> build.
const ci = ".github/workflows/ci.yml";
const nightly = ".github/workflows/nightly.yml";
const release = ".github/workflows/release.yml";
const migratePreview = {
  repository: "garden-lab/papertrail",
  base: "main",
  head: "4f3c2a91d0b7e6f5a4c3b2a1908f7e6d5c4b3a29",
  hash: "9b1e4c7a2f6d3e8b0a5c9d1f7e2b6a4c8d0e3f5a7b9c1d2e4f6a8b0c2d4e6f80",
  files: [
    {
      path: ci,
      changed: true,
      diff: "--- a/.github/workflows/ci.yml\n+++ b/.github/workflows/ci.yml\n@@ -4,7 +4,7 @@\n   pull_request:\n jobs:\n   test:\n-    runs-on: ubuntu-latest\n+    runs-on: ${{ format('runquill-{0}-{1}-test-{2}', github.run_id, github.run_attempt, strategy.job-index) }}\n     strategy:\n       matrix:\n         go: [\"1.24\", \"1.25\"]\n@@ -12,7 +12,7 @@\n       - uses: actions/checkout@v4\n       - run: go test ./...\n   build:\n-    runs-on: ubuntu-24.04\n+    runs-on: ${{ format('runquill-{0}-{1}-pool__build__build', github.run_id, github.run_attempt) }}\n     steps:\n       - uses: actions/checkout@v4\n       - run: make\n",
      jobs: [
        { file: ci, job: "test", line: 7, labels: ["ubuntu-latest"], changed: true, code: "changed",
          runs_on: "${{ format('runquill-{0}-{1}-test-{2}', github.run_id, github.run_attempt, strategy.job-index) }}" },
        { file: ci, job: "build", line: 15, labels: ["ubuntu-24.04"], changed: true, code: "changed",
          runs_on: "${{ format('runquill-{0}-{1}-pool__build__build', github.run_id, github.run_attempt) }}" },
        { file: ci, job: "docs", line: 20, labels: ["${{ inputs.os }}"], changed: false, code: "expression", reason: "runs-on is an expression" },
        { file: ci, job: "macos", line: 24, labels: ["macos-latest"], changed: false, code: "unmapped", reason: "no mapping matches these runs-on labels" },
      ],
    },
    { path: nightly, changed: false, refused: "the file indents with tabs", jobs: null },
    {
      path: release,
      changed: true,
      diff: "--- a/.github/workflows/release.yml\n+++ b/.github/workflows/release.yml\n@@ -4,8 +4,7 @@\n     tags: [\"v*\"]\n jobs:\n   publish:\n-    runs-on:\n-      - ubuntu-latest\n+    runs-on: ${{ format('runquill-{0}-{1}-publish', github.run_id, github.run_attempt) }}\n     steps:\n       - run: ./release.sh\n   deploy:\n",
      jobs: [
        { file: release, job: "publish", line: 7, labels: ["ubuntu-latest"], changed: true, code: "changed",
          runs_on: "${{ format('runquill-{0}-{1}-publish', github.run_id, github.run_attempt) }}" },
        { file: release, job: "deploy", line: 11, changed: false, code: "reusable-call", reason: "the job calls a reusable workflow" },
        { file: release, job: "sign", line: 14, labels: ["self-hosted", "signing"], changed: false, code: "self-hosted",
          reason: "the job already targets self-hosted runners" },
      ],
    },
  ],
};

const routes: Record<string, (query: URLSearchParams) => unknown> = {
  "GET /api/jobs": history,
  "GET /api/usage": usage,
  "GET /api/usage/rightsizing": rightsizing,
  "GET /api/elastic": elastic,
  "GET /api/hosts/resources": hostResources,
  "GET /api/backups/status": backups,
  "GET /api/migrate/status": () => ({ ready: true, required: ["contents", "pull_requests", "workflows"], missing: [] }),
  // Not a server route: the sample preview, read with GET because the sample panel answers nothing else.
  "GET /api/migrate/preview": () => migratePreview,
};

/** A GET's sample answer, or undefined (the request is refused like any other in the sample panel). */
export function answer(path: string, query: URLSearchParams): unknown {
  const job = /^\/api\/jobs\/(\d+)$/.exec(path);
  if (job) return detail(Number(job[1])) ?? null;
  const runner = /^\/api\/runners\/([^/]+)\/logs$/.exec(path);
  if (runner) return logs(decodeURIComponent(runner[1]), query);
  return routes["GET " + path]?.(query) ?? metricsAnswer(path, query);
}
