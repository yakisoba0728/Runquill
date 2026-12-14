// Large queues and long table text: home groups job problems, the jobs table shows 200 rows at a time and
// searches without writing the address per key, and cells that cut their text show it whole on hover.
import { expect, test, type Page } from "@playwright/test";
import { sample } from "../src/demo";
import type { Snapshot } from "../src/types";
import { startLive, watchPage } from "./live";

// A no-op until watchPage runs, so a beforeEach that fails first reports its own error, not "check is not a function";
// reset each time so a failed setup never checks the previous test's page.
let check = () => {};
test.beforeEach(async ({ page }) => {
  check = () => {};
  check = await watchPage(page);
});
test.afterEach(() => check());

/** The first sample with 1500 waiting jobs, every third one waiting to retry, in queue order 1…1500. */
function busy(): Snapshot {
  const snapshot = sample("first").snapshot;
  snapshot.fleet!.jobs = Array.from({ length: 1500 }, (_, i) => ({
    id: i + 1, repository: "garden-lab/r" + (i % 40), status: i % 3 ? "WAITING" : "RETRY", queue_position: i + 1,
    retry_reason: i % 3 ? undefined : "select runner image: runner image \"ubuntu2004\" is not in the runner image catalogue",
  }));
  return snapshot;
}

const bodyRows = (page: Page) => page.getByRole("grid", { name: "Waiting" }).locator(".data-table-body > [role=row]");

