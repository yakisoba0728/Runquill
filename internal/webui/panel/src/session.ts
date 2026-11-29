// The signed-in user (design §5.5): read by main.tsx at start. The server checks the role on every request and keeps
// a session through a role change, so the panel reads /api/me again after a 403, when the tab shows again and after
// an admin changes their own role (Team). A changed role updates the store and the shell renders the new screens.
import { useSyncExternalStore } from "react";
import { isSample, onForbidden, request } from "./api";
import { hasRole } from "./routes";
import type { Role, User } from "./types";

let user: User | null = null;
const listeners = new Set<() => void>();

export function setUser(next: User | null) {
  if (next === user) return;
  user = next;
  for (const listener of listeners) listener();
}

export const currentUser = () => user;

function subscribe(listener: () => void) {
  listeners.add(listener);
  return () => void listeners.delete(listener);
}

/** The signed-in user, re-rendering when the role changes. */
export const useUser = () => useSyncExternalStore(subscribe, currentUser);

/** v1 ctx.can: the role or above. Always false in the sample panel, so it shows no write controls. */
export const can = (role: Role) => !isSample() && hasRole(user, role);

let checking: Promise<void> | null = null;
let reads = 0;

/**
 * Reads /api/me again and stores the user when the role or login changed. A 401 ends the session in api.ts. Callers
 * share a read already running, unless force: a change the caller just made (Team) needs a read that starts after it.
 * Only the newest read stores its answer, so an older one finishing late cannot bring back the old role.
 */
export function checkUser({ force = false } = {}): Promise<void> {
  if (isSample() || !user) return Promise.resolve();
  if (checking && !force) return checking;
  const read = ++reads;
  const done: Promise<void> = request<User>("./api/me").then((next) => {
    if (read === reads && user && next && (next.role !== user.role || next.login !== user.login)) setUser(next);
  }, () => {}).finally(() => {
    if (checking === done) checking = null;
  });
  checking = done;
  return done;
}

/** Starts checking the role on 403 answers and when the tab shows again; returns the stop. */
export function watchUser() {
  const visible = () => {
    if (!document.hidden) void checkUser();
  };
  onForbidden((path) => {
    if (!/\/api\/me$/.test(path)) void checkUser();
  });
  document.addEventListener("visibilitychange", visible);
  return () => {
    onForbidden(() => {});
    document.removeEventListener("visibilitychange", visible);
  };
}
