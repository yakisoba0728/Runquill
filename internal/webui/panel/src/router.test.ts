import { act, renderHook } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { changesScreen, format, moved, navigate, parse, resolve, useHash, useLeaveGuard, withParams } from "./router";

const all = ["", "jobs", "infra/hosts", "infra/runners", "incidents", "monitor", "alerts/channels", "alerts/rules", "alerts/silences",
  "alerts/deliveries", "usage", "admin/settings", "admin/team", "admin/audit", "admin/backups", "admin/migrate", "tokens"];
const viewer = ["", "jobs", "infra/hosts", "infra/runners", "incidents", "monitor", "usage", "tokens"];

describe("router", () => {
  it("parses screen, id, sub and query", () => {
    const route = parse("#/jobs/4828?tab=history")!;
    expect([route.screen, route.id, route.sub, route.params.get("tab")]).toEqual(["jobs", "4828", undefined, "history"]);
    const logs = parse("#/infra/runners/runquill-demo-1/logs")!;
    expect([logs.screen, logs.id, logs.sub]).toEqual(["infra/runners", "runquill-demo-1", "logs"]);
    expect(parse("#/admin/settings")!.screen).toBe("admin/settings");
  });

  it("reads home from an empty address, with or without a query", () => {
    expect(parse("")!.screen).toBe("");
    expect(parse("#/")!.screen).toBe("");
    const home = parse("#/?range=6h")!;
    expect([home.screen, home.params.get("range")]).toEqual(["", "6h"]);
    expect(format(home)).toBe("#/?range=6h");
  });

  it("decodes an encoded host name as one id", () => {
    expect(parse("#/infra/hosts/agent%3A%2F%2Fedge-1")!.id).toBe("agent://edge-1");
  });

  it("ignores an in-page anchor", () => {
    expect(parse("#main")).toBeNull();
    expect(resolve("#main", all, true)).toBeNull();
  });

  // panel-v3.md §4: every v2 address keeps working, with its id, sub-page and query.
  it.each([
    ["#/overview", "#/"],
    ["#/overview?section=github-connection", "#/?section=github-connection"],
    ["#/hosts", "#/infra/hosts"],
    ["#/hosts/agent%3A%2F%2Fedge-1?tab=pools", "#/infra/hosts/agent%3A%2F%2Fedge-1?tab=pools"],
    ["#/runners", "#/infra/runners"],
    ["#/runners/runquill-demo-4826", "#/infra/runners/runquill-demo-4826"],
    ["#/runners/runquill-demo-4826/logs", "#/infra/runners/runquill-demo-4826/logs"],
    ["#/settings", "#/admin/settings"],
    ["#/settings?section=notify", "#/admin/settings?section=notify"],
    ["#/team", "#/admin/team"],
    ["#/audit", "#/admin/audit"],
    ["#/backups", "#/admin/backups"],
    ["#/migrate", "#/admin/migrate"],
    ["#/infra", "#/infra/hosts"],
    ["#/admin", "#/admin/settings"],
    ["#/alerts", "#/alerts/channels"],
  ])("moves the v2 address %s to %s", (from, to) => {
    expect(resolve(from, all, true)?.redirect).toBe(to);
  });

  it.each([
    ["#/queue", "#/jobs"],
    ["#/queue?job=4828", "#/jobs/4828"],
    ["#/jobs?job=4828", "#/jobs/4828"],
    ["#/runners?runner=runquill-demo-4826", "#/infra/runners/runquill-demo-4826"],
    ["#/logs", "#/infra/runners"],
    ["#/logs?runner=r1", "#/infra/runners/r1/logs"],
    ["#/hosts?host=agent://edge-1", "#/infra/hosts/agent%3A%2F%2Fedge-1"],
  ])("rewrites the v1 address %s", (from, to) => {
    expect(resolve(from, all, true)?.redirect).toBe(to);
  });

  it("keeps a v3 address as it is", () => {
    expect(resolve("#/jobs?tab=history", all, true)).toEqual({ route: parse("#/jobs?tab=history") });
    expect(resolve("#/jobs/4828", all, true)?.redirect).toBeUndefined();
    expect(resolve("#/", all, true)?.redirect).toBeUndefined();
    expect(resolve("#/infra/runners/r1/logs", all, true)?.redirect).toBeUndefined();
    expect(resolve("#/incidents/42", viewer, false)?.redirect).toBeUndefined();
  });

  it("sends the team screen to tokens for non-admins", () => {
    expect(resolve("#/team", viewer, false)?.redirect).toBe("#/tokens");
    expect(resolve("#/admin/team", viewer, false)?.redirect).toBe("#/tokens");
    expect(resolve("#/team", all, true)?.redirect).toBe("#/admin/team");
    expect(resolve("#/admin/team", all, true)?.redirect).toBeUndefined();
  });

  it("opens home for an unknown, forbidden or empty address", () => {
    expect(resolve("#/nope", viewer, false)?.redirect).toBe("#/");
    expect(resolve("#/settings", viewer, false)?.redirect).toBe("#/");
    expect(resolve("#/admin/backups", viewer, false)?.redirect).toBe("#/");
    expect(resolve("", viewer, false)?.redirect).toBeUndefined();
  });

  it("opens the first administration screen the sample panel shows", () => {
    const sample = ["", "jobs", "admin/backups", "admin/migrate"];
    expect(resolve("#/admin", sample, false)?.redirect).toBe("#/admin/backups");
    expect(resolve("#/admin", all, true)?.redirect).toBe("#/admin/settings");
    expect(resolve("#/settings", sample, false)?.redirect).toBe("#/");
  });

  it("maps every moved v2 screen to a v3 screen", () => {
    for (const target of Object.values(moved)) expect(all).toContain(target);
  });

  it("formats a route and patches its params", () => {
    const route = parse("#/infra/hosts/agent%3A%2F%2Fedge-1?tab=pools")!;
    expect(format(route)).toBe("#/infra/hosts/agent%3A%2F%2Fedge-1?tab=pools");
    expect(format(withParams(route, { tab: null, q: "a b" }))).toBe("#/infra/hosts/agent%3A%2F%2Fedge-1?q=a+b");
    expect(format(withParams(parse("#/jobs?q=x")!, { q: "" }))).toBe("#/jobs");
  });

  it("moves focus to the heading only when the screen changes", () => {
    expect(changesScreen("jobs", "#/jobs/4828")).toBe(false);
    expect(changesScreen("jobs", "#/jobs?tab=history")).toBe(false);
    expect(changesScreen("", "#/jobs/4828")).toBe(true);
    expect(changesScreen("infra/hosts", "#/infra/hosts/local")).toBe(false);
    expect(changesScreen("infra/hosts", "#/infra/runners")).toBe(true);
    expect(changesScreen("jobs", "#main")).toBe(false);
  });

  it("holds a guarded screen: undoes the move, then retry leaves", async () => {
    const changed = () => new Promise((resolve) => addEventListener("hashchange", resolve, { once: true }));
    act(() => navigate("#/admin/settings", { replace: true }));
    const blocked = vi.fn();
    const { result, rerender } = renderHook(({ dirty }) => {
      useLeaveGuard(dirty, blocked);
      return useHash();
    }, { initialProps: { dirty: true } });

    location.hash = "#/jobs";
    await act(changed);
    expect(blocked).toHaveBeenCalledOnce();
    expect([location.hash, result.current]).toEqual(["#/admin/settings", "#/admin/settings"]);

    // A move inside the screen is not leaving it.
    location.hash = "#/admin/settings?x=1";
    await act(changed);
    expect(result.current).toBe("#/admin/settings?x=1");

    const retry = blocked.mock.calls[0][0] as () => void;
    act(retry);
    await act(changed);
    expect(result.current).toBe("#/jobs");

    rerender({ dirty: false });
    location.hash = "#/usage";
    await act(changed);
    expect(result.current).toBe("#/usage");
    expect(blocked).toHaveBeenCalledOnce();
  });
});
