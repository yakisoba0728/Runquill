import { cleanup, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import { setUser } from "../../session";
import { JobRowMenu } from "./Jobs";

window.matchMedia ??= ((query: string) => ({ matches: false, media: query, addEventListener() {}, removeEventListener() {} })) as never;

afterEach(() => {
  cleanup();
  setUser(null);
});

describe("waiting row menu", () => {
  it("drops Retry now once the retry time passes, without the screen re-rendering", async () => {
    setUser({ login: "octocat", role: "operator" });
    const job = { id: 4828, repository: "garden-lab/x", status: "RETRY", retry_at: new Date(Date.now() + 5000).toISOString() };
    render(<JobRowMenu job={job} onAction={() => {}} />);
    // jsdom cannot open the menu's popover, so the items are read while it is closed (hidden).
    const item = (name: string) => screen.queryByRole("menuitem", { name, hidden: true });
    expect(screen.getByRole("button", { name: "Actions for job 4828" })).toBeTruthy();
    expect(item("Retry now")).toBeTruthy();
    await waitFor(() => expect(item("Retry now")).toBeNull(), { timeout: 10000 });
    expect(item("Cancel job")).toBeTruthy();
  }, 30000);
});
