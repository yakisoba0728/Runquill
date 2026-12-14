// Panel parts on top of Stratum (design §8): thin wrappers that give Stratum components the panel's defaults, and
// small local components for what Stratum does not have.
import { Alert, Badge, Button, DataList, PageHeader, Skeleton, type AlertProps } from "@yakihyuk0728/stratum-ui";
import { Component, useEffect, useLayoutEffect, useRef, type ReactNode } from "react";
import type { ApiError } from "../api";
import { date, relative, useNow } from "../format";
import { statusLabel, statusTone } from "../fleet";
import { language, t } from "../i18n";
import { takeFocus, useVisit } from "../router";

/**
 * G6: a notice that stays (lost connection, server errors, sign-in reasons), on Stratum's Alert. role "alert" is read
 * at once and "status" politely; without one it is not announced. Buttons go in action, under the text.
 */
export function Notice({ tone = "warning", role, children, ...rest }: Omit<AlertProps, "live" | "role"> & { role?: "alert" | "status" }) {
  return <Alert tone={tone} live={role === "alert" ? "assertive" : role === "status" ? "polite" : undefined} {...rest}>{children}</Alert>;
}

/** Every failed load the same way: the server's message (a 403 in plain words), announced, with Try again. */
export function LoadError({ error, retry, lead }: { error: ApiError | string; retry?: () => void; lead?: string }) {
  const message = typeof error === "string" ? error : error.status === 403 ? t("You do not have access to this operation.") : error.message;
  return (
    <Notice tone="danger" role="alert" title={lead}
      action={retry && <Button variant="secondary" size="sm" onClick={retry}>{t("Try again")}</Button>}>
      <p>{message}</p>
    </Notice>
  );
}

/**
 * Every failed time series read the same way, over the charts it leaves empty. A 404 is not shown: the manager records
 * no series, which the charts say themselves.
 */
export function SeriesError({ error }: { error: ApiError | null | undefined }) {
  return error && error.status !== 404 ? <LoadError error={error} lead={t("Charts are unavailable.")} /> : null;
}

/** A polite status line for an action's progress and result (v1 statusLine); an empty one stays in place, silent. */
export function StatusLine({ text, tone }: { text?: ReactNode; tone?: "ok" | "failed" }) {
  return <p role="status" className="status-line" data-tone={tone}>{text}</p>;
}

/**
 * G5: label and value rows on Stratum's DataList (panel-v3.md §6). The rows API stays, so its callers do not change;
 * panel.css adds what DataList leaves to the app: tabular numbers, plain code, small labels, dividers with `divided`,
 * and labels above values in a container 360px or narrower.
 */
export function KeyValue({ rows, label, divided }: { rows: [ReactNode, ReactNode][]; label?: string; divided?: boolean }) {
  return (
    <DataList className="kv" aria-label={label} data-divided={divided || undefined}>
      {rows.map(([key, value], i) => <DataList.Item key={i} label={key}>{value}</DataList.Item>)}
    </DataList>
  );
}

/** What a screen shows while its code loads: the header and a few blocks in the page's layout. */
export function ScreenSkeleton() {
  return (
    <div className="screen-skeleton" aria-busy="true">
      <span className="sr-only" role="status">{t("Loading…")}</span>
      <div className="screen-skeleton-head"><Skeleton className="screen-skeleton-title" /><Skeleton className="screen-skeleton-line" /></div>
      <div className="page-content">
        <Skeleton variant="rect" className="screen-skeleton-block" />
        <Skeleton variant="rect" className="screen-skeleton-table" />
      </div>
    </div>
  );
}

/** A status code as a coloured badge; label replaces the code's own name (already translated). */
export function StatusBadge({ status, label }: { status: string; label?: string }) {
  return <Badge tone={statusTone(status)} dot>{label ?? statusLabel(status)}</Badge>;
}

/** G16: "3s ago", ticking on the shared clock; the local date and time on hover. */
export function Ago({ at }: { at?: string | null }) {
  const now = useNow();
  return <span title={at ? date(at) : undefined}>{relative(at, now)}</span>;
}

/** Text a table cell may cut short with an ellipsis; the whole text shows on hover. */
export function Clip({ text, className }: { text: string; className?: string }) {
  return <span className={className} title={text}>{text}</span>;
}

/** "Updated 3s ago" (lower case after "Updated" in English, as in v1). */
export function UpdatedAgo({ at }: { at: string }) {
  const ago = relative(at, useNow());
  return <>{t("Updated {time}", { time: language === "ko" ? ago : ago.toLowerCase() })}</>;
}

/** Every screen's header: sets the document title and takes focus after a navigation (not on first load). */
export function Page({ title, description, actions, tabs, children }: {
  title: string; description?: ReactNode; actions?: ReactNode; tabs?: ReactNode; children?: ReactNode;
}) {
  const visit = useVisit();
  const header = useRef<HTMLElement>(null);
  useEffect(() => {
    document.title = title + " · Runquill";
  }, [title]);
  useLayoutEffect(() => {
    if (!takeFocus()) return;
    const heading = header.current?.querySelector<HTMLElement>(".page-title");
    if (!heading) return;
    heading.tabIndex = -1;
    heading.focus({ preventScroll: true });
    heading.closest(".shell-main")?.scrollTo(0, 0);
  }, [visit]);
  return (
    <>
      <PageHeader ref={header} title={title} description={description} actions={actions} tabs={tabs} />
      <div className="page-content">{children}</div>
    </>
  );
}

/** A screen chunk that fails to load (often an upgraded manager renamed it) or throws while rendering. */
export class ScreenBoundary extends Component<{ children: ReactNode }, { failed: boolean }> {
  state = { failed: false };
  static getDerivedStateFromError() {
    return { failed: true };
  }
  componentDidCatch(error: unknown) {
    console.error(error);
  }
  render() {
    if (!this.state.failed) return this.props.children;
    return (
      <Notice tone="danger" role="alert" className="m-6"
        action={<Button variant="secondary" size="sm" onClick={() => location.reload()}>{t("Reload")}</Button>}>
        <p>{t("This screen could not be loaded. The manager may have been updated.")}</p>
      </Notice>
    );
  }
}
