// The v3 jobs screen (panel-v3.md §5.2) in the sample panel: the job pane's stage timeline and tabs, grouping, the
// column menu and saved views kept in this browser.
import { expect, test, type Page } from "@playwright/test";
import { watchPage } from "./live";

let check = () => {};
test.beforeEach(async ({ page }) => {
  check = () => {};
  check = await watchPage(page);
});
test.afterEach(() => check());

const pane = (page: Page) => page.locator(".splitview-body");

test("a job's pane: the stage timeline over the overview, resources, logs and incidents tabs", async ({ page }) => {
  await page.goto("./#/jobs/4826");
  await expect(page.getByRole("heading", { name: "Job #4826" })).toBeVisible();
  const stages = page.getByRole("group", { name: "Stage timeline" });
  // Every stage the sample recorded, in order; the job is running, so execution goes on.
  for (const stage of ["Discovery", "Lease", "JIT registration", "Runner start", "GitHub assignment", "Execution (in progress)"]) {
    await expect(stages.getByLabel(new RegExp("^" + stage.replace(/[()]/g, "\\$&") + ": "))).toHaveCount(1);
  }
  await expect(stages.getByLabel(/^Cleanup: /)).toHaveCount(0);

  const tabs = page.getByRole("tablist", { name: "Job details" });
  await expect(tabs.getByRole("tab")).toHaveText(["Overview", "Resources", "Logs", "Incidents"]);
  await expect(pane(page).getByText("CI on main", { exact: true })).toBeVisible(); // the workflow and branch
  await tabs.getByRole("tab", { name: "Resources" }).click();
  await expect(pane(page).getByText("CPU peak")).toBeVisible();
  await tabs.getByRole("tab", { name: "Logs" }).click();
  await expect(pane(page).getByRole("region", { name: "Runner log output" })).toContainText("Running job: build");

  // A job in cleanup still has its runner; its incidents are its repository's, host's and pool's around its time.
  await page.goto("./#/jobs/4825");
  await expect(page.getByRole("heading", { name: "Job #4825" })).toBeVisible();
  await expect(tabs.getByRole("tab")).toHaveText(["Overview", "Resources", "Logs", "Incidents"]);
  await tabs.getByRole("tab", { name: "Incidents" }).click();
  const related = page.getByRole("list", { name: "Incidents related to job #4825" });
  await expect(related.getByRole("link", { name: "Job failed · garden-lab/forecast" })).toHaveAttribute("href", "#/incidents/42");
  await expect(related).toContainText("This job");
  await expect(related).not.toContainText("Host offline"); // another host, days earlier
});

test("grouping by repository puts each repository's jobs in its own table", async ({ page }) => {
  await page.goto("./#/jobs?tab=running");
  await page.getByRole("combobox", { name: "Grouping" }).click();
  await page.getByRole("option", { name: "Group by repository" }).click();
  await expect(page).toHaveURL(/#\/jobs\?tab=running&group=repository$/);
  await expect(page.getByRole("grid", { name: "Running: garden-lab/papertrail" })).toContainText("#4826");
  await expect(page.getByRole("grid", { name: "Running: garden-lab/pattern-kit" })).toContainText("#4824");
  await page.getByRole("combobox", { name: "Grouping" }).click();
  await page.getByRole("option", { name: "Group by workflow" }).click();
  await expect(page.getByRole("grid", { name: "Running: Lint" })).toContainText("#4824");
});

test("a saved view keeps the filters, grouping and columns, opens again and survives a reload", async ({ page }) => {
  await page.goto("./#/jobs?tab=history&outcome=failed&group=pool");
  await expect(page.getByRole("grid", { name: "Job history: build" })).toContainText("#4819");
  await page.getByRole("button", { name: "Columns" }).click();
  await page.getByRole("menuitemcheckbox", { name: "Host" }).click();
  await page.keyboard.press("Escape");
  await expect(page.getByRole("grid", { name: "Job history: build" }).getByRole("columnheader", { name: "Host" })).toHaveCount(0);

  await page.getByRole("button", { name: "Saved views" }).click();
  await page.getByRole("menuitem", { name: "Save current view…" }).click();
  const dialog = page.getByRole("dialog", { name: "Save current view" });
  await dialog.getByRole("textbox", { name: "View name" }).fill("Failed by pool");
  await dialog.getByRole("button", { name: "Save view" }).click();
  await expect(page.getByRole("button", { name: "Saved views, showing Failed by pool" })).toBeVisible();

  // Another view of the screen, then the saved one again from the menu.
  await page.goto("./#/jobs");
  await page.getByRole("button", { name: "Columns" }).click();
  await page.getByRole("menuitemcheckbox", { name: "Reason" }).click();
  await page.keyboard.press("Escape");
  await page.getByRole("button", { name: "Saved views" }).click();
  await page.getByRole("menuitem", { name: "Failed by pool" }).click();
  await expect(page).toHaveURL(/#\/jobs\?tab=history&outcome=failed&group=pool$/);
  await expect(page.getByRole("grid", { name: "Job history: build" }).getByRole("columnheader", { name: "Host" })).toHaveCount(0);

  await page.reload();
  const trigger = page.getByRole("button", { name: "Saved views, showing Failed by pool" });
  await expect(trigger).toBeVisible();
  await trigger.click();
  await page.getByRole("menuitem", { name: "Delete view “Failed by pool”" }).click();
  await expect(page.getByRole("button", { name: "Saved views" })).toBeVisible();
  await page.getByRole("button", { name: "Saved views" }).click();
  await expect(page.getByRole("menuitem", { name: "Failed by pool" })).toHaveCount(0);
});
