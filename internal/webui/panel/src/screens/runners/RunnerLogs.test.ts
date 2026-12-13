import { afterEach, describe, expect, it, vi } from "vitest";
import { sample } from "../../demo";
import { live } from "../../live";
import { setUser } from "../../session";
import { followEnd } from "./RunnerLogs";

afterEach(() => {
  vi.unstubAllGlobals();
  setUser(null);
});

const me = (role: string) => vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ github_id: 1, login: "octo", role }), { status: 200 })));

describe("a follow stream that ends on its own", () => {
  live.sample(sample("first").snapshot);
  const running = { limited: false, elapsed: 30_000 };

  it("reads the role again and says the access changed when the server cut it for that", async () => {
    setUser({ github_id: 1, login: "octo", role: "operator" });
    me("viewer");
    // Before, this said "The log stream ended. The last lines may explain why." and offered Reconnect, which fails.
    await expect(followEnd("runquill-demo-4826", running)).resolves.toEqual({
      text: "Your access changed, so the log stream ended.", tone: "", reconnect: false,
    });
  });

  it("keeps the log explanation when the role did not change", async () => {
    setUser({ github_id: 1, login: "octo", role: "operator" });
    me("operator");
    await expect(followEnd("runquill-demo-4826", running)).resolves.toMatchObject({
      text: "The log stream ended. The last lines may explain why.", reconnect: true,
    });
  });

  it("does not ask when the runner finished", async () => {
    setUser({ github_id: 1, login: "octo", role: "operator" });
    const fetch = vi.fn();
    vi.stubGlobal("fetch", fetch);
    await expect(followEnd("runquill-demo-gone", running)).resolves.toMatchObject({ reconnect: false });
    expect(fetch).not.toHaveBeenCalled();
  });
});
