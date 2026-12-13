import { afterEach, describe, expect, it, vi } from "vitest";
import { readStatus } from "./Migrate";

afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("migrate status", () => {
  it("waits as long as the server does for the App's permissions", async () => {
    const timeout = vi.spyOn(AbortSignal, "timeout");
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ missing: [] }), { status: 200 })));
    await expect(readStatus()).resolves.toEqual({ missing: [] });
    // panelMigrateStatusTimeout is 15 seconds and the write deadline 5 more; the 7-second default cut it short.
    expect(timeout).toHaveBeenCalledWith(20000);
  });
});
