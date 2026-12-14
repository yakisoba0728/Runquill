import { describe, expect, it } from "vitest";
import { groupRows, pickGrouping } from "./group";
import { activeView, dropView, pickParams, putView, readColumns, readViews, viewHref, viewsKey, writeColumns, writeViews, type SavedView } from "./views";

function memory() {
  const items = new Map<string, string>();
  return { getItem: (key: string) => items.get(key) ?? null, setItem: (key: string, value: string) => void items.set(key, value), items };
}

describe("saved views", () => {
  it("saves the filters, from/to and columns under a name per user, and opens them again", () => {
    const storage = memory();
    const params = new URLSearchParams("tab=history&outcome=failed&from=1765700000&to=1765703600&group=pool&extra=1");
    const view: SavedView = { name: " Failed builds ", params: pickParams(params), columns: { history: { host: false, started: false } } };
    const views = putView([], view);
    expect(writeViews(storage, "octocat", views)).toBe(true);
    expect(readViews(storage, "hubot")).toEqual([]);
    const [saved] = readViews(storage, "octocat");
    expect(saved).toEqual({
      name: "Failed builds", params: { tab: "history", outcome: "failed", from: "1765700000", to: "1765703600", group: "pool" },
      columns: { history: { host: false, started: false } },
    });
    expect(viewHref(saved)).toBe("#/jobs?tab=history&outcome=failed&from=1765700000&to=1765703600&group=pool");
    // The screen shows the view when its params and columns match; another column layout is not the view.
    expect(activeView([saved], params, { history: { host: false, started: false } })).toBe(saved);
    expect(activeView([saved], params, {})).toBeUndefined();
  });

  it("replaces a view of the same name, sorts by name, deletes, and skips damaged entries", () => {
    let views = putView([], { name: "b", params: { q: "1" }, columns: {} });
    views = putView(views, { name: "A", params: { q: "2" }, columns: {} });
    views = putView(views, { name: "B", params: { q: "3" }, columns: {} });
    expect(views.map((view) => [view.name, view.params.q])).toEqual([["A", "2"], ["B", "3"]]);
    expect(dropView(views, "A").map((view) => view.name)).toEqual(["B"]);

    const storage = memory();
    storage.setItem(viewsKey("octocat"), JSON.stringify([{ name: "" }, 4, { name: "ok", params: { tab: "running", bad: "x" }, columns: { live: { pool: true } } }]));
    expect(readViews(storage, "octocat")).toEqual([{ name: "ok", params: { tab: "running" }, columns: {} }]);
    storage.setItem(viewsKey("octocat"), "{not json");
    expect(readViews(storage, "octocat")).toEqual([]);
    expect(readViews(undefined, "octocat")).toEqual([]);
  });

  it("keeps the column layout per user, and treats a missing tab as the waiting tab", () => {
    const storage = memory();
    writeColumns(storage, "octocat", { live: { host: false, reason: true } });
    expect(readColumns(storage, "octocat")).toEqual({ live: { host: false } });
    const waiting: SavedView = { name: "Waiting", params: { tab: "waiting", pool: "build" }, columns: {} };
    expect(activeView([waiting], new URLSearchParams("pool=build"), {})).toBe(waiting);
  });
});

describe("grouping", () => {
  it("groups by repository, workflow or pool, named groups first in order", () => {
    const rows = [
      { id: 1, repository: "garden-lab/b", pool: "build", workflow_name: "CI" },
      { id: 2, repository: "garden-lab/a" },
      { id: 3, repository: "garden-lab/b", workflow_name: "Nightly" },
      { id: 4, repository: "garden-lab/a", workflow_name: "CI", pool: "default" },
    ];
    const ids = (by: Parameters<typeof groupRows>[1]) => groupRows(rows, by).map((group) => [group.key, group.rows.map((row) => row.id)]);
    expect(ids("repository")).toEqual([["garden-lab/a", [2, 4]], ["garden-lab/b", [1, 3]]]);
    expect(ids("workflow")).toEqual([["CI", [1, 4]], ["Nightly", [3]], ["", [2]]]);
    expect(ids("pool")).toEqual([["build", [1]], ["default", [2, 3, 4]]]);
    expect(pickGrouping("pool")).toBe("pool");
    expect(pickGrouping("host")).toBeNull();
  });
});
