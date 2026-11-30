import { test, expect } from "@playwright/test";

type Capture = { method: string; url: string; body: any };

function fixtures() {
  return {
    host: {
      metrics: { hostname: "test-host", kernel: "6.8", cpuPct: 12, load1: 0.5, cores: 4, memTotalKb: 8000000, memAvailKb: 4000000 },
      podman: { version: "5.0" },
      selinuxEnforcing: false,
      generatorAvailable: true,
      scopes: ["system"],
    },
    units: {
      units: [{ scope: "system", name: "web.container", kind: "container", active: "active", sub: "running", load: "loaded", service: "web.service", path: "/etc/containers/systemd/web.container" }],
      scopeErrors: {},
    },
    nodes: { nodes: [{ id: "local", local: true, displayName: "local", running: 1, units: 1 }], license: { edition: "free", managedNodes: 1, nodesRemaining: 2 } },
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
  if (match) {
    await page.context().addCookies([{ name: "rookery_session", value: match[1], domain: "127.0.0.1", path: "/" }]);
  }
}

async function setupEditorRoutes(page: any, opts: {
  initialContent: string;
  refetchContent?: string;
  putResponse?: { status: number; body: any };
  onPut?: (cap: Capture) => void;
}) {
  const data = fixtures();
  let getCount = 0;
  const captured: Capture[] = [];
  await page.route("**/api/**", async (route: any) => {
    const req = route.request();
    const url = req.url();
    if (url.includes("/api/ws") || url.includes("/api/login") || url.includes("/api/auth") || url.includes("/api/onboarding")) {
      await route.continue();
      return;
    }
    const u = new URL(url);
    const path = u.pathname;
    const method = req.method();

    // Unit file GET — used for both initial load and refetch on review open
    if (path === "/api/units/system/web.container" && method === "GET") {
      getCount++;
      const content = getCount === 1 ? opts.initialContent : (opts.refetchContent ?? opts.initialContent);
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({
          unit: { scope: "system", name: "web.container", kind: "container", active: "active", sub: "running", load: "loaded", service: "web.service", path: "/etc/containers/systemd/web.container", readOnly: false },
          content,
        }),
      });
      return;
    }
    // PUT save
    if (path === "/api/units/system/web.container" && method === "PUT") {
      const bodyText = req.postData() || "{}";
      let body: any = {};
      try { body = JSON.parse(bodyText); } catch {}
      const cap = { method, url, body };
      captured.push(cap);
      opts.onPut?.(cap);
      const r = opts.putResponse ?? { status: 200, body: { unit: data.units.units[0], validation: { valid: true, available: true, output: "ok" }, warnings: [], created: false } };
      await route.fulfill({ status: r.status, contentType: "application/json", body: JSON.stringify(r.body) });
      return;
    }
    // Generic mocks
    let body: any = {};
    if (path === "/api/host") body = data.host;
    else if (path === "/api/units") body = data.units;
    else if (path === "/api/stats") body = { stats: {} };
    else if (path === "/api/nodes") body = { nodes: data.nodes.nodes, license: data.nodes.license };
    else if (path === "/api/groups") body = { groups: [] };
    else if (path === "/api/resources") body = { resources: [] };
    else if (path === "/api/gpus") body = { devices: [] };
    else if (path === "/api/policies") body = { findings: [] };
    else if (path === "/api/license") body = { license: data.nodes.license };
    else if (path === "/api/audit") body = { events: [] };
    else if (path === "/api/settings") body = { groups: [] };
    else if (path === "/api/users") body = { users: [] };
    else if (path === "/api/validate") body = { validation: { valid: true, available: true, output: "ok" }, hints: [] };
    else body = {};
    await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(body) });
  });
  return captured;
}

async function assertNoOverflow(page: any) {
  const ok = await page.evaluate(() => {
    const el = document.scrollingElement as HTMLElement;
    return el.scrollWidth <= window.innerWidth;
  });
  expect(ok).toBeTruthy();
}

