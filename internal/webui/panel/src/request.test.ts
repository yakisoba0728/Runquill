import { act, renderHook, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { onUnauthorized } from "./api";
import { useLatest, useOlder, useRequest } from "./request";

afterEach(() => {
  vi.unstubAllGlobals();
  onUnauthorized(() => {});
});

const server = (answer: (path: string) => [number, string]) =>
  vi.stubGlobal("fetch", vi.fn(async (path: string) => {
    const [status, body] = answer(path);
    return new Response(body, { status });
  }));

describe("useRequest", () => {
  it("loads, keeps data while the same path reloads, and drops it when the path changes", async () => {
    let n = 0;
    server((path) => [200, JSON.stringify({ path, n: ++n })]);
    const { result, rerender } = renderHook(({ path }) => useRequest<{ path: string; n: number }>(path), { initialProps: { path: "./api/a" } });
    expect(result.current.loading).toBe(true);
    await waitFor(() => expect(result.current.data).toEqual({ path: "./api/a", n: 1 }));
    act(() => result.current.reload());
    expect(result.current.data?.n).toBe(1);
    await waitFor(() => expect(result.current.data?.n).toBe(2));
    rerender({ path: "./api/b" });
    expect(result.current.data).toBeUndefined();
    await waitFor(() => expect(result.current.data).toEqual({ path: "./api/b", n: 3 }));
  });

  it("reports errors with their status, but leaves a 401 to the sign-in screen", async () => {
    server((path) => (path.endsWith("/missing") ? [404, "Job not found."] : [401, "Sign in."]));
    const signedOut = vi.fn();
    onUnauthorized(signedOut);
    const missing = renderHook(() => useRequest("./api/jobs/missing"));
    await waitFor(() => expect(missing.result.current.error?.status).toBe(404));
    const unauthorized = renderHook(() => useRequest("./api/jobs/1"));
    await waitFor(() => expect(signedOut).toHaveBeenCalled());
    expect(unauthorized.result.current.error).toBeUndefined();
  });

  it("loads nothing for a null path", () => {
    const network = vi.fn();
    vi.stubGlobal("fetch", network);
    const { result } = renderHook(() => useRequest(null));
    expect(result.current.loading).toBe(false);
    expect(network).not.toHaveBeenCalled();
  });

  it("keeps the last data while a new path loads when asked to", async () => {
    let answer: (response: Response) => void = () => {};
    server(() => [200, JSON.stringify({ disk: false })]);
    const { result, rerender } = renderHook(({ path }) => useRequest<{ disk: boolean }>(path, { keep: true }),
      { initialProps: { path: "./api/hosts/resources" } });
    await waitFor(() => expect(result.current.data).toEqual({ disk: false }));
    vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>((resolve) => (answer = resolve))));
    rerender({ path: "./api/hosts/resources?disk=1" });
    expect(result.current.data).toEqual({ disk: false });
    await act(async () => answer(new Response(JSON.stringify({ disk: true }))));
    await waitFor(() => expect(result.current.data).toEqual({ disk: true }));
  });
});

describe("useOlder", () => {
  const page = (from: number, n: number) => Array.from({ length: n }, (_, i) => ({ id: from - i }));

  it("loads the next page before the last id and stops at a short page", async () => {
    server((path) => [200, JSON.stringify(path.endsWith("before=9") ? page(8, 2) : [])]);
    const first = page(10, 2);
    const { result } = renderHook(() => useOlder(first, 2, (before) => "./api/audit?before=" + before));
    await waitFor(() => expect(result.current.more).toBe(true));
    act(() => result.current.load());
    await waitFor(() => expect(result.current.rows).toEqual(page(8, 2)));
    expect(result.current.more).toBe(true);
    act(() => result.current.load());
    await waitFor(() => expect(result.current.more).toBe(false));
    expect(vi.mocked(fetch).mock.calls.map(([path]) => path)).toEqual(["./api/audit?before=9", "./api/audit?before=7"]);
  });

  it("drops a load still running when the first page changes (another filter or a refresh)", async () => {
    let answer: (response: Response) => void = () => {};
    vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>((resolve) => (answer = resolve))));
    const { result, rerender } = renderHook(({ first }) => useOlder(first, 2, (before) => "./api/audit?before=" + before),
      { initialProps: { first: page(10, 2) as { id: number }[] | undefined } });
    act(() => result.current.load());
    expect(result.current.loading).toBe(true);
    rerender({ first: undefined }); // the filter changed: its first page is loading
    rerender({ first: page(20, 2) });
    await act(async () => answer(new Response(JSON.stringify(page(8, 2)))));
    expect(result.current).toMatchObject({ rows: [], loading: false, more: true });
  });
});

describe("useLatest", () => {
  it("drops a reload's answer that arrives after a later save's", async () => {
    const { result } = renderHook(() => useLatest());
    const shown: string[] = [];
    let answerGet = (_: string) => {};
    const get = new Promise<string>((resolve) => (answerGet = resolve));
    // Reload starts, then the save; the server answers the save first and the old GET last.
    const load = (async () => {
      const latest = result.current();
      const settings = await get;
      if (latest()) shown.push(settings);
    })();
    const save = (async () => {
      const latest = result.current();
      const settings = await Promise.resolve("revision 2");
      if (latest()) shown.push(settings);
    })();
    await save;
    answerGet("revision 1");
    await load;
    expect(shown).toEqual(["revision 2"]);
  });
});
