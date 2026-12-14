// Grouping the jobs table (panel-v3.md §5.2): ?group=repository|workflow|pool puts the rows of one repository, workflow
// or worker pool together, groups in name order and the rows of each in their list order.

export const groupings = ["repository", "workflow", "pool"] as const;
export type Grouping = (typeof groupings)[number];

/** English i18n keys. */
export const groupingLabels: Record<Grouping, string> = { repository: "Repository", workflow: "Workflow", pool: "Pool" };

export const pickGrouping = (value: string | null): Grouping | null => (groupings.includes(value as Grouping) ? value as Grouping : null);

interface Groupable {
  repository: string;
  pool?: string;
  workflow_name?: string;
}

/** The value a job is grouped by: a missing pool is the default pool, a missing workflow name is "". */
export function groupKey(job: Groupable, by: Grouping): string {
  if (by === "repository") return job.repository;
  if (by === "pool") return job.pool || "default";
  return job.workflow_name ?? "";
}

export interface Group<T> {
  key: string;
  rows: T[];
}

/** The rows in groups, named groups in order and the unnamed one ("") last. */
export function groupRows<T extends Groupable>(rows: readonly T[], by: Grouping): Group<T>[] {
  const groups = new Map<string, T[]>();
  for (const row of rows) {
    const key = groupKey(row, by);
    const list = groups.get(key);
    if (list) list.push(row);
    else groups.set(key, [row]);
  }
  return [...groups].map(([key, list]) => ({ key, rows: list }))
    .sort((a, b) => (a.key === "") !== (b.key === "") ? (a.key === "" ? 1 : -1) : a.key.localeCompare(b.key));
}
