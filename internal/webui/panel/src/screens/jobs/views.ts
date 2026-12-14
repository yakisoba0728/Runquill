// Saved views and column layout of the jobs screen (panel-v3.md §5.2, §8): the filters in the address (the tab, the live
// tabs' search, pool and state, the history's repository, outcome, range and from/to, and the grouping) and which
// columns show, kept under a name in this browser's localStorage, one list per signed-in user. Nothing goes to the
// server. A view opens as an address, so the back button and a shared link work as before.
import type { ColumnVisibility } from "@yakihyuk0728/stratum-ui";

/** The address params a view keeps. The open job is not one of them. */
export const viewParams = ["tab", "q", "pool", "state", "repo", "outcome", "range", "from", "to", "group"] as const;

/** Hidden columns of the live tabs and of the history (their columns differ). */
export interface ColumnLayout {
  live?: ColumnVisibility;
  history?: ColumnVisibility;
}

export interface SavedView {
  name: string;
  params: Record<string, string>;
  columns: ColumnLayout;
}

export const maxViews = 30;
export const maxName = 60;

/** Storage keys: one per user, so two people on one browser keep their own views. */
export const viewsKey = (login: string) => "runquill-jobs-views:" + login;
export const columnsKey = (login: string) => "runquill-jobs-columns:" + login;

type Storage = Pick<globalThis.Storage, "getItem" | "setItem">;

const record = (value: unknown): value is Record<string, unknown> => !!value && typeof value === "object" && !Array.isArray(value);

/** Only false entries hide a column; anything else in storage is dropped. */
function visibility(value: unknown): ColumnVisibility | undefined {
  if (!record(value)) return undefined;
  const hidden = Object.entries(value).filter(([, shown]) => shown === false);
  return hidden.length ? Object.fromEntries(hidden) as ColumnVisibility : undefined;
}

function layout(value: unknown): ColumnLayout {
  if (!record(value)) return {};
  const live = visibility(value.live);
  const history = visibility(value.history);
  return { ...(live ? { live } : {}), ...(history ? { history } : {}) };
}

/** The params of the address a view keeps, without empty ones. */
export function pickParams(params: URLSearchParams | Record<string, unknown>): Record<string, string> {
  const get = (name: string) => (params instanceof URLSearchParams ? params.get(name) : params[name]);
  const out: Record<string, string> = {};
  for (const name of viewParams) {
    const value = get(name);
    if (typeof value === "string" && value) out[name] = value;
  }
  return out;
}

function read(storage: Storage | undefined, key: string): unknown {
  try {
    const text = storage?.getItem(key);
    return text ? JSON.parse(text) : undefined;
  } catch {
    return undefined; // blocked storage or a damaged entry: start empty
  }
}

function write(storage: Storage | undefined, key: string, value: unknown) {
  try {
    storage?.setItem(key, JSON.stringify(value));
    return true;
  } catch {
    return false; // full or blocked: the views still work until the page is closed
  }
}

/** The user's saved views; entries that are not views are skipped. */
export function readViews(storage: Storage | undefined, login: string): SavedView[] {
  const list = read(storage, viewsKey(login));
  if (!Array.isArray(list)) return [];
  return list.filter(record).filter((view) => typeof view.name === "string" && view.name.trim())
    .map((view) => ({ name: (view.name as string).trim().slice(0, maxName), params: pickParams(record(view.params) ? view.params : {}), columns: layout(view.columns) }))
    .slice(0, maxViews);
}

export const writeViews = (storage: Storage | undefined, login: string, views: SavedView[]) => write(storage, viewsKey(login), views);

export const readColumns = (storage: Storage | undefined, login: string): ColumnLayout => layout(read(storage, columnsKey(login)));

export const writeColumns = (storage: Storage | undefined, login: string, columns: ColumnLayout) => write(storage, columnsKey(login), layout(columns));

/** Adds a view, replacing one of the same name (ignoring case) in its place; names sort the menu. */
export function putView(views: SavedView[], view: SavedView): SavedView[] {
  const name = view.name.trim().slice(0, maxName);
  const next = { name, params: pickParams(view.params), columns: layout(view.columns) };
  const others = views.filter((other) => other.name.toLocaleLowerCase() !== name.toLocaleLowerCase());
  return [...others, next].sort((a, b) => a.name.localeCompare(b.name)).slice(0, maxViews);
}

export const dropView = (views: SavedView[], name: string) => views.filter((view) => view.name !== name);

const same = (a: Record<string, unknown> = {}, b: Record<string, unknown> = {}) => {
  const keys = new Set([...Object.keys(a), ...Object.keys(b)]);
  return [...keys].every((key) => a[key] === b[key]);
};

/** The saved view the screen shows now: the same params and columns. A missing tab is the waiting tab. */
export function activeView(views: SavedView[], params: URLSearchParams, columns: ColumnLayout): SavedView | undefined {
  const current = pickParams(params);
  const normal = (list: Record<string, string>) => (list.tab === "waiting" ? Object.fromEntries(Object.entries(list).filter(([key]) => key !== "tab")) : list);
  return views.find((view) => same(normal(view.params), normal(current)) && same(view.columns.live, columns.live) &&
    same(view.columns.history, columns.history));
}

/** The address that opens a view (on the list, no job open). */
export const viewHref = (view: SavedView) => {
  const query = new URLSearchParams(view.params).toString();
  return "#/jobs" + (query ? "?" + query : "");
};
