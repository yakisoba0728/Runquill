import { describe, expect, it } from "vitest";
import { chooseHostView, hostView, storedHostView } from "./view";

const memory = () => {
  const values = new Map<string, string>();
  return { getItem: (key: string) => values.get(key) ?? null, setItem: (key: string, value: string) => void values.set(key, value) };
};

describe("host layout", () => {
  it("shows cards unless the address or the last choice says table", () => {
    expect(hostView(new URLSearchParams(), null)).toBe("cards");
    expect(hostView(new URLSearchParams(), "table")).toBe("table");
    expect(hostView(new URLSearchParams("view=cards"), "table")).toBe("cards");
    expect(hostView(new URLSearchParams("view=table"), null)).toBe("table");
    expect(hostView(new URLSearchParams("view=grid"), "nonsense")).toBe("cards");
  });

  it("remembers a choice and writes table into the address, cards as the default", () => {
    const storage = memory();
    expect(chooseHostView("table", storage)).toEqual({ view: "table" });
    expect(storedHostView(storage)).toBe("table");
    expect(chooseHostView("cards", storage)).toEqual({ view: null });
    expect(hostView(new URLSearchParams(), storedHostView(storage))).toBe("cards");
  });

  it("works when storage throws", () => {
    const blocked = { getItem: () => { throw new Error("blocked"); }, setItem: () => { throw new Error("blocked"); } };
    expect(storedHostView(blocked)).toBeNull();
    expect(chooseHostView("table", blocked)).toEqual({ view: "table" });
  });
});
