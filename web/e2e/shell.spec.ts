import { test, expect } from "@playwright/test";

type MockOpts = {
  units: any[];
};

function fixtures(opts: MockOpts) {
  return {
    host: {
      metrics: { hostname: "test-host", kernel: "6.8", cpuPct: 12, load1: 0.5, cores: 4, memTotalKb: 8000000, memAvailKb: 4000000 },
      podman: { version: "5.0" },
      selinuxEnforcing: false,
      generatorAvailable: true,
      scopes: ["system"],
    },
    stats: { stats: [] },
    nodes: { nodes: [{ id: "local", local: true, displayName: "local", running: 1, units: 1 }], license: { edition: "free", managedNodes: 1, nodesRemaining: 2 } },
    units: { units: opts.units, scopeErrors: {} },
    resources: { resources: [] },
    gpus: { devices: [] },
    groups: { groups: [] },
  };
}

const emptyUnits: any[] = [];

const populatedUnits = [
  { scope: "system", name: "web.container", kind: "container", active: "active", sub: "running", load: "loaded", image: "nginx:latest", description: "web" },
  { scope: "system", name: "stack.pod", kind: "pod", active: "active", sub: "running", load: "loaded" },
  { scope: "system", name: "mynet.network", kind: "network", active: "active", sub: "active", load: "loaded" },
  { scope: "system", name: "data.volume", kind: "volume", active: "active", sub: "active", load: "loaded" },
];

async function setupRoutes(page: any, opts: MockOpts) {
  const data = fixtures(opts);
  await page.route("**/api/**", async (route: any) => {
    const url = route.request().url();
    if (url.includes("/api/ws") || url.includes("/api/login") || url.includes("/api/auth") || url.includes("/api/onboarding")) {
      await route.continue();
      return;
    }
    const u = new URL(url);
    const path = u.pathname;
    let body: any = null;
    if (path === "/api/host") body = data.host;
    else if (path === "/api/units") body = data.units;
    else if (path === "/api/stats") body = data.stats;
    else if (path === "/api/nodes") body = { nodes: data.nodes.nodes, license: data.nodes.license };
    else if (path === "/api/groups") body = data.groups;
    else if (path === "/api/resources") body = data.resources;
    else if (path === "/api/gpus") body = data.gpus;
    else if (path === "/api/policies") body = { findings: [] };
    else if (path === "/api/license") body = { license: data.nodes.license };
    else if (path === "/api/audit") body = { events: [] };
    else if (path === "/api/settings") body = { groups: [] };
    else if (path === "/api/users") body = { users: [] };
    else {
      body = {};
    }
    await route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify(body),
    });
  });
}

async function login(page: any) {
  const resp = await page.request.post("http://127.0.0.1:7789/api/login", {
    data: { username: "admin", password: "e2e-test-pass" },
  });
  if (!resp.ok()) {
    throw new Error(`e2e login failed: ${resp.status()} ${await resp.text()}`);
  }
  // Transfer session cookie from APIRequestContext to BrowserContext for WS.
  // page.request cookies are not automatically shared to the page's cookie jar in all Playwright versions,
  // so we explicitly copy the rookery_session cookie.
  const headers = await resp.headersArray();
  const setCookie = headers.find((h: any) => h.name.toLowerCase() === "set-cookie")?.value || "";
  const match = setCookie.match(/rookery_session=([^;]+)/);
  if (match) {
    await page.context().addCookies([
      { name: "rookery_session", value: match[1], domain: "127.0.0.1", path: "/" },
    ]);
  }
}

async function assertNoOverflow(page: any) {
  const ok = await page.evaluate(() => {
    const el = document.scrollingElement as HTMLElement;
    return el.scrollWidth <= window.innerWidth;
  });
  expect(ok).toBeTruthy();
}

test.describe("shell", () => {
  test("mobile 390 empty — no overflow, bottom-nav visible, sidebar hidden, WS hello observed", async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await setupRoutes(page, { units: emptyUnits });
    await login(page);

    const wsPromise = new Promise<{ url: string; hello: any }>((resolve, reject) => {
      const timer = setTimeout(() => reject(new Error("WS hello timeout")), 12000);
      page.on("websocket", (ws: any) => {
        if (!ws.url().includes("/api/ws")) return;
        ws.on("framereceived", (payload: any) => {
          try {
            const text = typeof payload.payload === "string" ? payload.payload : payload.payload?.toString?.() || "";
            if (text.includes('"type":"hello"')) {
              const data = JSON.parse(text);
              if (data.type === "hello") {
                clearTimeout(timer);
                resolve({ url: ws.url(), hello: data });
              }
            }
          } catch {}
        });
      });
    });

    await page.goto("/");
    await expect(page.getByRole("heading", { name: "Dashboard" })).toBeVisible({ timeout: 8000 });

    await assertNoOverflow(page);

    const bottomNav = page.locator(".bottom-nav");
    await expect(bottomNav).toBeVisible();
    const sidebar = page.locator(".sidebar");
    await expect(sidebar).toBeHidden();

    await expect(page.locator("text=No Quadlet units found")).toBeVisible();

    const { url, hello } = await wsPromise;
    expect(url).toContain("/api/ws");
    expect(hello.type).toBe("hello");
    expect(hello.data.version).toBeTruthy();
  });

  test("mobile 390 populated — renders unit rows, no overflow, WS hello", async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await setupRoutes(page, { units: populatedUnits });
    await login(page);

    const wsPromise = new Promise<{ url: string; hello: any }>((resolve, reject) => {
      const timer = setTimeout(() => reject(new Error("WS hello timeout")), 12000);
      page.on("websocket", (ws: any) => {
        if (!ws.url().includes("/api/ws")) return;
        ws.on("framereceived", (payload: any) => {
          try {
            const text = typeof payload.payload === "string" ? payload.payload : payload.payload?.toString?.() || "";
            if (text.includes('"type":"hello"')) {
              const data = JSON.parse(text);
              if (data.type === "hello") {
                clearTimeout(timer);
                resolve({ url: ws.url(), hello: data });
              }
            }
          } catch {}
        });
      });
    });

    await page.goto("/");
    await page.waitForSelector(".unit-row", { timeout: 8000 });
    expect(await page.locator(".unit-row").count()).toBeGreaterThanOrEqual(1);

    await assertNoOverflow(page);
    await expect(page.locator(".bottom-nav")).toBeVisible();
    await expect(page.locator(".sidebar")).toBeHidden();

    const { url, hello } = await wsPromise;
    expect(url).toContain("/api/ws");
    expect(hello.type).toBe("hello");
  });

  test("desktop 1280 — sidebar visible, bottom-nav hidden", async ({ page }) => {
    await page.setViewportSize({ width: 1280, height: 800 });
    await setupRoutes(page, { units: populatedUnits });
    await login(page);
    await page.goto("/");
    await expect(page.locator(".sidebar")).toBeVisible({ timeout: 8000 });
    await expect(page.locator(".bottom-nav")).toBeHidden();
    await assertNoOverflow(page);
  });
});
