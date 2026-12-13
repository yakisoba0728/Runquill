// REST for screens (design §5.3): one hook that loads a path, cancels the previous load when the path changes or the
// screen goes, and can poll. A 401 ends the session elsewhere (api.ts), so it is not shown here.
import { useCallback, useEffect, useRef, useState } from "react";
import { errorText, isSample, request, type ApiError } from "./api";

export interface Loaded<T> {
  data?: T;
  error?: ApiError;
  loading: boolean;
  reload(): void;
}

interface Options<T> {
  /** Milliseconds until the next load after one ends; omit for no polling. Never polls in the sample panel. */
  poll?: (data?: T, error?: ApiError) => number;
  timeout?: number;
  /** Keep showing the last data while a new path loads (the same report with another query, such as ?disk=1). */
  keep?: boolean;
}

/**
 * null path: nothing to load. Data stays while the same path reloads, and is dropped when the path changes unless
 * keep is set.
 */
export function useRequest<T>(path: string | null, { poll, timeout, keep }: Options<T> = {}): Loaded<T> {
  const [state, setState] = useState<{ path: string | null; data?: T; error?: ApiError; loading: boolean }>({ path, loading: !!path });
  const [round, setRound] = useState(0);
  const [visible, setVisible] = useState(!document.hidden);

  useEffect(() => {
    if (!poll) return;
    const onVisibility = () => setVisible(!document.hidden);
    document.addEventListener("visibilitychange", onVisibility);
    return () => document.removeEventListener("visibilitychange", onVisibility);
  }, [!!poll]);

  useEffect(() => {
    if (!path) return setState({ path, loading: false });
    // A hidden tab pauses polling; becoming visible loads again.
    if (poll && !visible && round > 0) return;
    const controller = new AbortController();
    let timer: ReturnType<typeof setTimeout> | undefined;
    setState((last) => (last.path === path || keep ? { ...last, path, loading: true } : { path, loading: true }));
    request<T>(path, { signal: controller.signal, timeout }).then(
      (data) => {
        setState({ path, data, loading: false });
        if (poll && !isSample()) timer = setTimeout(() => setRound((n) => n + 1), poll(data));
      },
      (error: ApiError) => {
        if (controller.signal.aborted || error.status === 401) return;
        setState((last) => ({ path, data: last.path === path || keep ? last.data : undefined, error, loading: false }));
        if (poll && !isSample()) timer = setTimeout(() => setRound((n) => n + 1), poll(undefined, error));
      },
    );
    return () => {
      controller.abort();
      clearTimeout(timer);
    };
  }, [path, round, visible]);

  const current = state.path === path;
  return {
    data: current || (keep && path) ? state.data : undefined,
    error: current ? state.error : undefined,
    loading: current ? state.loading : !!path,
    reload: () => setRound((n) => n + 1),
  };
}

export interface Older<T> {
  /** The pages loaded after the first one, oldest last. */
  rows: T[];
  more: boolean;
  loading: boolean;
  error: string;
  load(): void;
}

/**
 * "Load older" for a list paged newest first by id with a `before` cursor: first is useRequest's page and path(before)
 * the next page's address. A new first page (a reload, another filter) drops the older pages and abandons a load still
 * running, so its rows never join a list they do not belong to.
 */
export function useOlder<T extends { id: number }>(first: T[] | undefined, pageSize: number, path: (before: number) => string): Older<T> {
  const [state, setState] = useState({ rows: [] as T[], more: false, loading: false, error: "" });
  const pending = useRef<AbortController | null>(null);
  useEffect(() => {
    setState({ rows: [], more: (first?.length ?? 0) === pageSize, loading: false, error: "" });
    return () => {
      pending.current?.abort();
      pending.current = null;
    };
  }, [first]);

  const load = async () => {
    const last = state.rows.at(-1) ?? first?.at(-1);
    if (pending.current || !last) return;
    const controller = new AbortController();
    pending.current = controller;
    setState((s) => ({ ...s, loading: true, error: "" }));
    try {
      const page = await request<T[]>(path(last.id), { signal: controller.signal });
      if (controller.signal.aborted) return;
      setState((s) => ({ rows: [...s.rows, ...page], more: page.length === pageSize, loading: false, error: "" }));
    } catch (error) {
      if (controller.signal.aborted || (error as ApiError).status === 401) return;
      setState((s) => ({ ...s, loading: false, error: errorText(error) }));
    } finally {
      if (pending.current === controller) pending.current = null;
    }
  };
  return { ...state, load: () => void load() };
}

/**
 * Orders overlapping reads and writes of one resource (Settings' GET and PUT): call start() as each request begins; its
 * answer is applied only while latest() says no newer request began, so a slow GET cannot replace what a later PUT
 * saved.
 */
export function useLatest() {
  const counter = useRef(0);
  return useCallback(() => {
    const mine = ++counter.current;
    return () => mine === counter.current;
  }, []);
}
