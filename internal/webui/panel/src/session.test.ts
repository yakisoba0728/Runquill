import { act, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { request } from "./api";
import { can, checkUser, setUser, useUser, watchUser } from "./session";

let role = "admin";
let hidden = false;

beforeEach(() => {
  role = "admin";
  hidden = false;
  Object.defineProperty(document, "hidden", { configurable: true, get: () => hidden });
  vi.stubGlobal("fetch", vi.fn(async (path: string) => (path.endsWith("/api/me")
    ? new Response(JSON.stringify({ github_id: 7, login: "octocat", role }), { status: 200 })
    : new Response("Your panel permissions changed. Reload and try again.", { status: 403 }))));
  setUser({ github_id: 7, login: "octocat", role: "admin" });
});

afterEach(() => {
  vi.unstubAllGlobals();
  setUser(null);
});

const meReads = () => vi.mocked(fetch).mock.calls.filter(([path]) => String(path).endsWith("/api/me")).length;

describe("session", () => {
  it("stores a changed role read again from /api/me and tells the shell", async () => {
    let renders = 0;
    const { result } = renderHook(() => {
      renders++;
      return useUser();
    });
    expect(result.current?.role).toBe("admin");
    role = "operator";
    await act(checkUser);
    expect(result.current?.role).toBe("operator");
    expect(can("admin")).toBe(false);
    expect(can("operator")).toBe(true);
    // The same role keeps the stored user, so nothing re-renders.
    const seen = renders;
    await act(checkUser);
    expect(renders).toBe(seen);
  });

  it("checks the role after a 403 and when the tab shows again, until stopped", async () => {
    const stop = watchUser();
    role = "viewer";
    await expect(request("./api/settings")).rejects.toMatchObject({ status: 403 });
    await vi.waitFor(() => expect(can("operator")).toBe(false));
    expect(meReads()).toBe(1);

    role = "operator";
    hidden = true;
    document.dispatchEvent(new Event("visibilitychange"));
    expect(meReads()).toBe(1); // hidden: nothing to show yet
    hidden = false;
    document.dispatchEvent(new Event("visibilitychange"));
    await vi.waitFor(() => expect(can("operator")).toBe(true));
    expect(meReads()).toBe(2);

    stop();
    document.dispatchEvent(new Event("visibilitychange"));
    await request("./api/settings").catch(() => {});
    expect(meReads()).toBe(2);
  });

  it("reads /api/me once for several 403s at the same time", async () => {
    const stop = watchUser();
    await Promise.all([request("./api/a"), request("./api/b"), request("./api/c")].map((p) => p.catch(() => {})));
    await checkUser(); // joins the read the 403s started
    expect(meReads()).toBe(1);
    stop();
  });

  it("starts a fresh read when forced, and a read that started earlier cannot bring the old role back", async () => {
    const answers: ((response: Response) => void)[] = [];
    vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>((resolve) => answers.push(resolve))));
    const stale = checkUser(); // e.g. the tab became visible just before the role change
    const fresh = checkUser({ force: true }); // Team, right after changing your own role
    expect(answers).toHaveLength(2);
    answers[1](Response.json({ github_id: 7, login: "octocat", role: "operator" }));
    await fresh;
    expect(can("admin")).toBe(false);
    answers[0](Response.json({ github_id: 7, login: "octocat", role: "admin" }));
    await stale;
    expect(can("admin")).toBe(false);
    expect(can("operator")).toBe(true);
  });
});
