import { act, cleanup, render, renderHook, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { setUser } from "../../session";
import { JobRowMenu, useHistory } from "./Jobs";

window.matchMedia ??= ((query: string) => ({ matches: false, media: query, addEventListener() {}, removeEventListener() {} })) as never;

afterEach(() => {
  cleanup();
  setUser(null);
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("waiting row menu", () => {
  it("drops Retry now once the retry time passes, without the screen re-rendering", async () => {
    setUser({ login: "octocat", role: "operator" });
    const job = { id: 4828, repository: "garden-lab/x", status: "RETRY", retry_at: new Date(Date.now() + 5000).toISOString() };
    render(<JobRowMenu job={job} onAction={() => {}} />);
    // jsdom cannot open the menu's popover, so the items are read while it is closed (hidden).
    const item = (name: string) => screen.queryByRole("menuitem", { name, hidden: true });
    expect(screen.getByRole("button", { name: "Actions for job 4828" })).toBeTruthy();
    expect(item("Retry now")).toBeTruthy();
    await waitFor(() => expect(item("Retry now")).toBeNull(), { timeout: 10000 });
    expect(item("Cancel job")).toBeTruthy();
  }, 30000);
});

describe("job history", () => {
  it("loads older pages in the first page's time window, however much later", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(Date.parse("2026-11-28T12:00:00Z"));
    const paths: string[] = [];
    vi.stubGlobal("fetch", vi.fn(async (path: string) => {
      paths.push(path);
      const page = paths.length === 1 ? { jobs: [{ id: 30, repository: "a/b", outcome: "finished" }], next: 30 }
        : { jobs: [{ id: 20, repository: "a/b", outcome: "finished" }] };
      return new Response(JSON.stringify(page), { status: 200 });
    }));
    const params = new URLSearchParams("range=3600&outcome=finished");
    const { result } = renderHook(() => useHistory(params, true, 0));
    await waitFor(() => expect(result.current.next).toBe(30));
    // Ten minutes later: since must not move, or jobs queued in between would be skipped.
    vi.setSystemTime(Date.parse("2026-11-28T12:10:00Z"));
    act(() => result.current.loadMore());
    await waitFor(() => expect(result.current.rows.map((job) => job.id)).toEqual([30, 20]));
    const query = (path: string) => new URL(path, "http://panel/").searchParams;
    expect(query(paths[0]).get("since")).toBe(String(Date.parse("2026-11-28T12:00:00Z") / 1000 - 3600));
    expect(query(paths[1]).get("since")).toBe(query(paths[0]).get("since"));
    expect(query(paths[1]).get("outcome")).toBe("finished");
    expect(query(paths[1]).get("before")).toBe("30");
    expect(result.current.next).toBe(0);
  });
});
