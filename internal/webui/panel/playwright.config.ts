// Browser tests (design §7.2) against the real Go server: `runquill panel --demo` serves the committed panelv2/ build
// with the real CSP. Live-mode tests intercept /, /api/* and /snapshot (e2e/live.ts). Run `npm run build` first.
// `npm run e2e` runs Chromium locally; CI uses `npx playwright test` for all three engines. PANEL_E2E_PORT moves the
// demo server off 18181, for example when another checkout's server holds it (CI=1 never reuses a running one).
import { defineConfig, devices } from "@playwright/test";

const port = Number(process.env.PANEL_E2E_PORT || 18181);

export default defineConfig({
  testDir: "e2e",
  testMatch: /\.e2e\.ts$/,
  fullyParallel: true,
  reporter: "list",
  use: { baseURL: `http://127.0.0.1:${port}/`, trace: "off" },
  projects: [
    { name: "chromium", use: { ...devices["Desktop Chrome"] } },
    { name: "firefox", use: { ...devices["Desktop Firefox"] } },
    { name: "webkit", use: { ...devices["Desktop Safari"] } },
  ],
  webServer: {
    command: `go run . panel --demo --port ${port}`,
    cwd: "../../..",
    url: `http://127.0.0.1:${port}/`,
    timeout: 180_000,
    reuseExistingServer: !process.env.CI,
  },
});
