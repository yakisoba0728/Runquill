// API tokens (design §3.7, §4.9), every role, with the browser session only. GET/POST /api/tokens, DELETE
// /api/tokens/{id}. Viewers can issue fleet:read only, and only admins audit:read (the server checks too). A new secret shows once in a copy field;
// Hide token, revoking it or leaving the screen drops it. Ported from the tokens block of v1 team.js. Admins see every
// member's tokens, 100 a page with a `before` cursor, with an Owner column read from GET /api/team.
import { Button, DataTable, Field, Input, Select, toast, type Column } from "@yakihyuk0728/stratum-ui";
import { useEffect, useMemo, useRef, useState } from "react";
import { send } from "../../actions";
import { errorText, request, type ApiError } from "../../api";
import { LoadError, Page } from "../../components";
import { CopyField } from "../../components/CopyField";
import { confirm } from "../../dialogs";
import { calendarDay } from "../../format";
import { t } from "../../i18n";
import { useOlder, useRequest } from "../../request";
import { can, currentUser } from "../../session";

interface Token {
  id: number;
  user_id: number;
  name: string;
  scope: string;
  expires_at: number;
}

const pageSize = 100;
const teamPages = 50;

/** Admins only: account ID to login for the whole team (GET /api/team, 100 a page). A failed page keeps what was read. */
function useLogins(enabled: boolean) {
  const [logins, setLogins] = useState<ReadonlyMap<number, string>>(new Map());
  useEffect(() => {
    if (!enabled) return;
    const controller = new AbortController();
    void (async () => {
      const found = new Map<number, string>();
      let after = 0;
      for (let page = 0; page < teamPages; page++) {
        const list = await request<{ github_id: number; login?: string }[]>("./api/team?after=" + after, { signal: controller.signal });
        if (controller.signal.aborted) return;
        for (const member of list) if (member.login) found.set(member.github_id, member.login);
        setLogins(new Map(found));
        if (list.length < pageSize) return;
        after = list.at(-1)!.github_id;
      }
    })().catch(() => {});
    return () => controller.abort();
  }, [enabled]);
  return logins;
}

const scopes: [string, string][] = [
  ["fleet:read", "Read fleet status"],
  ["hosts:write", "Manage host maintenance"],
  ["jobs:write", "Cancel and retry jobs"],
  ["audit:read", "Read the audit log"],
];
/** The role a scope needs (panel_controls.go panelPermission). */
export const scopeRole = (scope: string) => (scope === "audit:read" ? "admin" : scope === "fleet:read" ? "viewer" : "operator");
const scopeLabel = (scope: string) => t(scopes.find(([value]) => value === scope)?.[1] ?? scope);

