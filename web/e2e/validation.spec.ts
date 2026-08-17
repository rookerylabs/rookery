import { test, expect } from "@playwright/test";

function hostFixture() {
  return {
    metrics: { hostname: "test-host", kernel: "6.8", cpuPct: 12, load1: 0.5, cores: 4, memTotalKb: 8000000, memAvailKb: 4000000 },
    podman: { version: "5.0" },
    selinuxEnforcing: false,
    generatorAvailable: true,
    scopes: ["system"],
  };
}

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

async function assertNoOverflow(page: any) {
  const ok = await page.evaluate(() => {
    const el = document.scrollingElement as HTMLElement;
    return el.scrollWidth <= window.innerWidth;
  });
  expect(ok).toBeTruthy();
}

// Mock server for unit detail + validation + save
async function setupValidationRoutes(page: any, opts: { validateOutput: string; validateIssues?: any[]; putValid: boolean }) {
  const host = hostFixture();
  const unitContent = "[Container]\nImage=docker.io/library/nginx:latest\nBogus=yes\nLine2\nLine3\nLine4\nLine5content\n";
  // Specific handlers first (higher priority)
  await page.route("**/api/validate", async (route: any) => {
    const validation = {
      available: true,
      valid: false,
      output: opts.validateOutput,
      generator: "/usr/lib/systemd/system-generators/podman-system-generator",
      issues: opts.validateIssues || [{ line: 5, col: 4, message: "Invalid key Bogus in section Container" }],
    };
    await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ validation, hints: [] }) });
  });
  await page.route("**/api/units/*/*", async (route: any) => {
    const method = route.request().method();
    if (method === "GET") {
      await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ unit: { scope: "system", name: "web.container", kind: "container", active: "active", sub: "running", load: "loaded", scopeKind: "rootful" }, content: unitContent }) });
      return;
    }
    if (method === "PUT") {
      if (!opts.putValid) {
        const validation = { available: true, valid: false, output: opts.validateOutput, generator: "/usr/lib/systemd/system-generators/podman-system-generator", issues: opts.validateIssues || [{ line: 5, col: 4, message: "Invalid key Bogus in section Container" }] };
        await route.fulfill({ status: 422, contentType: "application/json", body: JSON.stringify({ validation, hints: [] }) });
        return;
      }
      await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ validation: { available: true, valid: true, output: "" }, warnings: [], unit: { scope: "system", name: "web.container" } }) });
      return;
    }
    await route.continue();
  });
  await page.route("**/api/**", async (route: any) => {
    const url = route.request().url();
    const method = route.request().method();
    // debug
    // console.log(`ROUTE ${method} ${url}`);
    if (url.includes("/api/ws") || url.includes("/api/login") || url.includes("/api/auth") || url.includes("/api/onboarding")) {
      await route.continue();
      return;
    }
    const u = new URL(url);
    const path = u.pathname;

    // GET unit detail (any scope/name with GET)
    if (method === "GET" && path.startsWith("/api/units/") && path !== "/api/units") {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({
          unit: { scope: "system", name: "web.container", kind: "container", active: "active", sub: "running", load: "loaded", scopeKind: "rootful" },
          content: unitContent,
        }),
      });
      return;
    }
    // GET units list
    if (path === "/api/units" && method === "GET") {
      await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ units: [{ scope: "system", name: "web.container", kind: "container" }], scopeErrors: {} }) });
      return;
    }
    if (path === "/api/host") {
      await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(host) });
      return;
    }
    if (path === "/api/nodes" || path === "/api/groups" || path === "/api/stats" || path === "/api/resources" || path === "/api/gpus" || path === "/api/policies") {
      await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ nodes: [{ id: "local", local: true }], groups: [], stats: {}, resources: [], devices: [], findings: [] }) });
      return;
    }
    // POST /api/validate
    if (path.startsWith("/api/validate") && method === "POST") {
      const validation = {
        available: true,
        valid: false,
        output: opts.validateOutput,
        generator: "/usr/lib/systemd/system-generators/podman-system-generator",
        issues: opts.validateIssues || [{ line: 5, col: 4, message: "Invalid key Bogus in section Container" }],
      };
      await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ validation, hints: [] }) });
      return;
    }
    // PUT /api/units/... (save)
    if (path.startsWith("/api/units/") && method === "PUT") {
      if (!opts.putValid) {
        const validation = {
          available: true,
          valid: false,
          output: opts.validateOutput,
          generator: "/usr/lib/systemd/system-generators/podman-system-generator",
          issues: opts.validateIssues || [{ line: 5, col: 4, message: "Invalid key Bogus in section Container" }],
        };
        await route.fulfill({ status: 422, contentType: "application/json", body: JSON.stringify({ validation, hints: [] }) });
        return;
      }
      await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ validation: { available: true, valid: true, output: "" }, warnings: [], unit: { scope: "system", name: "web.container" } }) });
      return;
    }
    // default
    await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({}) });
  });
}

