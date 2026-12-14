import { describe, expect, it } from "vitest";
import { jobStages, typicalP95 } from "./stages";

const at = (seconds: number) => new Date(Date.UTC(2026, 11, 14, 12, 0, 0) + seconds * 1000).toISOString();
const list = (result: ReturnType<typeof jobStages>) => result?.stages.map(({ key, start, duration, ongoing }) => [key, start, duration, ongoing]);

describe("job stages", () => {
  it("draws all seven stages of a finished job from its moments", () => {
    const result = jobStages({
      timing: {
        github_created_at: at(0), discovered_at: at(1), jit_requested_at: at(3.5), jit_registered_at: at(4.7), runner_launch_at: at(6),
        provisioned_at: at(6), github_started_at: at(9), github_completed_at: at(69),
      },
      finishedAt: at(70), cleanedAt: at(72),
    });
    expect(result?.origin).toBe(Date.parse(at(0)));
    expect(list(result)).toEqual([
      ["discovery", 0, 1000, false], ["lease", 1000, 2500, false], ["jit", 3500, 1200, false], ["launch", 4700, 1300, false],
      ["assign", 6000, 3000, false], ["execution", 9000, 60000, false], ["cleanup", 69000, 3000, false],
    ]);
  });

  it("uses the queue and start spans of a job from before the JIT timestamps, and the finish when GitHub sent no completion", () => {
    const result = jobStages({
      timing: { github_created_at: at(0), discovered_at: at(2), provisioned_at: at(10), github_started_at: at(14) },
      finishedAt: at(80), cleanedAt: at(83),
    });
    expect(list(result)).toEqual([
      ["discovery", 0, 2000, false], ["lease", 2000, 8000, false], ["assign", 10000, 4000, false], ["execution", 14000, 66000, false],
      ["cleanup", 80000, 3000, false],
    ]);
  });

  it("runs the current stage to now for a job that is not over, and leaves out stages with a missing end", () => {
    const now = Date.parse(at(40));
    expect(list(jobStages({ timing: { github_created_at: at(0), discovered_at: at(1) }, now }))).toEqual([
      ["discovery", 0, 1000, false], ["lease", 1000, 39000, true],
    ]);
    // Running: execution goes on. Without now (a finished job) nothing is ongoing.
    const running = { github_created_at: at(0), discovered_at: at(1), jit_requested_at: at(2), jit_registered_at: at(3), runner_launch_at: at(4), github_started_at: at(5) };
    expect(list(jobStages({ timing: running, now }))?.at(-1)).toEqual(["execution", 5000, 35000, true]);
    expect(list(jobStages({ timing: running }))?.at(-1)).toEqual(["assign", 4000, 1000, false]);
    // A missing middle moment drops the stages on both sides of it.
    const gap = { ...running, jit_registered_at: null };
    expect(list(jobStages({ timing: gap }))?.map(([key]) => key)).toEqual(["discovery", "lease", "assign"]);
    expect(jobStages({ timing: {} })).toBeNull();
  });

  it("takes the mean of a p95 series as the usual duration, in ms", () => {
    expect(typicalP95([[0, 2], [300, null], [600, 4]])).toBe(3000);
    expect(typicalP95([[0, null]])).toBeUndefined();
    expect(typicalP95(undefined)).toBeUndefined();
  });
});
