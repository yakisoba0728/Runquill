// `npm run screenshots` (scripts/screenshots.mjs): e2e/screenshots.shot.ts against `runquill panel --demo` on its own
// port (PANEL_SCREENSHOTS_PORT, default 18190), never reusing a running server. Chromium only; the PNGs go to
// RUNQUILL_SCREENSHOTS_DIR.
import { defineConfig, devices } from "@playwright/test";

const port = Number(process.env.PANEL_SCREENSHOTS_PORT || 18190);

export default defineConfig({
  testDir: "e2e",
  testMatch: /\.shot\.ts$/,
  fullyParallel: true,
  reporter: "line",
  outputDir: "test-results/screenshots",
  use: { ...devices["Desktop Chrome"], baseURL: `http://127.0.0.1:${port}/`, trace: "off", reducedMotion: "reduce" },
  projects: [{ name: "chromium" }],
  webServer: {
    command: `go run . panel --demo --port ${port}`,
    cwd: "../../..",
    url: `http://127.0.0.1:${port}/`,
    timeout: 180_000,
    reuseExistingServer: false,
  },
});
