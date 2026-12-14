// npm run screenshots [-- DIR] (panel-v3.md §10): a PNG of each screen in dark and light at 1440, 1366 and 390 pixels
// wide, from the committed build that `go run . panel --demo` serves, so run `npm run build` first. Screens the sample
// panel does not show (settings, team, audit log, API tokens) open in live mode with fixed answers, as in e2e/live.ts.
// The folder is DIR, else RUNQUILL_SCREENSHOTS_DIR, else screenshots/ here (ignored by git). The demo server listens on
// --port N, else PANEL_SCREENSHOTS_PORT, else 18190. Other arguments go to Playwright, such as --grep home.
import { spawnSync } from "node:child_process";
import { mkdirSync } from "node:fs";
import { resolve } from "node:path";

const args = process.argv.slice(2);
const dir = resolve(args[0] && !args[0].startsWith("-") ? args.shift() : process.env.RUNQUILL_SCREENSHOTS_DIR || "screenshots");
let port = process.env.PANEL_SCREENSHOTS_PORT || "18190";
const at = args.findIndex((arg) => arg === "--port" || arg.startsWith("--port="));
if (at >= 0) port = args[at].includes("=") ? args.splice(at, 1)[0].slice(7) : args.splice(at, 2)[1];
if (!/^\d+$/.test(port ?? "")) {
  console.error("Use --port with a port number.");
  process.exit(2);
}
mkdirSync(dir, { recursive: true });
const run = spawnSync("npx", ["playwright", "test", "--config", "playwright.screenshots.config.ts", ...args], {
  stdio: "inherit",
  env: { ...process.env, RUNQUILL_SCREENSHOTS_DIR: dir, PANEL_SCREENSHOTS_PORT: port },
});
if (run.status === 0) console.log("Screenshots in " + dir);
process.exit(run.status ?? 1);
