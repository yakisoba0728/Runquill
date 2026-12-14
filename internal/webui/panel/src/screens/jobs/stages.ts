// The job's stage timeline (panel-v3.md §5.2): discovery → lease → JIT registration → runner start → GitHub assignment →
// execution → cleanup, each drawn from two moments the server records (statusJobTiming, the job's finish and cleanup).
// A stage whose ends are not both known is left out. A job still in the queue or running has one ongoing stage, from
// its last recorded moment to now. Turned into Stratum StageBar data by the pane (JobDetail.tsx).
import type { JobTiming } from "../../types";

export const stageKeys = ["discovery", "lease", "jit", "launch", "assign", "execution", "cleanup"] as const;
export type StageKey = (typeof stageKeys)[number];

/** English i18n keys. */
export const stageLabels: Record<StageKey, string> = {
  discovery: "Discovery", lease: "Lease", jit: "JIT registration", launch: "Runner start", assign: "GitHub assignment",
  execution: "Execution", cleanup: "Cleanup",
};

/** The latency series (p95 per pool) that say how long a stage usually takes; the other stages have none. */
export const stageSeries: Partial<Record<StageKey, string>> = {
  lease: "latency.scheduler_wait", assign: "latency.github_assign", execution: "latency.execution",
};

export interface JobStage {
  key: StageKey;
  /** ms from the first moment (created on GitHub, else discovered). */
  start: number;
  duration: number;
  /** Still going: the duration runs to now. */
  ongoing: boolean;
}

export interface StageMoments {
  timing?: JobTiming;
  /** When Runquill saw the job finish (the history's finished_at), for a job without GitHub's completion time. */
  finishedAt?: string | null;
  cleanedAt?: string | null;
  /** Set for a job that is not over yet: the last known stage runs to this moment (ms). */
  now?: number;
}

const ms = (value?: string | null) => {
  const at = value ? Date.parse(value) : NaN;
  return Number.isFinite(at) ? at : null;
};

/** The stages of a job, in order, with the first moment they count from; null when no moment is known. */
export function jobStages({ timing = {}, finishedAt, cleanedAt, now }: StageMoments): { origin: number; stages: JobStage[] } | null {
  const created = ms(timing.github_created_at);
  const discovered = ms(timing.discovered_at);
  const origin = created ?? discovered;
  if (origin === null) return null;
  const jit = !!timing.jit_requested_at;
  // Each stage runs from one moment to the next. Jobs from before the JIT timestamps have one queue span (discovered →
  // provisioned) and one start span (provisioned → started on GitHub).
  const moments: [StageKey, number | null][] = [
    ["discovery", created],
    ["lease", discovered],
    ...(jit
      ? [["jit", ms(timing.jit_requested_at)], ["launch", ms(timing.jit_registered_at)], ["assign", ms(timing.runner_launch_at)]] as [StageKey, number | null][]
      : [["assign", ms(timing.provisioned_at)]] as [StageKey, number | null][]),
    ["execution", ms(timing.github_started_at)],
    ["cleanup", ms(timing.github_completed_at) ?? ms(finishedAt)],
  ];
  const end = ms(cleanedAt);
  const stages: JobStage[] = [];
  const last = moments.reduce((found, [, at], i) => (at === null ? found : i), -1);
  moments.forEach(([key, from], i) => {
    if (from === null) return;
    const to = i + 1 < moments.length ? moments[i + 1][1] : end;
    if (to !== null && to >= from) stages.push({ key, start: from - origin, duration: to - from, ongoing: false });
    // The stage after the last recorded moment is the one the job is in now.
    else if (to === null && i === last && now !== undefined && now >= from) {
      stages.push({ key, start: from - origin, duration: now - from, ongoing: true });
    }
  });
  return { origin, stages };
}

/** A stage's usual duration from its p95 series' points: their mean (ms), or undefined without one. */
export function typicalP95(points?: [number, number | null][]) {
  const known = (points ?? []).map(([, value]) => value).filter((value): value is number => value !== null && Number.isFinite(value));
  return known.length ? (known.reduce((a, b) => a + b, 0) / known.length) * 1000 : undefined;
}
