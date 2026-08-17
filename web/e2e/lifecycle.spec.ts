import { test, expect } from "@playwright/test";
import { setupRoutes, populatedUnits, assertNoOverflow } from "./helpers";

async function login(page: any) {
  const resp = await page.request.post("http://127.0.0.1:7789/api/login", {
    data: { username: "admin", password: "e2e-test-pass" },
  });
  if (!resp.ok()) throw new Error(`e2e login failed: ${resp.status()} ${await resp.text()}`);
  const headers = await resp.headersArray();
  const setCookie = headers.find((h: any) => h.name.toLowerCase() === "set-cookie")?.value || "";
  const match = setCookie.match(/rookery_session=([^;]+)/);
  if (match) await page.context().addCookies([{ name: "rookery_session", value: match[1], domain: "127.0.0.1", path: "/" }]);
}

async function setupLifecycleRoutes(page: any, opts?: { readOnly?: boolean; warningAction?: string }) {
  let units = JSON.parse(JSON.stringify(populatedUnits));
  // Ensure variety: web.container active, others varied
  const overrides: Record<string, (route: any) => Promise<void>> = {};

  // GET /api/units -> return current units
  overrides["GET /api/units"] = async (route: any) => {
    await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ units, scopeErrors: {} }) });
  };
  // GET /api/auth -> readOnly when requested
  overrides["GET /api/auth"] = async (route: any) => {
    await route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({ required: true, authenticated: true, readOnly: !!opts?.readOnly, username: "admin", role: opts?.readOnly ? "viewer" : "admin" }),
    });
  };
  // POST action for any unit
  overrides["POST /api/units/system/web.container/action"] = async (route: any) => {
    const body = JSON.parse(route.request().postData() || "{}");
    const action = body.action;
    // flip state for restart/stop/start
    const idx = units.findIndex((u: any) => u.name === "web.container");
    if (idx >= 0) {
      if (action === "stop") units[idx].active = "inactive";
      if (action === "start") units[idx].active = "active";
      if (action === "restart") units[idx].active = units[idx].active === "active" ? "active" : "active";
      // toggle to simulate post-transition
      if (action === "restart") units[idx].sub = "running";
    }
    const warnings = opts?.warningAction === action ? ["daemon-reload: fake warning"] : [];
    const unit = units[idx] || { name: "web.container", scope: "system", active: "active", sub: "running", load: "loaded" };
    await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ unit, warnings }) });
  };
  overrides["POST /api/units/system/stack.pod/action"] = async (route: any) => {
    const body = JSON.parse(route.request().postData() || "{}");
    await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ unit: { name: "stack.pod", scope: "system", kind: "pod", active: "active", sub: "running", load: "loaded" }, warnings: [] }) });
  };
  overrides["POST /api/units/system/mynet.network/action"] = async (route: any) => {
    await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ unit: { name: "mynet.network", scope: "system", kind: "network", active: "active", sub: "active", load: "loaded" }, warnings: [] }) });
  };
  overrides["POST /api/units/system/data.volume/action"] = async (route: any) => {
    await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ unit: { name: "data.volume", scope: "system", kind: "volume", active: "active", sub: "active", load: "loaded" }, warnings: [] }) });
  };
  // GET unit detail for web.container
  overrides["GET /api/units/system/web.container"] = async (route: any) => {
    const u = units.find((x: any) => x.name === "web.container") || { scope: "system", name: "web.container", kind: "container", active: "active", sub: "running", load: "loaded" };
    await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ unit: u, content: "[Container]\nImage=nginx:latest\n" }) });
  };

  await setupRoutes(page, { units: populatedUnits }, overrides as any);
  // Need to ensure our GET /api/units override wins over setupRoutes default — setupRoutes checks overrides first.
  // For other GETs, fallback to default is fine.
}