test("a large queue: one attention item per kind, linking to the filtered queue", async ({ page }) => {
  await startLive(page, "viewer", busy());
  await page.goto("./#/");
  const list = page.locator(".attention > li");
  const group = page.getByRole("link", { name: "500 jobs are waiting to retry" });
  await expect(group).toHaveAttribute("href", "#/jobs?state=RETRY");
  await expect(page.getByRole("link", { name: /builder-east is unavailable/ })).toBeVisible(); // not buried
  const n = await list.count();
  expect(n).toBeLessThanOrEqual(5);
  await expect(page.getByRole("heading", { name: `Needs attention (${n})` })).toBeVisible();
  await expect(page.getByRole("link", { name: new RegExp(`^Home ${n} need attention`) })).toBeVisible();

  await group.click();
  await expect(page).toHaveURL(/#\/jobs\?state=RETRY$/);
  await expect(page.getByRole("combobox", { name: "State" })).toContainText("Retry scheduled");
  await expect(bodyRows(page)).toHaveCount(200);
  await expect(page.getByText("200 of 500 shown")).toBeVisible();
});

test("the jobs table shows 200 rows, more on request, and always the open job", async ({ page }) => {
  await startLive(page, "viewer", busy());
  await page.goto("./#/jobs");
  await expect(bodyRows(page)).toHaveCount(200);
  await expect(page.getByText("200 of 1,500 shown")).toBeVisible();
  const more = page.getByRole("button", { name: "Show more" });
  await more.focus();
  await page.keyboard.press("Enter");
  await expect(bodyRows(page)).toHaveCount(400);
  await expect(bodyRows(page).nth(200)).toBeFocused(); // the first row it revealed
  await expect(bodyRows(page).nth(200)).toContainText("#201");

  // j past the last shown row opens the next job and shows its row.
  await page.goto("./#/jobs/200");
  await page.reload(); // a fresh screen: 200 rows again
  await expect(bodyRows(page)).toHaveCount(200);
  await page.getByRole("heading", { name: "Job #200" }).click();
  await page.keyboard.press("j");
  await expect(page).toHaveURL(/#\/jobs\/201$/);
  await expect(page.getByRole("heading", { name: "Job #201" })).toBeVisible();
  await expect(bodyRows(page)).toHaveCount(201);
  await expect(bodyRows(page).nth(200)).toContainText("#201");
});

test("job search filters as typed and writes the address once", async ({ page }) => {
  await startLive(page, "viewer", busy());
  await page.goto("./#/jobs");
  await expect(bodyRows(page)).toHaveCount(200);
  const search = page.getByRole("searchbox", { name: "Filter jobs" });
  await search.pressSequentially("1499", { delay: 20 });
  await expect(page).toHaveURL(/#\/jobs\?q=1499$/);
  await expect(bodyRows(page)).toHaveCount(1);
  await expect(search).toHaveValue("1499");
  // Clear filters empties the box too.
  await search.fill("no such repository");
  await page.getByRole("button", { name: "Clear filters" }).click();
  await expect(page).toHaveURL(/#\/jobs$/);
  await expect(search).toHaveValue("");
  await expect(bodyRows(page)).toHaveCount(200);
  // Clearing before the typed text reaches the address drops the text too, rather than writing it afterwards.
  await page.goto("./#/jobs?state=OFFLINE");
  await search.fill("1499");
  await page.getByRole("button", { name: "Clear filters" }).click();
  await expect(search).toHaveValue("");
  await page.waitForTimeout(500);
  await expect(page).toHaveURL(/#\/jobs$/);
  await expect(bodyRows(page)).toHaveCount(200);
});

test("grouped attention items are translated", async ({ page }) => {
  await startLive(page, "viewer", busy());
  await page.goto("./?lang=ko#/");
  await expect(page.getByRole("link", { name: "작업 500개가 재시도를 기다립니다" })).toBeVisible();
});

test("server messages are translated from their own catalogue", async ({ page }) => {
  // The template is in ko.server.json, a chunk apart from the panel's own text in ko.json.
  await page.goto("./?lang=ko#/infra/hosts");
  await expect(page.getByText("러너 이미지 ghcr.io/garden-lab/runner-build:2026.11를 받는 중입니다.").first()).toBeVisible();
  await expect(page.getByRole("heading", { name: "호스트" })).toBeVisible();
});

test.describe("sample panel at 1366px", () => {
  test.use({ viewport: { width: 1366, height: 768 } });

  test("cut cells show their whole text on hover", async ({ page }) => {
    await page.goto("./#/jobs");
    await expect(page.getByRole("grid", { name: "Waiting" }).getByTitle(
      'select runner image: runner image "ubuntu2004" is not in the runner image catalogue; add it to RUNQUILL_RUNNER_IMAGES',
    )).toBeVisible();
    await expect(page.getByRole("grid", { name: "Waiting" }).getByTitle("Runner OS debian13")).toBeVisible();
    await page.goto("./#/infra/hosts");
    await expect(page.getByTitle("pulling runner image ghcr.io/garden-lab/runner-build:2026.11")).toBeVisible();
  });

  test("the runners table fits, with the image under the runner name", async ({ page }) => {
    await page.goto("./#/infra/runners");
    const table = page.locator(".data-table").filter({ has: page.getByRole("grid", { name: "Runner inventory" }) });
    await expect(table.getByTitle("ghcr.io/yakisoba0728/runquill-runner:v0.3.3", { exact: true })).toBeVisible();
    await expect(table.getByRole("link", { name: "View logs for runquill-demo-4826" })).toBeVisible();
    expect(await table.evaluate((element) => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(0);
  });
});

test.describe("sample panel at phone width", () => {
  test.use({ viewport: { width: 320, height: 720 } });

  test("tables keep the state in view without scrolling sideways (issue #53)", async ({ page }) => {
    for (const [hash, grid, state] of [
      ["./#/infra/runners", "Runner inventory", "Running"],
      ["./#/jobs", "Waiting", "Waiting"],
      ["./#/infra/hosts?view=table", "Hosts", "Unavailable"],
    ]) {
      await page.goto(hash);
      const table = page.locator(".data-table").filter({ has: page.getByRole("grid", { name: grid }) });
      await expect(table.getByText(state, { exact: true }).first()).toBeInViewport();
      expect(await table.evaluate((element) => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(0);
    }
    // The job number moves under the repository when its column is left out.
    await page.goto("./#/jobs");
    await expect(page.getByRole("grid", { name: "Waiting" }).getByText("#4827")).toBeVisible();
  });
});
