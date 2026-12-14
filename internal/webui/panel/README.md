# Runquill panel v2 (source)

The rebuilt operations panel: React 19, TypeScript and [Stratum](https://www.npmjs.com/package/@yakihyuk0728/stratum-ui) `0.6.1`, built with Vite. The design and its phases are in [docs/design/panel-v2.md](../../../docs/design/panel-v2.md). Phase 1 covers the shell, sign-in, live updates, routing, translations, the command palette and the Overview screen. Phase 2 adds the Jobs, Runners, Hosts and Usage screens. Phase 3 adds the operator and admin actions on them: job retry and cancel, the repository check, pausing a host, worker enrollment and the runner Logs tab. Phase 4 adds the administration screens (Settings, Team, Audit log, Backups, Workflow migration) and API tokens. Phase 5 makes v2 the default panel. Panel v3 ([docs/design/panel-v3.md](../../../docs/design/panel-v3.md)) grows it into an operations console in place: P1 adds the v3 shell, the v3 addresses, the global time range, the time series hook and the Home screen, which replaces Overview. P5 groups the administration screens under one rail entry with link tabs (`src/screens/admin/parts.tsx`) and removes panel v1.

## Build

Use the Node version in `.node-version` (26.13.1).

```bash
cd internal/webui/panel
npm ci
npm run dev          # sample panel at http://127.0.0.1:5173
RUNQUILL_PANEL_DEV_TARGET=http://127.0.0.1:8081 npm run dev   # proxies /api, /snapshot and /auth to a local manager
npm run typecheck && npm test
npm run build        # writes ../panelv2/, commit the result
npm run screenshots  # PNGs of each screen × theme × width, see docs/development.md
npm run size         # gzip size limits, a safety net for runaway growth (docs/design/panel-v3.md §7)
npx playwright install  # on Ubuntu, add --with-deps
npx playwright test     # Chromium, Firefox and WebKit against the Go demo server
npm run e2e             # Chromium only
```

The e2e tests use the committed `panelv2/` build that the Go server embeds, so run `npm run build` first. CI runs all three engines with the pinned Playwright release and caches their binaries. The demo server listens on port 18181, or `PANEL_E2E_PORT`. Outside CI a server already on that port is reused, so stop it, set `CI=1` or pick another port when another checkout may be serving its own build. Live-mode tests keep the server's page and CSP but answer `/api/*` and `/snapshot` themselves (`e2e/live.ts`): a real manager session needs a GitHub sign-in.

The build is byte-identical across runs and across macOS arm64, Linux arm64 and Linux amd64 with the same lockfile and Node version. `go build` never needs Node, because the output is committed. From the repository root, run `go run . panel --demo` to try the embedded sample panel. `.gitattributes` marks the directory as generated.

## Output

```
internal/webui/panelv2/
  index.html                  <body data-mode="demo">; one <script src> per file, no inline script or style
  theme.js                    public/theme.js as is: applies the saved theme before the first paint
  assets/panel-<hash>.js      entry: shell, sign-in, live store, router and everything they import statically; no
                              static imports of its own (loads the screens with import(`./…`))
  assets/panel-<hash>.css     stratum.css (rules for unused classes removed) + src/panel.css
  assets/chunk-<hash>.js      lazy: each screen, the Korean catalogue, the server message templates, and code only
                              screens share
  assets/demo-<hash>.js       lazy, sample panel only: everything under src/demo/
```

The `$initial` group in `vite.config.ts` keeps the entry whole (design §7.7). The `stratumCss` plugin in the same file runs `scripts/stratum-css.ts` on `stratum.css` at build time: it keeps the rules whose classes appear as words in `src`, `public` and `index.html` or in the Stratum modules the panel imports, plus prefixes built at run time (`btn-${…}`), and drops the rest. A Stratum class the panel starts using comes back on the next build. Check a new component's look in the built panel, not only in `npm run dev`, which serves the whole file. Every file in `assets/` matches `^(panel|chunk|demo)-[A-Za-z0-9_-]+\.(js|css)$`, and no name starts with `_` or `.` (a directory `go:embed` drops those). The sample fixtures are grouped into `demo-*` by module path (`src/demo/`). Code in `src/demo/` imports only types from the rest of `src`, so no shared code ends up in that chunk.

## What the server must serve

The manager and demo serve these routes. Panel v1 and its `RUNQUILL_PANEL_V2` opt-out were removed; the manager ignores a leftover setting with one startup warning, and every other path is 404.

| Route | Answer |
| --- | --- |
| `GET /` | `index.html`. A live panel replaces `data-mode="demo"` with `data-mode="live"`. |
| `GET /theme.js` | `theme.js` |
| `GET /assets/{file}` | 400 unless the name matches the pattern above. A live panel answers 404 for `demo-*`; `panel --demo` serves it. |

Keep the same headers on every route. That includes the CSP `default-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'` and `Cache-Control: no-store`. The build was checked in Chromium under exactly that policy, with no violations. The app calls every route relative to the page, so it also works under a sub-path such as GitHub Pages. The shell uses `/api/me`, `/api/logout`, `/api/logout/others`, `/api/events`, `/snapshot` and `./auth/github`. The screens use `/api/metrics/query`, `/api/incidents`, `/api/notify/channels`, `/api/jobs` (history, detail, retry and cancel), `/api/diagnose`, `/api/runners/{name}/logs`, `/api/hosts/cordon`, `/api/hosts/resources`, `/api/hosts/{name}/…` (worker enrollment, rotation and revocation), `/api/elastic`, `/api/team`, `/api/tokens`, `/api/settings`, `/api/usage`, `/api/usage/rightsizing`, `/api/migrate/…`, `/api/audit`, `/api/backup` and `/api/backups/…`. [`api/openapi.yaml`](../../../api/openapi.yaml) describes these API routes.

## Layout

- `src/main.tsx`: language, then the session or the sample panel, then render inside Stratum's `LocaleProvider`, so Stratum's own wording (dialog buttons, table states, the save bar) follows the panel language. `src/i18n/stratum.ts` holds the few Stratum messages the panel words differently. A `?lang=` parameter is removed from the address once the choice is stored.
- `src/live.ts`: the SSE/polling state machine from v1, as a store for `useSyncExternalStore`.
- `src/router.ts`, `src/routes.ts`: hash routes, the v1 and v2 address rewrites (`moved`, `legacy`) and the screen table. Infrastructure, alerts and administration screens take two path segments (`infra/hosts`).
- `src/Shell.tsx`, `src/StatusBand.tsx`, `src/icons.tsx`: the v3 shell (panel-v3.md §3): rail with sections, icons and badges, top bar, status band, phone tab bar and drawer.
- `src/timerange.ts`: the global time range store and its `?range=` / `?from=&to=` address form; only screens marked `timed` in `routes.ts` write it to the address.
- `src/series.ts`: `useSeries(queries)` for charts (panel-v3.md §8). The series a screen asks for in one render go out together, one request per scope, aggregation and step; answers are cached per minute-rounded range, read again each minute for a live range while the tab shows, and aborted when no screen waits for them.
- `src/incidents.ts`, `src/activity.ts`: incident wording and links, and the Home activity feed built from snapshot changes.
- `src/i18n/`: `ko.json`, `ko.server.json` and `server-patterns.json`, converted once from the removed v1 panel's `i18n.js`. The keys are the English text. Add a translation for every new English string: the panel's own text in `ko.json`, and what the server sends (error messages, audit action names, the templates in `server-patterns.json`) in `ko.server.json`. Korean pages load both chunks before the first render. Tests check the literals in `src`, that no key is in both files, and that server messages are in `ko.server.json`.
- `src/request.ts`: `useRequest` for screen REST loads, with optional polling, and `useOlder` for "Load older" pages with a `before` cursor. `src/commands.ts`: palette commands a screen (and its open pane) registers.
- `src/session.ts`: the signed-in user as a store and `can(role)`, always false in the sample panel. It reads `/api/me` again after a 403 and when the tab shows, so a role change re-renders the shell. `src/actions.ts`: `send()`/`post()` for writes (failures, 403 included, as a toast), `useBusy()` for a button's pending state and `saveFile()`. `src/dialogs.tsx`: `confirm()`.
- `src/router.ts` also holds the leave guard (`useLeaveGuard`): the settings screen blocks leaving with unsaved changes and its SaveBar offers "Discard and leave".
- `src/components/`: thin wrappers that give Stratum components the panel's defaults (`Notice` and `LoadError` on Alert, `ScreenSkeleton`) and local stand-ins for parts Stratum does not have yet (design §8). `index.tsx` is in the entry chunk; parts only screens use (`metrics.tsx` with `Meter` and `StatTile`, `StageBar`, `ResourceMeters`, `BarChart`, `CopyField`, `RowMenu`) have their own files. `src/narrow.ts` trims wide tables to their first column and state at phone width. `RowMenu` is the row action menu of the waiting tab and the hosts table (Stratum has no row action column yet). The log viewer is `src/screens/runners/RunnerLogs.tsx`.
- `src/screens/<id>/`: one lazy chunk per screen. Rules worth testing on their own live beside the screen (`settings/draft.ts`, `migrate/mapping.ts`).
- `src/demo/`: sample scenarios and the GET fixtures (`fixtures.ts`, runner logs included; `metrics.ts`, seven days of deterministic time series and each scenario's incidents), built into `demo-*` only. `main.tsx` registers `answer` with `answerSamples` in `api.ts`, so the sample panel never reaches a server.
