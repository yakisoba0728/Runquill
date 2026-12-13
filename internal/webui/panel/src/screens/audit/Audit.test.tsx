import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { parse } from "../../router";
import Audit, { auditActions } from "./Audit";

window.matchMedia ??= ((query: string) => ({ matches: false, media: query, addEventListener() {}, removeEventListener() {} })) as never;

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

// Every action the manager records (internal/app: a.change, auditPanel and recordAudit calls).
const serverActions = [
  "session.login", "session.logout", "session.logout_others", "user.bootstrap", "user.set.viewer", "user.set.operator",
  "user.set.admin", "user.disable", "token.create", "token.revoke", "host.cordon", "host.uncordon", "job.cancel", "job.retry",
  "settings.update", "queue.backup", "queue.backup.verify", "migrate.request", "migrate.open", "migrate.failed", "runner.logs",
  "worker.enrollment.create", "worker.enrollment.rotate", "worker.enrollment.use", "worker.credentials.revoke", "host.forget",
];

// The server's rule (panel_controls.go audit): exact, or a prefix when the filter ends with a dot.
const matches = (filter: string, action: string) => filter === action || (filter.endsWith(".") && action.startsWith(filter));

const entry = (id: number, action: string) => ({ id, actor: 7, actor_login: "octocat", action, target: "t-" + id, occurred_at: 1800000000 });

describe("audit log", () => {
  it("has a filter for every recorded action", () => {
    const filters = auditActions.map(([value]) => value).filter(Boolean);
    expect(serverActions.filter((action) => !filters.some((filter) => matches(filter, action)))).toEqual([]);
    const backups = auditActions.find(([, label]) => label === "Queue backups")![0];
    expect(["queue.backup", "queue.backup.verify"].every((action) => matches(backups, action))).toBe(true);
    const enrollments = auditActions.find(([, label]) => label === "Worker enrollments")![0];
    expect(["worker.enrollment.create", "worker.enrollment.rotate"].every((action) => matches(enrollments, action))).toBe(true);
  });

  it("names the manager as the actor of entries without a panel user", async () => {
    vi.stubGlobal("fetch", vi.fn(() => Promise.resolve(Response.json([
      { id: 2, actor: 0, action: "worker.enrollment.use", target: "agent://builder", occurred_at: 1800000000 },
      { id: 1, actor: 42, action: "token.create", target: "t-1", occurred_at: 1800000000 },
    ]))));
    render(<Audit route={parse("#/audit")!} />);
    expect(await screen.findByText("System")).toBeTruthy();
    expect(screen.getByText("GitHub ID 42")).toBeTruthy();
    expect(screen.queryByText("GitHub ID 0")).toBeNull();
  }, 30000);

  it("does not add older rows of the previous filter once the filter changes", async () => {
    let older: (response: Response) => void = () => {};
    vi.stubGlobal("fetch", vi.fn((path: string) => {
      if (path.includes("before=")) return new Promise<Response>((resolve) => (older = resolve));
      const job = path.includes("action=job.");
      return Promise.resolve(Response.json(Array.from({ length: 50 }, (_, i) => entry((job ? 500 : 100) - i, job ? "job.retry" : "token.create"))));
    }));
    const { rerender } = render(<Audit route={parse("#/audit")!} />);
    fireEvent.click(await screen.findByRole("button", { name: "Load older entries" }));
    rerender(<Audit route={parse("#/audit?action=job.")!} />);
    await screen.findByText("t-500");
    await act(async () => older(Response.json([entry(50, "token.create")])));
    expect(screen.queryByText("t-50")).toBeNull();
    expect(screen.queryByText("t-100")).toBeNull();
  }, 30000);
});