export default function Tokens() {
  const tokens = useRequest<Token[]>("./api/tokens");
  const older = useOlder(tokens.data, pageSize, (before) => "./api/tokens?before=" + before);
  // Creating and revoking change the list here instead of loading the first page again, which would drop the older
  // pages already shown. A reload that already has a created token shows it once.
  const [added, setAdded] = useState<Token[]>([]);
  const [revoked, setRevoked] = useState<ReadonlySet<number>>(new Set());
  const rows = useMemo(() => {
    const seen = new Set<number>(revoked);
    return [...added, ...(tokens.data ?? []), ...older.rows].filter((token) => !seen.has(token.id) && !!seen.add(token.id));
  }, [added, revoked, tokens.data, older.rows]);
  const admin = can("admin");
  const logins = useLogins(admin);
  const me = currentUser();
  const mine = (token: Token) => !admin || token.user_id === me?.github_id;
  const owner = (token: Token) => {
    const login = logins.get(token.user_id);
    const name = login ? "@" + login : t("GitHub ID {id}", { id: token.user_id });
    return token.user_id === me?.github_id ? t("{name} (you)", { name }) : name;
  };
  const [name, setName] = useState("");
  const [scope, setScope] = useState("fleet:read");
  const [days, setDays] = useState("30");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [issued, setIssued] = useState<{ id: number; secret: string } | null>(null);
  const [copied, setCopied] = useState("");
  const secretBox = useRef<HTMLElement>(null);
  const form = useRef<HTMLFormElement>(null);
  const operator = can("operator");
  const permitted = (value: string) => ({ viewer: true, operator, admin }[scopeRole(value)]);

  useEffect(() => {
    if (!issued) return;
    const input = secretBox.current?.querySelector("input");
    input?.focus();
    input?.select();
  }, [issued]);

  const hide = () => {
    setIssued(null);
    setCopied("");
  };

  const create = async () => {
    if (busy) return;
    setBusy(true);
    setError("");
    try {
      const { secret, ...token } = await request<Token & { secret: string }>("./api/tokens", { method: "POST", data: { name, scope, days: Number(days) } });
      setCopied("");
      setIssued({ id: token.id, secret });
      setName("");
      setScope("fleet:read");
      setDays("30");
      setAdded((list) => [token, ...list]);
    } catch (failure) {
      if ((failure as ApiError).status !== 401) setError(errorText(failure));
    } finally {
      setBusy(false);
    }
  };

  const revoke = async (token: Token, button: HTMLElement) => {
    const title = mine(token) ? t("Revoke the token {name}?", { name: token.name })
      : t("Revoke the token {name} of {owner}?", { name: token.name, owner: owner(token) });
    if (!await confirm({ title, confirmLabel: t("Revoke"), danger: true, returnFocus: button })) return;
    if (await send("DELETE", "./api/tokens/" + encodeURIComponent(token.id)) === undefined) return;
    if (issued?.id === token.id) hide();
    toast(t("Token revoked."), { tone: "success" });
    setRevoked((ids) => new Set(ids).add(token.id));
  };

  const columns: Column<Token>[] = [
    { key: "name", header: t("Name"), cell: (token) => token.name },
    ...(admin ? [{ key: "owner", header: t("Owner"), cell: owner }] : []),
    { key: "scope", header: t("Scope"), cell: (token) => <>{scopeLabel(token.scope)}<span className="block-sub font-mono">{token.scope}</span></> },
    { key: "expires", header: t("Expires"), align: "end", width: 150, cell: (token) => calendarDay(token.expires_at) },
    { key: "action", header: <span className="sr-only">{t("Actions")}</span>, align: "end", width: 120, cell: (token) => (
      <Button size="sm" variant="secondary" aria-label={mine(token) ? t("Revoke the token {name}", { name: token.name })
        : t("Revoke the token {name} of {owner}", { name: token.name, owner: owner(token) })}
        onClick={(event) => void revoke(token, event.currentTarget)}>{t("Revoke")}</Button>
    ) },
  ];

  return (
    <Page title={t("API tokens")} description={t("Scoped credentials for scripts and integrations.")}>
      <section className="block" aria-labelledby="token-create">
        <h2 id="token-create">{t("Create an API token")}</h2>
        <form ref={form} className="filter-bar" aria-label={t("Create an API token")} onSubmit={(event) => {
          event.preventDefault();
          void create();
        }}>
          <Field label={t("Token name")} required className="filter-grow">
            <Input value={name} onChange={(event) => setName(event.currentTarget.value)} maxLength={80} required placeholder={t("Metrics collector")} />
          </Field>
          <Field label={t("Scope")} description={t(admin ? "An audit log token reads GET /api/audit only, for runquill audit tail."
            : operator ? "Only administrators can create audit log tokens." : "Viewers can create read-only tokens.")}>
            <Select value={scope} onValueChange={setScope}
              options={scopes.map(([value, label]) => ({ value, label: t(label), disabled: !permitted(value) }))} />
          </Field>
          <Field label={t("Valid for days")} required>
            <Input type="number" value={days} onChange={(event) => setDays(event.currentTarget.value)} min={1} max={90} required />
          </Field>
          <Button type="submit" loading={busy}>{t("Create token")}</Button>
          {error && <LoadError error={error} />}
        </form>
      </section>
      {issued && (
        <section className="block" aria-labelledby="token-new" ref={secretBox}>
          <h2 id="token-new">{t("New API token")}</h2>
          <CopyField label={t("New API token")} value={issued.secret} copyLabel={t("Copy token")} copied="Token copied."
            description={t("Copy your token now. Its value is shown once.")} report={setCopied} />
          <div className="row-actions">
            <Button variant="secondary" onClick={() => {
              hide();
              form.current?.querySelector("input")?.focus();
            }}>{t("Hide token")}</Button>
            <span role="status" className="text-sm">{copied}</span>
          </div>
        </section>
      )}
      {tokens.error && (
        <LoadError error={tokens.error} retry={tokens.reload} />
      )}
      <section className="block" aria-labelledby="token-list">
        <h2 id="token-list">{t("Active tokens")}</h2>
        <DataTable aria-label={t("API tokens")} className="rows-2" columns={columns} rows={rows} getRowId={(token) => token.id}
          loading={tokens.loading && !tokens.data}
          empty={t(tokens.error ? "API tokens are unavailable." : "No active API tokens. Create one when a script needs access.")} />
        {older.error && <LoadError error={older.error} />}
        {older.more && (
          <div className="table-foot">
            <Button variant="secondary" loading={older.loading} onClick={older.load}>{t("Load older tokens")}</Button>
          </div>
        )}
      </section>
    </Page>
  );
}
