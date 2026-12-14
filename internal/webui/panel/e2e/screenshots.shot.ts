// The screenshots for `npm run screenshots` (panel-v3.md §10): every screen × dark and light × 1440, 1366 and 390
// pixels wide, named SCREEN-THEME-WIDTH.png. Sample-panel screens use the demo's own data; the others open in live
// mode as an admin with the fixed answers below. Add a screen here when it is added to routes.ts.
import { test, type Page } from "@playwright/test";
import { join } from "node:path";
import { startLive } from "./live";

const dir = process.env.RUNQUILL_SCREENSHOTS_DIR ?? "screenshots";
const sizes = [[1440, 900], [1366, 768], [390, 844]] as const;
const themes = ["dark", "light"] as const;

const day = 86_400;
const now = Math.floor(Date.now() / 1000);

const settings = {
  backend: "docker",
  webhook_enabled: true,
  runner_images: [{ label: "ubuntu22.04" }, { label: "debian13" }],
  policy: {
    revision: 3,
    slot_limit: 8,
    poll_interval: "30s",
    runner_image: "ghcr.io/yakisoba0728/runquill-runner:v1.0.0",
    docker_hosts: ["local", "ssh://ci@builder-west", "agent://edge-1"],
    host_limits: { local: 2, "ssh://ci@builder-west": 4 },
    worker_pools: {
      build: { hosts: ["local", "ssh://ci@builder-west"], repositories: null, cpus: 4, memory_mib: 8192, image: "", cache: true,
        cache_writes: "default_branch", max_per_repository: 3, warm: 1 },
    },
  },
};
const team = [
  { github_id: 1, login: "octocat", role: "admin", disabled: false },
  { github_id: 583231, login: "hubot", role: "operator", disabled: false },
  { github_id: 9919, login: "mona", role: "viewer", disabled: false },
  { github_id: 4021, login: "former-contractor", role: "viewer", disabled: true },
];
const audit = [
  ["settings.update", "slot_limit 6 -> 8"], ["job.retry", "4828"], ["host.cordon", "ssh://ci@builder-west"], ["token.create", "metrics"],
  ["user.set.operator", "hubot"], ["session.start", ""], ["queue.backup", ""], ["runner.logs", "runquill-demo-4826"],
].map(([action, target], i) => ({ id: 90 - i, actor: 1, actor_login: "octocat", action, target, occurred_at: now - i * 2400 }));
const tokens = [
  { id: 12, user_id: 1, name: "Metrics collector", scope: "fleet:read", expires_at: now + 21 * day },
  { id: 11, user_id: 583231, name: "Release bot", scope: "jobs:write", expires_at: now + 6 * day },
  { id: 9, user_id: 1, name: "Audit shipper", scope: "audit:read", expires_at: now + 80 * day },
];

/** A live admin screen: the shell's requests come from e2e/live.ts, the screen's from these answers. */
const live = (answers: Record<string, unknown>) => async (page: Page) => {
  await startLive(page, "admin");
  for (const [pattern, json] of Object.entries(answers)) await page.route(pattern, (route) => route.fulfill({ json }));
};

const shots: { name: string; address: string; setup?: (page: Page) => Promise<void> }[] = [
  { name: "home", address: "#/" },
  { name: "jobs", address: "#/jobs" },
  { name: "hosts", address: "#/infra/hosts" },
  { name: "pools", address: "#/infra/pools" },
  { name: "runners", address: "#/infra/runners" },
  { name: "incidents", address: "#/incidents" },
  { name: "monitor", address: "#/monitor" },
  { name: "explore", address: "#/monitor/explore" },
  { name: "usage", address: "#/usage" },
  { name: "settings", address: "#/admin/settings", setup: live({ "**/api/settings": settings }) },
  { name: "team", address: "#/admin/team", setup: live({ "**/api/team?*": team }) },
  { name: "audit", address: "#/admin/audit", setup: live({ "**/api/audit?*": audit }) },
  { name: "backups", address: "#/admin/backups" },
  { name: "migrate", address: "#/admin/migrate" },
  { name: "tokens", address: "#/tokens", setup: live({ "**/api/tokens": tokens, "**/api/team?*": team }) },
];

for (const shot of shots) {
  for (const theme of themes) {
    for (const [width, height] of sizes) {
      test(`${shot.name} ${theme} ${width}`, async ({ page }) => {
        await page.addInitScript((value) => localStorage.setItem("runquill-theme", value), theme);
        await page.emulateMedia({ colorScheme: theme });
        await page.setViewportSize({ width, height });
        await shot.setup?.(page);
        await page.goto("./" + shot.address);
        await page.getByRole("heading", { level: 1 }).first().waitFor();
        await page.waitForLoadState("networkidle");
        await page.evaluate(() => document.fonts.ready);
        // Lazy charts and skeletons settle after the last answer.
        await page.waitForTimeout(400);
        await page.screenshot({ path: join(dir, `${shot.name}-${theme}-${width}.png`), fullPage: true });
      });
    }
  }
}