test.describe("editor save review gate", () => {
  test("desktop happy path — diff visible, confirm sends baseContent and restart", async ({ page }, testInfo) => {
    await page.setViewportSize({ width: 1280, height: 800 });
    const contentA = "[Container]\nImage=docker.io/library/nginx:1.25\n";
    const contentC = "[Container]\nImage=docker.io/library/nginx:1.26\n";
    let captured: Capture | null = null;
    await setupEditorRoutes(page, {
      initialContent: contentA,
      onPut: (c) => { captured = c; },
    });
    await login(page);
    await page.goto("/#/unit/system/web.container?tab=editor");
    await expect(page.getByText("Unit file")).toBeVisible({ timeout: 8000 });
    await expect(page.locator(".code-editor")).toBeVisible({ timeout: 8000 });
    await expect(page.locator(".review-box")).toBeHidden({ timeout: 3000 });
    // Edit content to C via CodeMirror
    const editor = page.locator(".cm-content").first();
    await expect(editor).toBeVisible({ timeout: 8000 });
    await editor.click();
    await page.keyboard.press("Control+A");
    await page.keyboard.type(contentC);
    await page.waitForTimeout(400);
    await page.getByRole("button", { name: /Save \+ reload/ }).click();
    // Review dialog should appear after refetch
    await expect(page.locator(".review-box")).toBeVisible({ timeout: 5000 });
    await expect(page.locator(".review-box")).toContainText("Review changes");
    // Diff should show - old and + new
    const diffText = await page.locator(".review-box .diff").textContent();
    expect(diffText).toContain("1.25");
    expect(diffText).toContain("1.26");
    // Restart checkbox now lives inside review
    const restartCheck = page.locator(".review-box input[type=checkbox]");
    await expect(restartCheck).toBeVisible();
    await restartCheck.check();
    await expect(page.locator(".review-box")).toContainText("daemon-reload");
    await page.locator(".review-box").getByRole("button", { name: /Confirm save/ }).click();
    // PUT should have been issued
    await page.waitForTimeout(500);
    expect(captured).not.toBeNull();
    expect((captured as any).body.content).toBe(contentC);
    expect((captured as any).body.baseContent).toBe(contentA);
    expect((captured as any).body.restart).toBe(true);

    // Screenshot for artifact (desktop)
    await page.screenshot({ path: testInfo.outputPath("rookery-review-desktop.png"), fullPage: true });
    await assertNoOverflow(page);
  });

  test("concurrent edit — refetch rebases diff before PUT", async ({ page }) => {
    await page.setViewportSize({ width: 1280, height: 800 });
    const contentA = "[Container]\nImage=docker.io/library/nginx:1.25\n";
    const contentB = "[Container]\nImage=docker.io/library/nginx:1.25-modified\n";
    const contentC = "[Container]\nImage=docker.io/library/nginx:1.26\n";
    let captured: Capture | null = null;
    let getCount = 0;
    const data = fixtures();
    await page.route("**/api/**", async (route: any) => {
      const url = route.request().url();
      if (url.includes("/api/ws") || url.includes("/api/login") || url.includes("/api/auth") || url.includes("/api/onboarding")) {
        await route.continue(); return;
      }
      const u = new URL(url);
      const path = u.pathname;
      const method = route.request().method();
      if (path === "/api/units/system/web.container" && method === "GET") {
        getCount++;
        const content = getCount === 1 ? contentA : contentB;
        await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ unit: { scope: "system", name: "web.container", kind: "container", active: "active", sub: "running", load: "loaded", service: "web.service", path: "/etc/containers/systemd/web.container", readOnly: false }, content }) });
        return;
      }
      if (path === "/api/units/system/web.container" && method === "PUT") {
        const body = JSON.parse(route.request().postData() || "{}");
        captured = { method, url, body } as any;
        await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ unit: data.units.units[0], validation: { valid: true }, warnings: [] }) });
        return;
      }
      let body: any = {};
      if (path === "/api/host") body = data.host;
      else if (path === "/api/units") body = data.units;
      else if (path === "/api/stats") body = { stats: {} };
      else if (path === "/api/nodes") body = { nodes: data.nodes.nodes, license: data.nodes.license };
      else if (path === "/api/groups") body = { groups: [] };
      else if (path === "/api/resources") body = { resources: [] };
      else if (path === "/api/gpus") body = { devices: [] };
      else if (path === "/api/policies") body = { findings: [] };
      else if (path === "/api/license") body = { license: data.nodes.license };
      else if (path === "/api/audit") body = { events: [] };
      else body = {};
      await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(body) });
    });
    await login(page);
    await page.goto("/#/unit/system/web.container?tab=editor");
    await expect(page.getByText("Unit file")).toBeVisible({ timeout: 8000 });
    await expect(page.locator(".code-editor")).toBeVisible({ timeout: 8000 });
    const editor2 = page.locator(".cm-content").first();
    await expect(editor2).toBeVisible({ timeout: 8000 });
    await editor2.click();
    await page.keyboard.press("Control+A");
    await page.keyboard.type(contentC);
    await page.waitForTimeout(400);
    await page.getByRole("button", { name: /Save \+ reload/ }).click();
    await expect(page.locator(".review-box")).toBeVisible({ timeout: 5000 });
    // Banner should indicate changed on disk
    await expect(page.locator(".review-box")).toContainText("Changed on disk");
    const diffText = await page.locator(".review-box .diff").textContent();
    // Diff should be B -> C, not A -> C, so should contain the modified B content marker
    expect(diffText).toContain("1.25-modified");
    expect(diffText).toContain("1.26");
    await page.locator(".review-box").getByRole("button", { name: /Confirm save/ }).click();
    await page.waitForTimeout(500);
    expect(captured).not.toBeNull();
    expect((captured as any).body.baseContent).toBe(contentB);
    expect((captured as any).body.content).toBe(contentC);
  });

  test("PUT 422 shows validation error, buffer preserved", async ({ page }) => {
    await page.setViewportSize({ width: 1280, height: 800 });
    const contentA = "[Container]\nImage=docker.io/library/nginx:1.25\n";
    const badContent = "[Container]\nBadKey=foo\n";
    await setupEditorRoutes(page, {
      initialContent: contentA,
      putResponse: { status: 422, body: { validation: { valid: false, available: true, output: "bad key: BadKey" } } },
    });
    await login(page);
    await page.goto("/#/unit/system/web.container?tab=editor");
    await expect(page.getByText("Unit file")).toBeVisible({ timeout: 8000 });
    await expect(page.locator(".code-editor")).toBeVisible({ timeout: 8000 });
    const edBad = page.locator(".cm-content").first();
    await expect(edBad).toBeVisible({ timeout: 8000 });
    await edBad.click();
    await page.keyboard.press("Control+A");
    await page.keyboard.type(badContent);
    await page.waitForTimeout(400);
    await page.getByRole("button", { name: /Save \+ reload/ }).click();
    await expect(page.locator(".review-box")).toBeVisible({ timeout: 5000 });
    await page.locator(".review-box").getByRole("button", { name: /Confirm save/ }).click();
    await expect(page.locator("text=rejected by validator")).toBeVisible({ timeout: 3000 });
    // Buffer preserved: editor still shows bad content
    const visible = await page.locator(".cm-content").textContent().catch(() => null);
    if (visible) expect(visible).toContain("BadKey");
  });

  test("PUT 409 shows conflict banner with reload action", async ({ page }) => {
    await page.setViewportSize({ width: 1280, height: 800 });
    const contentA = "[Container]\nImage=docker.io/library/nginx:1.25\n";
    const contentC = "[Container]\nImage=docker.io/library/nginx:1.26\n";
    await setupEditorRoutes(page, {
      initialContent: contentA,
      putResponse: { status: 409, body: { error: "web.container changed on disk since this editor loaded it — reload the unit, then re-apply your edit" } },
    });
    await login(page);
    await page.goto("/#/unit/system/web.container?tab=editor");
    await expect(page.getByText("Unit file")).toBeVisible({ timeout: 8000 });
    await expect(page.locator(".code-editor")).toBeVisible({ timeout: 8000 });
    const ed409 = page.locator(".cm-content").first();
    await expect(ed409).toBeVisible({ timeout: 8000 });
    await ed409.click();
    await page.keyboard.press("Control+A");
    await page.keyboard.type(contentC);
    await page.waitForTimeout(400);
    await page.getByRole("button", { name: /Save \+ reload/ }).click();
    await expect(page.locator(".review-box")).toBeVisible({ timeout: 5000 });
    await page.locator(".review-box").getByRole("button", { name: /Confirm save/ }).click();
    await expect(page.locator("text=Conflict:")).toBeVisible({ timeout: 3000 });
    await expect(page.locator("text=Reload from disk")).toBeVisible();
  });

  test("mobile 390 review dialog readable, no overflow", async ({ page }, testInfo) => {
    await page.setViewportSize({ width: 390, height: 844 });
    const contentA = "[Container]\nImage=docker.io/library/nginx:1.25\n";
    const contentC = "[Container]\nImage=docker.io/library/nginx:1.26\n";
    await setupEditorRoutes(page, { initialContent: contentA });
    await login(page);
    await page.goto("/#/unit/system/web.container?tab=editor");
    await expect(page.getByText("Unit file")).toBeVisible({ timeout: 8000 });
    await expect(page.locator(".code-editor")).toBeVisible({ timeout: 8000 });
    const edMob = page.locator(".cm-content").first();
    await expect(edMob).toBeVisible({ timeout: 8000 });
    await edMob.click();
    await page.keyboard.press("Control+A");
    await page.keyboard.type(contentC);
    await page.waitForTimeout(400);
    await page.getByRole("button", { name: /Save \+ reload/ }).click();
    await expect(page.locator(".review-box")).toBeVisible({ timeout: 5000 });
    await expect(page.locator(".review-box .diff")).toBeVisible();
    await assertNoOverflow(page);
    await page.screenshot({ path: testInfo.outputPath("rookery-review-mobile.png"), fullPage: true });
  });
});