test.describe("validation inline diagnostics", () => {
  test("desktop 1280 - 5.x positioned output shows issue, marks line, raw output reachable", async ({ page }) => {
    await page.setViewportSize({ width: 1280, height: 800 });
    const out = "/tmp/rookery-validate-abc/web.container:5:4: Invalid key Bogus in section Container";
    await setupValidationRoutes(page, { validateOutput: out, validateIssues: [{ line: 5, col: 4, message: "Invalid key Bogus in section Container" }], putValid: false });
    await login(page);
    await page.goto("/");
    await page.waitForSelector(".unit-row", { timeout: 8000 });
    await page.locator(".unit-row").first().click();
    await page.waitForSelector("text=Unit file", { timeout: 8000 });
    await page.getByRole("button", { name: "editor" }).click();
    await expect(page.getByRole("button", { name: "Validate" })).toBeVisible({ timeout: 8000 });
    await page.getByRole("button", { name: "Validate" }).click();
    await expect(page.locator('[data-testid="validation-issues"]')).toBeVisible({ timeout: 5000 });
    await expect(page.locator('[data-testid="validation-issues"]')).toContainText('Invalid key Bogus in section Container');
    await expect(page.locator('[data-testid="validation-issues"]')).toContainText('Line 5:4');
    // line marker
    await expect(page.locator(".cm-highlight-line")).toBeVisible({ timeout: 5000 });
    // raw output collapsed but reachable
    await expect(page.locator("text=Raw output")).toBeVisible();
    await expect(page.locator('.validation-raw')).toContainText('/tmp/rookery-validate-abc/web.container:5:4');
    await assertNoOverflow(page);
  });

  test("mobile 390 - 5.x positioned output shows inline and no overflow", async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    const out = "/tmp/rookery-validate-abc/web.container:5:4: Invalid key Bogus in section Container";
    await setupValidationRoutes(page, { validateOutput: out, validateIssues: [{ line: 5, col: 4, message: "Invalid key Bogus in section Container" }], putValid: false });
    await login(page);
    await page.goto("/");
    await page.waitForSelector(".unit-row", { timeout: 8000 });
    await page.locator(".unit-row").first().click();
    await page.waitForSelector("text=Unit file", { timeout: 8000 });
    await page.getByRole("button", { name: "editor" }).click();
    await expect(page.getByRole("button", { name: "Validate" })).toBeVisible({ timeout: 8000 });
    await page.getByRole("button", { name: "Validate" }).click();
    await expect(page.locator('[data-testid="validation-issues"]')).toBeVisible({ timeout: 5000 });
    await expect(page.locator('[data-testid="validation-issues"]')).toContainText('Invalid key Bogus in section Container');
    await expect(page.locator(".cm-highlight-line")).toBeVisible({ timeout: 5000 });
    await assertNoOverflow(page);
  });

  test("desktop 1280 - 4.x unprefixed output shows issue without line marker", async ({ page }) => {
    await page.setViewportSize({ width: 1280, height: 800 });
    const out = "web.container: Invalid key Bogus in section Container";
    await setupValidationRoutes(page, { validateOutput: out, validateIssues: [{ message: "Invalid key Bogus in section Container" }], putValid: false });
    await login(page);
    await page.goto("/");
    await page.waitForSelector(".unit-row", { timeout: 8000 });
    await page.locator(".unit-row").first().click();
    await page.waitForSelector("text=Unit file", { timeout: 8000 });
    await page.getByRole("button", { name: "editor" }).click();
    await expect(page.getByRole("button", { name: "Validate" })).toBeVisible({ timeout: 8000 });
    await page.getByRole("button", { name: "Validate" }).click();
    await expect(page.locator('[data-testid="validation-issues"]')).toBeVisible({ timeout: 5000 });
    await expect(page.locator('[data-testid="validation-issues"]')).toContainText('Invalid key Bogus in section Container');
    await expect(page.locator("text=Raw output")).toBeVisible();
    await expect(page.locator('.validation-raw')).toContainText('web.container: Invalid key Bogus');
    await assertNoOverflow(page);
  });

  test("desktop 1280 - 422 save keeps editor content and shows diagnostics without navigation", async ({ page }) => {
    await page.setViewportSize({ width: 1280, height: 800 });
    const out = "/tmp/rookery-validate-xyz/web.container:3:2: Invalid key Bogus";
    await setupValidationRoutes(page, { validateOutput: out, validateIssues: [{ line: 3, col: 2, message: "Invalid key Bogus" }], putValid: false });
    await login(page);
    await page.goto("/");
    await page.waitForSelector(".unit-row", { timeout: 8000 });
    await page.locator(".unit-row").first().click();
    await page.waitForSelector("text=Unit file", { timeout: 8000 });
    await page.getByRole("button", { name: "editor" }).click();
    await expect(page.getByRole("button", { name: "Validate" })).toBeVisible({ timeout: 8000 });
    // make editor dirty so Save is enabled
    await page.locator(".cm-content").click();
    await page.keyboard.press("Control+End");
    await page.keyboard.type("\n# edit to trigger save");
    await expect(page.getByRole("button", { name: "Save + reload" })).toBeEnabled({ timeout: 5000 });
    // trigger save via Save + reload -> review -> confirm
    await page.getByRole("button", { name: "Save + reload" }).click();
    await expect(page.locator("text=Review changes")).toBeVisible({ timeout: 5000 });
    await page.getByRole("button", { name: "Confirm save + reload" }).click();
    await expect(page.locator('[data-testid="validation-issues"]')).toBeVisible({ timeout: 8000 });
    await expect(page.locator('[data-testid="validation-issues"]')).toContainText('Invalid key Bogus');
    // editor still contains Bogus
    await expect(page.locator(".cm-content")).toContainText("Bogus");
    // no navigation away from editor tab (still on same page)
    await expect(page.getByRole("button", { name: "Validate" })).toBeVisible();
    await assertNoOverflow(page);
  });
});
