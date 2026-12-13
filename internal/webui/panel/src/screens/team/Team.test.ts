import { act, renderHook, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { useMembers } from "./Team";

afterEach(() => vi.unstubAllGlobals());

const page = (from: number, count: number) =>
  Array.from({ length: count }, (_, index) => ({ github_id: from + index, login: "member" + (from + index), role: "viewer", disabled: false }));

describe("team pages", () => {
  it("ends paging on an empty page after exactly 100 members", async () => {
    const asked: string[] = [];
    vi.stubGlobal("fetch", vi.fn(async (path: string) => {
      asked.push(path);
      const after = Number(new URL(path, "http://panel/").searchParams.get("after"));
      return new Response(JSON.stringify(after ? [] : page(1, 100)), { status: 200 });
    }));
    const { result } = renderHook(() => useMembers());
    await act(() => result.current.load());
    expect(result.current.next).toBe(100);

    await act(() => result.current.load([0, result.current.next]));
    expect(asked.at(-1)).toBe("./api/team?after=100");
    // The first page stays and Next page turns off; before, next stayed 100 and the button did nothing forever.
    expect(result.current.cursors).toEqual([0]);
    expect(result.current.members).toHaveLength(100);
    expect(result.current.next).toBe(0);
    await waitFor(() => expect(result.current.loading).toBe(false));
  });
});
