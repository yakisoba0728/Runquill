import { LocaleProvider } from "@yakihyuk0728/stratum-ui";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ConfirmHost } from "../../dialogs";
import { setUser } from "../../session";
import type { Role } from "../../types";
import Tokens, { scopeRole } from "./Tokens";

// jsdom has no modal <dialog> or matchMedia.
HTMLDialogElement.prototype.showModal = function (this: HTMLDialogElement) {
  this.setAttribute("open", "");
};
HTMLDialogElement.prototype.close = function (this: HTMLDialogElement) {
  this.removeAttribute("open");
  this.dispatchEvent(new Event("close"));
};
window.matchMedia ??= ((query: string) => ({ matches: false, media: query, addEventListener() {}, removeEventListener() {} })) as never;

const token = (id: number, user_id: number) => ({ id, user_id, name: "token-" + id, scope: "fleet:read", expires_at: 1900000000 });
// The first page is full (100), so the screen offers the next one.
const firstPage = [token(200, 7), token(199, 42), ...Array.from({ length: 98 }, (_, i) => token(198 - i, 42))];

let requested: string[] = [];
let revoked = new Set<number>();

beforeEach(() => {
  requested = [];
  revoked = new Set();
  vi.stubGlobal("fetch", vi.fn(async (path: string, init?: RequestInit) => {
    const method = init?.method ?? "GET";
    requested.push(method === "GET" ? path : method + " " + path);
    if (method === "DELETE") {
      revoked.add(Number(path.split("/").at(-1)));
      return new Response(null, { status: 204 });
    }
    if (method === "POST") return Response.json({ ...token(300, 7), name: "fresh", secret: "rqk_once" }, { status: 201 });
    if (path.startsWith("./api/team")) return Response.json([{ github_id: 7, login: "octocat", role: "admin" }, { github_id: 42, login: "hubot", role: "viewer" }]);
    if (path === "./api/tokens") return Response.json(firstPage.filter((t) => !revoked.has(t.id)));
    if (path === "./api/tokens?before=101") return Response.json([token(50, 99)]);
    return new Response("Not found.", { status: 404 });
  }));
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  setUser(null);
});

const show = (role: Role) => {
  setUser({ github_id: 7, login: "octocat", role });
  render(<LocaleProvider locale="en-US"><Tokens /><ConfirmHost /></LocaleProvider>);
};

describe("API tokens", () => {
  it("shows admins whose token each is and names the owner before revoking someone else's", async () => {
    show("admin");
    expect(await screen.findByRole("columnheader", { name: "Owner" })).toBeTruthy();
    expect(await screen.findByText("@octocat (you)")).toBeTruthy();
    expect((await screen.findAllByText("@hubot")).length).toBe(99);
    fireEvent.click(screen.getByRole("button", { name: "Revoke the token token-199 of @hubot" }));
    expect(await screen.findByText("Revoke the token token-199 of @hubot?")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    // Your own token reads as before.
    expect(screen.getByRole("button", { name: "Revoke the token token-200" })).toBeTruthy();
  }, 30000);

  it("pages past the first 100 tokens with before, and shows an unknown owner by ID", async () => {
    show("admin");
    fireEvent.click(await screen.findByRole("button", { name: "Load older tokens" }));
    expect(await screen.findByText("token-50")).toBeTruthy();
    expect(screen.getByText("GitHub ID 99")).toBeTruthy();
    expect(requested).toContain("./api/tokens?before=101");
    expect(screen.queryByRole("button", { name: "Load older tokens" })).toBeNull();
  }, 30000);

  it("keeps the older pages when a token is created or revoked", async () => {
    show("admin");
    fireEvent.click(await screen.findByRole("button", { name: "Load older tokens" }));
    await screen.findByText("token-50");
    fireEvent.click(screen.getByRole("button", { name: "Revoke the token token-199 of @hubot" }));
    fireEvent.click(await screen.findByRole("button", { name: "Revoke" })); // the confirmation
    await waitFor(() => expect(screen.queryByText("token-199")).toBeNull());
    expect(requested).toContain("DELETE ./api/tokens/199");
    expect(screen.getByText("token-50")).toBeTruthy();

    fireEvent.change(screen.getByRole("textbox", { name: "Token name" }), { target: { value: "fresh" } });
    fireEvent.click(screen.getByRole("button", { name: "Create token" }));
    expect(await screen.findByText("fresh")).toBeTruthy();
    expect(screen.getByText("token-50")).toBeTruthy();
    expect(screen.queryByText("token-199")).toBeNull();
    expect(requested.filter((path) => path === "./api/tokens")).toHaveLength(1); // the first page was not loaded again
  }, 30000);

  it("shows no Owner column and reads no team list for other roles", async () => {
    show("operator");
    await screen.findByText("token-200");
    expect(screen.queryByRole("columnheader", { name: "Owner" })).toBeNull();
    expect(requested.some((path) => path.startsWith("./api/team"))).toBe(false);
  }, 30000);

  it("offers the audit log scope to administrators only, as the server does", async () => {
    expect(["fleet:read", "hosts:write", "jobs:write", "audit:read"].map(scopeRole)).toEqual(["viewer", "operator", "operator", "admin"]);
    show("operator");
    expect(await screen.findByText("Only administrators can create audit log tokens.")).toBeTruthy();
    cleanup();
    show("admin");
    expect(await screen.findByText("An audit log token reads GET /api/audit only, for runquill audit tail.")).toBeTruthy();
  }, 30000);
});
