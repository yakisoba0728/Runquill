import { afterEach, describe, expect, it } from "vitest";
import { setUser } from "../../session";
import { jobActions } from "./JobDetail";

afterEach(() => setUser(null));

describe("job actions", () => {
  const now = Date.parse("2026-11-28T12:00:00Z");
  const job = (retry_at?: string) => ({ id: 1, repository: "garden-lab/x", status: retry_at ? "RETRY" : "WAITING", retry_at });

  it("offers retry only while the retry delay is still to run", () => {
    setUser({ login: "octocat", role: "operator" });
    expect(jobActions(job("2026-11-28T12:00:30Z"), undefined, now)).toEqual(["retry", "cancel"]);
    expect(jobActions(job("2026-11-28T11:59:59Z"), undefined, now)).toEqual(["cancel"]); // the server would answer 409
    expect(jobActions(job(), undefined, now)).toEqual(["cancel"]);
    expect(jobActions(undefined, { id: 1, repository: "garden-lab/x", outcome: "waiting", retry_at: "2026-11-28T12:05:00Z" }, now))
      .toEqual(["retry", "cancel"]);
  });

  it("offers nothing to viewers", () => {
    setUser({ login: "octocat", role: "viewer" });
    expect(jobActions(job("2026-11-28T12:00:30Z"), undefined, now)).toEqual([]);
  });
});
