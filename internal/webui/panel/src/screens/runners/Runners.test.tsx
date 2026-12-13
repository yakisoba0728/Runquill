import { LocaleProvider } from "@yakihyuk0728/stratum-ui";
import { render, screen, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { sample } from "../../demo";
import { runnerRows } from "../../fleet";
import { live } from "../../live";
import type { Snapshot } from "../../types";
import Runners, { pick } from "./Runners";

// A runner left behind on builder-west with the name of the one running job 4826 on local.
function twins(): Snapshot {
  const snapshot = sample("first").snapshot;
  return { ...snapshot, runner_inventory: [...snapshot.runner_inventory!, { name: "runquill-demo-4826", host: "builder-west", runtime_state: "exited" }] };
}

afterEach(() => vi.restoreAllMocks());

describe("runners", () => {
  it("lists a runner name on two hosts as two rows", () => {
    const errors = vi.spyOn(console, "error").mockImplementation(() => {});
    live.sample(twins());
    render(<LocaleProvider locale="en-US"><Runners route={{ screen: "runners", params: new URLSearchParams() }} /></LocaleProvider>);
    const table = screen.getByRole("grid", { name: "Runner inventory" });
    const rows = within(table).getAllByRole("row").filter((row) => row.textContent?.includes("runquill-demo-4826"));
    // With the name as the row id the second row replaced or duplicated the first.
    expect(rows.map((row) => within(row).getAllByRole("gridcell")[1].textContent)).toEqual(["local", "builder-west"]);
    // One row id for both made React warn about the duplicate key and both rows the keyboard's current row.
    expect(errors.mock.calls.flat().join(" ")).not.toMatch(/same key/);
    expect(within(table).getAllByRole("row").filter((row) => row.getAttribute("tabindex") === "0")).toHaveLength(1);
  });

  it("opens the row that tracks a job for a name on two hosts", () => {
    const rows = runnerRows(twins()).reverse();
    expect(pick(rows, "runquill-demo-4826")?.host).toBe("local");
  });
});
