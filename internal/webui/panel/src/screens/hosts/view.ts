// The hosts tab's layout (panel-v3.md §5.3): a grid of cards (the default) or the table. ?view= in the address wins, so
// a shared link opens the same layout; otherwise the browser remembers the viewer's last choice.
export const hostViews = ["cards", "table"] as const;
export type HostView = (typeof hostViews)[number];

const key = "runquill-hosts-view";

const isView = (value: string | null): value is HostView => (hostViews as readonly string[]).includes(value ?? "");

/** The layout to show: the address's, else the remembered one, else cards. */
export const hostView = (params: URLSearchParams, stored: string | null): HostView =>
  isView(params.get("view")) ? (params.get("view") as HostView) : isView(stored) ? stored : "cards";

/** The remembered layout; null when none or when storage is blocked. */
export function storedHostView(storage: Pick<Storage, "getItem"> | undefined = globalThis.localStorage): string | null {
  try {
    return storage?.getItem(key) ?? null;
  } catch {
    return null;
  }
}

/** Remembers a choice and returns the address params that show it (cards, the default, writes none). */
export function chooseHostView(view: HostView, storage: Pick<Storage, "setItem"> | undefined = globalThis.localStorage): Record<string, string | null> {
  try {
    storage?.setItem(key, view);
  } catch {
    // Private windows and blocked storage: the address still carries the choice.
  }
  return { view: view === "cards" ? null : view };
}