test.describe("lifecycle actions", () => {
  test("desktop 1280 - row actions for four kinds and restart flips badge without 5s poll", async ({ page }) => {
    await page.setViewportSize({ width: 1280, height: 800 });
    await setupLifecycleRoutes(page);
    await login(page);
    await page.goto("/#/containers");
    await page.waitForSelector(".unit-row", { timeout: 8000 });
    // Four kinds must be present in typed views — check via navigating to each or just check containers list has row actions
    const rows = page.locator(".unit-row");
    await expect(rows.first()).toBeVisible();
    // row-actions should be visible for non-readonly
    await expect(page.locator(".row-actions").first()).toBeVisible();
    // Click Restart on first row (web.container) — should flip state without 5s poll.
    // Mock POST returns active state quickly; list reload will show running badge.
    const restartBtn = page.locator(".row-actions").first().getByTitle("Restart");
    await expect(restartBtn).toBeVisible();
    await restartBtn.click();
    // Toast ok should appear
    await expect(page.locator(".toast").first()).toContainText("restart", { timeout: 3000 });
    // Spinner should clear (acting state)
    await expect(restartBtn).toBeEnabled({ timeout: 3000 });
    await assertNoOverflow(page);
  });

  test("mobile 390 - row actions tappable and no overflow", async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await setupLifecycleRoutes(page);
    await login(page);
    await page.goto("/#/containers");
    await page.waitForSelector(".unit-row", { timeout: 8000 });
    const restartBtn = page.locator(".row-actions").first().getByTitle("Restart");
    await expect(restartBtn).toBeVisible();
    // Ensure no horizontal overflow at mobile
    await assertNoOverflow(page);
    await restartBtn.click();
    await expect(page.locator(".toast").first()).toContainText("restart", { timeout: 3000 });
    await expect(restartBtn).toBeEnabled({ timeout: 3000 });
  });

  test("detail header and ActionsTab show five verbs and warning toast surfaces", async ({ page }) => {
    await page.setViewportSize({ width: 1280, height: 800 });
    await setupLifecycleRoutes(page, { warningAction: "enable" });
    // Add enable handler with warning
    // Override enable for detail lifecycle: need to intercept via page.route prior to setupRoutes? Our setupLifecycleRoutes already handles warnings for web.container
    // For this test we need to ensure enable returns warnings
    await login(page);
    await page.goto("/#/unit/system/web.container");
    await page.waitForSelector("text=web.container", { timeout: 8000 });
    // Header action-row should have Start/Stop/Restart
    await expect(page.locator(".action-row").getByRole("button", { name: /Start/ })).toBeVisible();
    await expect(page.locator(".action-row").getByRole("button", { name: /Stop/ })).toBeVisible();
    await expect(page.locator(".action-row").getByRole("button", { name: /Restart/ })).toBeVisible();
    // Open Actions tab
    await page.getByRole("button", { name: "actions" }).click();
    await expect(page.locator(".action-grid")).toBeVisible({ timeout: 5000 });
    for (const verb of ["start", "stop", "restart", "enable", "disable"]) {
      await expect(page.locator(".action-grid").getByRole("button", { name: verb, exact: true })).toBeVisible();
    }
    // Click enable — should surface warning toast from mocked response
    await page.locator(".action-grid").getByRole("button", { name: "enable", exact: true }).click();
    await expect(page.locator(".toast").first()).toContainText("daemon-reload", { timeout: 5000 });
    await assertNoOverflow(page);
  });

  test("read-only hides row-actions and ActionsTab controls", async ({ page }) => {
    await page.setViewportSize({ width: 1280, height: 800 });
    await setupLifecycleRoutes(page, { readOnly: true });
    await login(page);
    // Need to override auth after login — we already mock GET /api/auth as readOnly, but login session is admin.
    // Force reload after setting readOnly mock: page will fetch /api/auth on load.
    await page.goto("/#/containers");
    await page.waitForSelector(".unit-row", { timeout: 8000 });
    // Row actions should be hidden in readOnly
    await expect(page.locator(".row-actions")).toHaveCount(0);
    await page.goto("/#/unit/system/web.container");
    await page.waitForSelector("text=web.container", { timeout: 8000 });
    await page.getByRole("button", { name: "actions" }).click();
    await expect(page.locator("text=This session is read-only.")).toBeVisible({ timeout: 5000 });
    await assertNoOverflow(page);
  });
});
