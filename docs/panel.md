# Web panel

[Runquill README](../README.md) · [한국어](panel.ko.md)

The panel is a single page served by the manager on `RUNQUILL_PANEL_ADDR`. Set it up as described in [Web panel and team access](operations.md#web-panel-and-team-access). This guide covers what each screen shows and who can use it. The [API description](../api/openapi.yaml) lists every route the panel calls.

The manager and `runquill panel --demo` serve the same panel. Use an evergreen browser (the latest two major releases of Chrome, Edge, Firefox or Safari, from 2024 onward). Panel v1 and its `RUNQUILL_PANEL_V2` opt-out were removed. The manager ignores a leftover `RUNQUILL_PANEL_V2` and logs one warning at startup, and [old addresses](#links-from-panel-v1-and-v2) still open the matching screen.

## Navigation

Screens use URL fragments such as `#/jobs` or `#/infra/hosts`. An unknown or unavailable screen opens **Home**.

| Location | Screens | Minimum role |
| --- | --- | --- |
| Operations | Home, Jobs, Hosts, Worker pools, Runners | Viewer |
| Observability | Incidents, Monitoring, Alerts, Usage | Viewer |
| Administration | Settings, Team, Audit log, Backups, Workflow migration | Admin |
| User menu | API tokens | Viewer |

The administration screens share one **Administration** entry at the foot of the sidebar, which opens `#/admin`, the first of them you can open. A row of tabs under each screen's title moves between them. The sample panel has Backups and Workflow migration only.

The sidebar shows counts for items needing attention, waiting jobs, running runners, unavailable hosts and open incidents. Collapse it to icons with the button at its foot, or press `Cmd+\` on macOS or `Ctrl+\` elsewhere. The top bar holds the time range, the connection state, a bell with the five newest open incidents, the command palette and the user menu. Below it a status band shows the GitHub connection, webhook and poll freshness, hosts online and, for administrators, the last scheduled backup and the alert channels with the notifications that failed or were dropped in the last hour. Only an item with a problem takes a colour, and each opens the screen that explains it. At 900 pixels and narrower the sidebar becomes a drawer behind the menu button. At 520 pixels and narrower a tab bar holds Home, Jobs, Incidents, Hosts and **More**, which opens the drawer, and the status band folds into one line.

Home, Hosts, Worker pools, Incidents and Monitoring follow one time range, from the last 15 minutes to the last 90 days or a range you type. It stays the same when you change screens and is written to the address of those screens, `?range=6h` for a quick range or `?from=…&to=…` for any other, so a copied link opens the same view. A relative range moves with the clock and its charts read new points each minute while the tab is visible. Dragging across a chart sets that span as an absolute range.

- **Home** shows the open incidents, or when the last one was resolved, and what needs attention. Six figures (queued jobs, longest wait, running runners, slots in use, success rate and the 95th percentile scheduler wait) each open the monitoring explorer on their series and carry a trend line. Four charts over the time range show the queue and running runners, the scheduler wait p50 and p95 with the stall alert threshold, slot use per host and finished jobs by result. Select a point or a bar to list the jobs queued in that interval, or a heat map cell to open its host. Each chart also has a table view. Below them are the recent failed jobs, an activity feed of changes while the page is open, the jobs waiting longest, the GitHub connection and the first-job checklist. The charts read the [built-in time series](metrics.md#built-in-time-series) from `GET /api/metrics/query` and show nothing until the manager has recorded points.
- **Incidents** lists the [incidents](notifications.md#events-and-incidents) open during the time range on an **Open incidents** and a **Resolved** tab, filtered by severity, kind and exact scope such as `host:builder-1`. Bars above the list show when each was open, so overlapping problems stand out. Open one, or `#/incidents/ID` from a notification link, for its state, duration, occurrences, acknowledgement and reason; charts of its related series from before it opened to after it ended, with its threshold; the jobs and hosts it names; for administrators, what each channel delivered or failed to deliver, from the incident's own entries in the delivery log; and its history with the notes. Operators acknowledge it, silence notifications for 30 minutes, 1 hour, 4 hours or a length they choose, add notes and go to the jobs to retry. A silence from this screen matches the incident's kind and its host, pool or repository. These actions fit a 390-pixel phone.
- **Monitoring** charts the [built-in time series](metrics.md#built-in-time-series) on five dashboards: the fleet (queue, runners, slots, finished jobs), wait times (scheduler, GitHub assignment and execution p50 and p95, and per pool), hosts (slot use and CPU reservation per host, offline hosts), GitHub (rate limit left, webhook and poll freshness) and notifications (deliveries and failures per channel, open incidents). A panel appears only when `GET /api/metrics/catalog` lists its series. The charts of a dashboard move their crosshairs together. **Explore** on a panel, or a figure on Home, opens the explorer at `#/monitor/explore`: pick a series, its aggregation and up to six scopes to lay over each other, compare with the same span yesterday or last week, drawn dashed in a lighter shade of each scope's colour, draw a threshold and download the points as CSV. Administrators can take that series, scope, aggregation and threshold to the alert rules.
- **Alerts** has four tabs. It is not in the sample panel.
  - **Channels** (`#/alerts/channels`, administrators) shows a card per [notification channel](notifications.md#channels) with its kind, filters and the last four characters of its secret. Add or edit Slack, Discord, Telegram and signed webhook channels with their language, detail, minimum severity, quiet hours and daily digest. Secrets are write-only: leave one empty to keep it. **Send test** shows the response code and the time taken on the card, and Telegram's **Find chats** lists the chats the bot has seen. Turning a channel off and removing it ask first. `RUNQUILL_NOTIFY_URL` shows as a read-only card.
  - **Rules** (`#/alerts/rules`) shows the [alert rules](notifications.md#alert-rules) to everyone and lets administrators change them: each kind's built-in rule (on or off, severity, thresholds, cooldown), threshold rules on the time series, and weekly maintenance windows. Editing a threshold rule previews the last 7 days of its series and counts how often the rule would have opened an incident. The preview reads 5-minute points, so the count is exact for a series the manager checks every 5 minutes, such as a latency series, and an estimate for one it checks every minute. The changes are saved together, with a save bar that keeps you on the screen while changes are unsaved. When someone else saved first, the save is refused and the screen offers to reload. A link to `#/alerts/rules?series=NAME&scope=SCOPE&agg=AGG&op=OP&threshold=N` opens a new rule with those values.
  - **Silences** (`#/alerts/silences`) lists the [silences](notifications.md#silences-and-maintenance-windows) in force and those that ended in the last week. Operators and administrators add one for an incident kind, host, pool or repository for a length, and end one early.
  - **Delivery log** (`#/alerts/deliveries`, administrators) lists each message's channel, event, result, attempts, response code, time taken and error for the last 30 days, filtered by channel and result.
- **Jobs** combines the old queue and job history. **Waiting**, **Running** and **Cleaned up** show the live queue with search and pool filters. The pool column notes the runner OS a job selects with `os__NAME__`. **History** shows seven days of jobs with repository, outcome and time filters, or the jobs queued in one interval when opened from a Home chart. Group the rows by repository, workflow or pool, and hide columns with **Columns**. **Views** saves the tab, filters, grouping and columns under a name and opens them again. Saved views and the column layout stay in this browser for your account and are not sent to the manager.

  Select a job or open `#/jobs/ID` to open its pane. A stage timeline at the top draws discovery, lease, JIT registration, runner start, GitHub assignment, execution and cleanup from the times Runquill recorded, and leaves out a stage it has no times for. A job still in the queue or running shows its current stage up to now. Lease, GitHub assignment and execution are marked against the pool's usual 95th percentile over the last seven days, and a stage that took longer is flagged. Below it, **Overview** shows the workflow, runner label, OS and image, and why the job is waiting or how it ended. **Resources** shows sampled CPU and memory peaks for local Docker jobs and whether the runner hit its memory limit. **Logs** shows the runner's own log while the job has a runner whose log Runquill can read, for operators and administrators. **Incidents** lists the incidents of the job's repository, host and pool from 15 minutes before it was created to 15 minutes after it ended. Operators can retry or cancel eligible jobs. Administrators can run a repository check from **Missing a job?**.
- **Runners** lists runner containers or Pods from the latest snapshot. Select a runner to see its job, runner image, OS and provisioning time. Operators and administrators can open the [**Logs** tab](#runner-logs) at `#/infra/runners/NAME/logs` for runners on `local` or `ssh://` hosts. A failed job's runner [kept for debugging](workers.md#keep-failed-runners-for-debugging) is marked **Kept for debugging** and shows when it is removed and commands that read its log and files. Administrators can remove it with **Remove now**.
- **Hosts** has **Hosts** and **Server resources** tabs. **Hosts** shows a card per host, or a table with **Table** (`?view=table`; the browser remembers the choice). A card shows the host's state, slots in use, CPU and memory reserved for runners, running runners, slots used over the last 24 hours, whether assignments are paused and, while the manager [pulls runner images](runner-images.md#automatic-pulls), whether a `local` or `ssh://` host's image is ready, missing, being pulled or failed to pull, with the pull error. Hosts of a pool with [warm runners](workers.md#keep-runners-warm) show how many warm runners are idle out of the pool's current target, which a [warm schedule](workers.md#change-warm-runners-by-time-of-day) window can set. An offline host shows when it last answered, once it has answered since the manager started. Select a host, or open `#/infra/hosts/NAME`, for its charts of slots, runners and reserved CPU and memory over the time range, its runners and its five most recent incidents. Operators pause or resume assignments there or from a card's or row's menu. Administrators enroll an outbound `agent://` worker, rotate the token of a worker enrolled from the panel, or revoke it after a confirmation, as described in [outbound workers](outbound-workers.md#rotation-and-replacement). **Server resources** is described [below](#server-resources).
- **Worker pools** (`#/infra/pools`) shows a card per pool: hosts ready, slot capacity before the fleet slot limit, idle warm runners against the target per host, the scheduler wait p95 over the time range and, with [elastic limits](elastic-limits.md) enabled, the recent resize decisions on the pool's hosts. A pool with a [warm schedule](workers.md#change-warm-runners-by-time-of-day) shows a week of its windows, Sunday to Sunday on the clock of the pool's `warm_timezone` whatever the browser's time zone, with the current moment marked; the arrows move to other weeks. Below the cards, elastic limits shows the mode, per-host surplus and every recent decision from `GET /api/elastic`.
- **Usage** has three tabs: **Usage** charts [usage statistics](#usage-statistics) by day, repository, pool or host, **Cost** shows the [cost rates and budgets](#usage-costs), and **Right-sizing** lists [right-sizing](#right-sizing) verdicts.
- **Workflow migration** walks an administrator through [workflow migration](workflow-migration.md).
- **Backups** shows the [scheduled backup](backups.md) settings and last run, and downloads a queue backup. Restore stays on the command line.
- **Audit log** lists audited actions with action and actor filters.
- **Team** lets administrators manage up to 100 team members per page.
- **API tokens** in the user menu lets each signed-in user manage the tokens allowed by their role. Administrators see and can revoke every member's tokens, with an **Owner** column.
- **Sign out other sessions** in the user menu ends your sessions in other browsers and keeps this one.
- **Settings** edits the fleet limit, polling interval, runner image, Docker workers and pools, including the runner OS names each pool allows, its [runner sizes](workers.md#give-jobs-bigger-or-smaller-runners), its CPU, memory and [process](workers.md#route-jobs-to-worker-pools) (`pids_limit`) limits and its `warm`, `warm_max_idle_minutes` and [warm schedule](workers.md#change-warm-runners-by-time-of-day) settings, and applies them without a restart. It lists the [runner image catalogue](runner-images.md#the-runner-image-catalogue) read-only. Outbound `agent://` workers come only from `RUNQUILL_DOCKER_HOSTS`. If the deployment no longer matches the saved settings at startup, the manager uses the deployment's `agent://` workers and drops limit and pool entries for workers it no longer has. An `agent://` worker missing from the saved settings keeps its deployment limit and pool. Saved settings that still cannot be applied stop the manager from starting, so saved pool restrictions are never dropped. It logs each change and `runquill doctor` lists it. The saved row is unchanged until you save **Settings** again. The save bar counts unsaved changes and offers **Save** and **Revert**. If you navigate away, the bar keeps you on Settings until you save or choose **Discard and leave**. Reloading saved settings asks for confirmation, and closing or refreshing the browser tab uses the browser’s unsaved-changes prompt.

Queue diagnostics use the same reason codes in the snapshot, the job history API, the CLI and read-only MCP. They distinguish worker availability, repository caps, image preparation and assignment. New jobs also record when Runquill requested JIT registration, GitHub returned it, and the worker runtime accepted the launch. Kubernetes accepts a launch when it creates the Pod. Time between then and GitHub reporting a start can include Pod scheduling and image pulls. Jobs from older releases show the timestamps Runquill recorded at the time.

### Links from panel v1 and v2

The panel rewrites old bookmarks, links in older docs and the CLI's output when it opens them. The screen's item, tab and filters move with it.

| Previous URL | New URL |
| --- | --- |
| `#/overview` | `#/` |
| `#/hosts`, `#/hosts/NAME` | `#/infra/hosts`, `#/infra/hosts/NAME` |
| `#/runners`, `#/runners/NAME`, `#/runners/NAME/logs` | `#/infra/runners`, `#/infra/runners/NAME`, `#/infra/runners/NAME/logs` |
| `#/settings`, `#/team`, `#/audit`, `#/backups`, `#/migrate` | `#/admin/settings`, `#/admin/team`, `#/admin/audit`, `#/admin/backups`, `#/admin/migrate` |
| `#/queue` | `#/jobs` |
| `#/queue?job=ID`, `#/jobs?job=ID` | `#/jobs/ID` |
| `#/runners?runner=NAME` | `#/infra/runners/NAME` |
| `#/logs` | `#/infra/runners` |
| `#/logs?runner=NAME` | `#/infra/runners/NAME/logs` |
| `#/hosts?host=NAME` | `#/infra/hosts/NAME` |
| `#/infra/hosts?tab=pools`, `#/infra/hosts?tab=elastic` | `#/infra/pools` |
| `#/team` for viewers and operators | `#/tokens` |

## Roles and tokens

| Action | Viewer | Operator | Admin |
| --- | --- | --- | --- |
| View the Operations screens, create a `fleet:read` token | Yes | Yes | Yes |
| Pause or resume a host, cancel or retry a waiting job, create `hosts:write` and `jobs:write` tokens | | Yes | Yes |
| Read runner logs (signed-in session only) | | Yes | Yes |
| Acknowledge [incidents](notifications.md#events-and-incidents) and add notes (signed-in session only) | | Yes | Yes |
| Add and end [silences](notifications.md#silences-and-maintenance-windows) (signed-in session only) | | Yes | Yes |
| Team, Audit, Settings, [right-sizing suggestions](#right-sizing) applied to a pool, removing a kept runner, usage cost rates, Migrate, Backups, queue backup download, repository check, [notification channels](notifications.md#channels), [alert rules](notifications.md#alert-rules) and maintenance windows, create an `audit:read` token | | | Yes |

A token has exactly one scope and reaches only the routes of that scope. A `hosts:write`, `jobs:write` or `audit:read` token cannot read the fleet. Tokens never reach browser-only routes, incident acknowledgement and notes, silence changes, or other administrator routes, including runner logs, team, settings, notification channels, alert rule changes, migration and backups.

| Scope | Routes |
| --- | --- |
| `fleet:read` | `GET /snapshot`, `GET /api/events`, `GET /api/jobs`, `GET /api/jobs/{id}`, `GET /api/elastic`, `GET /api/hosts/resources`, `GET /api/usage`, `GET /api/usage/rightsizing`, `GET /api/metrics/catalog`, `GET /api/metrics/query`, `GET /api/incidents`, `GET /api/incidents/{id}`, `GET /api/alerts/rules`, `GET /api/silences`, `POST /mcp` |
| `hosts:write` | `POST /api/hosts/cordon` |
| `jobs:write` | `POST /api/jobs/{id}/cancel`, `POST /api/jobs/{id}/retry` |
| `audit:read` | `GET /api/audit`, for [`runquill audit tail`](remote-cli.md) or a log collector |

`audit:read` is the only token that reaches an administrator route, and only to read the audit log. Only an administrator can create one, the owner must still be an administrator on every request, and lowering the owner's role deletes it like other tokens the new role does not permit. The audit log holds the same entries the **Audit log** screen shows, including setting changes and host names, so treat the token like an administrator credential.

API tokens read error codes instead of raw error text. In `GET /snapshot`, `GET /api/events`, `GET /api/jobs` and `GET /api/jobs/{id}`, the fields `docker_error`, host `error`, job `retry_reason` and `pool_error`, a diagnostic `message` that quotes a retry or validation error, and the last error quoted in an expired job's `failure` hold one of `host_unreachable`, `auth_failed`, `timeout`, `github_api` or `unknown`, because that text can name hosts, paths and engine output. Runquill's own waits read `runner_image_pending`, `runner_image_rejected` or `waiting_for_github_queue`. An incident's `detail.reason` in `GET /api/incidents` and `GET /api/incidents/{id}` is classified the same way. Signed-in panel sessions keep the text. Check the manager logs or the panel for the details.

Each member may hold at most 50 unexpired tokens; revoke one before creating another. `GET /api/tokens` returns 100 tokens per page, newest first. Pass the last ID as `before` for the next page. When an administrator lowers a member's role, Runquill deletes that member's tokens whose scope the new role no longer permits. Promoting the member again does not restore them. A signed-in member keeps their session through a role change: the panel reads the role again after a refused request and when its tab becomes visible, and then shows the screens and controls of the new role.

A panel sign-in lasts 12 hours, and signing in again starts a separate session. `POST /api/logout/others` ends your other sessions and keeps the current one. Runquill deletes expired sessions and API tokens every hour, so they do not collect in the queue database and its backups. Only an `Authorization: Bearer` header is read as an API token. Another scheme, such as HTTP Basic authentication added by a proxy in front of the panel, leaves the sign-in cookie in use.

### Failed sign-ins

Runquill counts failed sessions, API tokens and sign-in callbacks by client address. When one address presents credentials that fail 30 times within a minute, its requests get HTTP `429` with `Retry-After` until that minute ends. The credential is not looked up, and the manager logs `refusing a client that keeps failing authentication` once. This covers the panel, the [remote CLI](remote-cli.md) and [MCP](mcp.md). The address is the peer the manager sees, and an IPv6 address counts by its /64. Behind a reverse proxy or a tunnel, every client shares the proxy's address, because Runquill does not read `X-Forwarded-For`. So that one misconfigured client cannot lock out the team, a session or token that passed in the last hour keeps working from a refused address. A sign-in that completes and a token created in the meantime also work. A member whose session has gone unused for an hour and who arrives during that minute sees the sign-in screen and can sign in again. Requests without a credential are not counted. A session cookie that no longer works is cleared, so a browser left on an expired session stops adding failures. [Outbound workers](outbound-workers.md#failed-credentials) and the webhook are counted separately.

## Server resources

The **Server resources** table under **Hosts** comes from `GET /api/hosts/resources`, which any role and a `fleet:read` token can read. Each number comes from data the manager already has. Opening the screen runs no command on a host, except one engine `info` call while the manager has not yet read that host since it started or since settings changed. A host whose engine did not answer is asked again at most every 30 seconds:

| Column | Source |
| --- | --- |
| CPUs, Memory | The engine's `info` report, which the manager reads once per host to place runners and then keeps. |
| Slots used | The fleet snapshot: occupied and reserved slots out of the host's slot limit. |
| Reserved CPU, Reserved memory | What runners holding a slot were promised: the pool's `cpus` and `memory_mib` times the occupied slots. When [elastic limits](elastic-limits.md) sample the host, the runners' current limits instead. A pool without a limit shows **Unlimited**. |
| Runner usage | The elastic limits loop's last sample. It is shown only for the `local` host with `RUNQUILL_ELASTIC` set and a pool that sets `cpus` or `memory_mib`, and otherwise reads **Not sampled**. |
| Disk | Runquill-pulled runner images still on the host and the runner cache volumes, from `docker system df -v` and `image inspect`. |

Disk use is measured only when someone selects **Measure disk use** (`GET /api/hosts/resources?disk=1`), because `docker system df -v` walks every volume. One measurement runs at a time for all users and its result is kept for 10 minutes, or for 1 minute when a host could not be measured. A measurement that takes longer than 3 seconds finishes in the background, and the panel asks again for its result. Podman cannot size volumes cheaply, so the cache size reads **size unknown** there.

The manager cannot read outbound `agent://` workers or Kubernetes nodes. Their capacity, usage and disk read **Not available** instead of zero. An `agent://` worker still shows its reservations, which come from the pool settings. A `local` or `ssh://` host whose engine does not answer shows the error instead of its capacity.

## Command palette and themes

Press Cmd+K on macOS or Ctrl+K elsewhere, or `/` outside a text field, to open the command palette. It lists the screens you can open, commands of the current screen, language and theme switches, refresh and sign-out, and matching runners, jobs and hosts once you type. Type a job number such as `4827` or `#4827` to open that job, including a finished one that is only in the history. Use the arrow keys, Page Up and Page Down, Enter and Esc.

The theme follows the system by default. Choose Light or Dark from the user menu or the palette. The choice is stored in the browser under `runquill-theme`. The language follows the browser unless you pick English or 한국어, which is stored under `runquill-language`.

## Live updates

The panel subscribes to `GET /api/events`, a Server-Sent Events stream of the fleet snapshot. The manager checks for changes every 2 seconds, sends a keep-alive every 15 seconds and closes each stream after 10 minutes so the browser reconnects and is authorized again. Signing out, revoking the API token, the session or token expiring, and changing or disabling the user's role end the affected streams at once, and the reconnect is authorized with the current access. One manager accepts 64 streams for panel sessions and 64 for API tokens, and 4 of each per user. Viewers and operators share 56 of the session streams. The last 8 are kept for admins, so an admin still gets live updates when other members have filled the rest.

If the stream does not reopen within 10 seconds, or the server refuses it, the panel polls `GET /snapshot` every 3 seconds and backs off up to 30 seconds while the manager is unreachable. It tries the stream again after 60 seconds. An open stream that delivers nothing for 60 seconds is reopened, because a broken connection can stay open without an error. When the server ends a stream, the panel also reads the signed-in user again, so a changed role takes effect at once. The indicator in the sidebar shows **Live**, **Polling**, **Reconnecting**, **Connection lost** or **Paused while hidden**. Hover or focus it to read its state.

## Usage statistics

Usage counts finished jobs: jobs, failures, runner time and queue wait. Each job counts once, on the UTC day it finished, grouped by day, repository, pool or host.

- **Failed** means Runquill gave up on the job (24 hours without a start) or it was cancelled in the panel. It is not the GitHub job conclusion.
- **Succeeded on GitHub** and **Failed on GitHub** count GitHub's own job conclusion, returned by `GET /api/usage` as `github_succeeded` (`success`) and `github_failed` (`failure`, `timed_out` or `startup_failure`). The job history shows each job's conclusion in its **GitHub conclusion** column. Other conclusions, such as `cancelled` or `skipped`, and jobs without a recorded conclusion count in neither. Days rolled up before an upgrade that records conclusions read zero, and a conclusion GitHub reports after the job was rolled up appears in the job history but not in these counts.
- **Runner time** runs from runner provisioning to runner cleanup.
- **Wait** runs from queueing to provisioning, or to the failure for jobs that never got a runner. Median and 95th percentile are estimated from fixed histogram buckets.

The scheduler folds finished jobs into a daily rollup before the seven-day job history removes them. Rollup rows are kept for 400 UTC days, and one request covers at most 400 days. The rollup lives in the queue database but is not part of queue backups, so a restored queue starts with empty statistics.

### Usage costs

When cost rates are set, **Usage** also turns runner time into money. Runner time is the only unit the statistics keep, so rates are per runner-hour:

- **Runner cost** is runner time at your own rate. Give each worker pool its own rate when its machines cost more or less; a pool without a rate uses the default rate. The default pool is named `default`.
- **GitHub-hosted estimate** is what the same runner time would have cost on GitHub-hosted runners, at a per-minute price you enter. Like GitHub's billing, each job is rounded up to a whole minute. Days rolled up before an upgrade that records whole minutes count exact runner time instead.
- **Savings** is the GitHub-hosted estimate minus the runner cost. It is shown only when both rates cover all of the runner time, and is negative when GitHub-hosted runners would have cost less.

Runquill ships no prices, because they change. Copy the per-minute price of the GitHub-hosted runner your jobs would otherwise use from [GitHub's runner pricing](https://docs.github.com/en/billing/reference/actions-runner-pricing), and set your own runner-hour cost from your infrastructure bill.

Administrators choose **Set cost rates** (or **Edit cost rates**) on the **Usage** or **Cost** tab. The currency is a three-letter ISO 4217 code such as `USD` or `KRW`, and amounts use its own decimal places. A rate of `0` is free; an empty rate is not set. Time in a pool without a rate is left out of that amount, and the amount reads **At least**. **Turn off costs** removes the rates. Rates apply to every day in the range, including days before they were set. When no rate is set, **Usage**, `GET /api/usage`, `runquill usage` and the MCP `usage_summary` tool show exactly what they showed before.

The same dialog sets a **Daily budget** and a **Monthly budget**, in the same currency. With a runner-hour rate, Runquill opens a [`cost_budget` incident](notifications.md#events-and-incidents) once per UTC day or month whose runner cost passes its budget. The **Cost** tab shows today's and this month's runner cost against the budgets, from the UTC month so far, and the rates in force for each pool.

The rates are saved with the operation settings, so queue backups include them, and each change is audited as `usage_cost.update`. `PUT /api/settings` keeps them as they are; the panel saves them with `PUT /api/usage/cost`. A deployment can set default rates with [`RUNQUILL_USAGE_COST`](operations.md#usage-costs); rates saved in the panel replace them.

## Right-sizing

The **Right-sizing** table on **Usage** comes from `GET /api/usage/rightsizing`, the same report as `runquill usage --rightsizing`. Choose a pool or workflow job grouping and 1 to 7 days. For CPU and memory, each row shows the largest sampled peak against the newest job's limit and a verdict: **Tight** (a peak above 80% of the limit, or a memory kill), **Oversized** (every peak below 25% of the limit, over at least 3 sampled jobs), **Fits**, **Too few jobs** or **No limit**. Only jobs whose runners were sampled count, which today means the `local` Docker host.

A tight or oversized limit comes with a suggested limit that puts the highest peak at about 60% of it, in `suggested`. A tight limit grows to at least 1.5 times its value, and an oversized one never grows. CPU rounds up to a quarter core and memory to 256 MiB. The pool grouping lists each [runner size](workers.md#give-jobs-bigger-or-smaller-runners) as its own row, with `pool` and `size` fields.

With the pool grouping, administrators see an **Apply** button on a row whose suggestion differs from the saved limit of its pool or runner size. A confirmation lists the current and new CPU and memory limits. Applying saves the settings through `PUT /api/settings`, as the **Settings** screen does, so the change needs the administrator role, is refused when someone saved in between, and appears in the audit log as `settings.update`. Runners started after the save get the new limits. Viewers and operators see the suggestions without the button, and the button is absent on K3s, which does not use worker pools.

## Runner logs

Open **Runners**, select a runner and choose **Logs**. Operators and administrators can read the container output of a runner that currently holds a job, or of a stopped runner kept for debugging. This is the output of the runner process (`docker logs --timestamps`, or `podman logs` with `RUNQUILL_CONTAINER_ENGINE=podman`), not the GitHub step log, which stays on GitHub. Each view is audited as `runner.logs`.

- Only runners on the `local` Docker host and `ssh://` hosts are supported. Kubernetes and `agent://` runners answer that logs are unavailable. The manager connects only to a host in the current configuration, so a runner whose host was removed from the settings also answers that logs are unavailable.
- A request returns up to 2000 recent lines, or follows new lines for up to 15 minutes. Signing out, the session expiring, or changing or disabling the user's role ends a followed log at once. Output stops at 8 MiB, and runs of 200 or more base64 characters are replaced with `[redacted]` as a second guard for runner credentials.
- At most 8 log requests run at once. API tokens cannot read logs.
- The manager reads logs with the CLI that `RUNQUILL_CONTAINER_ENGINE` selects and reaches `ssh://` hosts the same way it starts runners there.

Runner log streaming has been tested against a fake engine command only. It has not yet been exercised on a real fleet.
