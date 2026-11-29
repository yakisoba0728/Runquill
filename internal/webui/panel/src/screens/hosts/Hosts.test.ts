import { act, renderHook, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { useResources } from "./Hosts";

afterEach(() => vi.unstubAllGlobals());

describe("server resources", () => {
  it("keeps a disk measurement running until its answer says it is done, showing the last report meanwhile", async () => {
    const at = "2026-11-28T12:00:00Z";
    let done = false; // the manager then answers plain requests from its cache
    const measured: { signal: AbortSignal; answer: (response: Response) => void }[] = [];
    vi.stubGlobal("fetch", vi.fn((path: string, init: RequestInit) => {
      if (!path.endsWith("?disk=1")) return Promise.resolve(Response.json({ disk_measured_at: done ? at : undefined, hosts: [{ host: "local" }] }));
      return new Promise<Response>((resolve) => measured.push({ signal: init.signal!, answer: resolve }));
    }));
    const { result } = renderHook(() => useResources());
    await waitFor(() => expect(result.current.data?.hosts).toHaveLength(1));

    act(() => result.current.measure());
    await waitFor(() => expect(measured).toHaveLength(1));
    expect(result.current.data?.hosts).toHaveLength(1); // the table stays
    expect(result.current.measuring).toBe(true);
    await act(async () => {}); // the effects of the switch have run
    expect(measured[0].signal.aborted).toBe(false);
    expect(result.current.measuring).toBe(true);

    done = true;
    await act(async () => measured[0].answer(Response.json({ disk_measured_at: at, hosts: [{ host: "local" }] })));
    await waitFor(() => expect(result.current.measuring).toBe(false));
    expect(result.current.data?.disk_measured_at).toBe(at);
  });
});
