import { act, renderHook } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

const toast = vi.hoisted(() => vi.fn());
vi.mock("@yakihyuk0728/stratum-ui", () => ({ toast }));

import { useBusy } from "./actions";

afterEach(() => toast.mockReset());

describe("useBusy", () => {
  it("says so when a second action starts while one runs, instead of dropping it silently", async () => {
    const { result } = renderHook(() => useBusy<"cancel" | "retry">());
    let finish = () => {};
    let first!: Promise<boolean>;
    act(() => {
      first = result.current[1]("cancel", () => new Promise<void>((done) => (finish = done)));
    });
    expect(result.current[0]).toBe("cancel");

    // A confirm dialog asked before run: idle() refuses it up front.
    expect(result.current[2]()).toBe(false);
    const second = vi.fn(async () => {});
    let ran = true;
    await act(async () => void (ran = await result.current[1]("retry", second)));
    expect(ran).toBe(false);
    expect(second).not.toHaveBeenCalled();
    expect(toast).toHaveBeenCalledTimes(2);
    expect(toast).toHaveBeenLastCalledWith("Another action is still running. Try again when it finishes.", { tone: "warning" });

    await act(async () => {
      finish();
      expect(await first).toBe(true);
    });
    expect(result.current[0]).toBeNull();
    expect(result.current[2]()).toBe(true);
  });
});
