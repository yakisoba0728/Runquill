import type { Column } from "@yakihyuk0728/stratum-ui";
import { describe, expect, it } from "vitest";
import { phoneColumns } from "./narrow";

const columns: Column<string>[] = ["name", "host", "pool", "state", "job"].map((key) => ({ key, header: key, width: 150, cell: (row) => row }));

describe("phone columns", () => {
  it("keeps the first column and the state at phone width, so the state shows without scrolling", () => {
    const kept = phoneColumns(columns, { name: 0, state: 140 }, true);
    expect(kept.map((column) => [column.key, column.width])).toEqual([["name", "minmax(112px, 1fr)"], ["state", 140]]);
    expect(phoneColumns(columns, { name: 0, state: 140 }, false)).toBe(columns);
  });
});
