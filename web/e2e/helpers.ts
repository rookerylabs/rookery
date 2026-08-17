import { expect } from "@playwright/test";

export type MockOpts = {
  units: any[];
};

export function fixtures(opts: MockOpts) {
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

export const emptyUnits: any[] = [];

export const populatedUnits = [
  { scope: "system", name: "web.container", kind: "container", active: "active", sub: "running", load: "loaded", image: "nginx:latest", description: "web", service: "web.service", path: "/etc/containers/systemd/web.container", unitFile: "enabled" },
  { scope: "system", name: "stack.pod", kind: "pod", active: "active", sub: "running", load: "loaded", service: "stack-pod.service" },
  { scope: "system", name: "mynet.network", kind: "network", active: "active", sub: "active", load: "loaded" },
  { scope: "system", name: "data.volume", kind: "volume", active: "active", sub: "active", load: "loaded" },
];

export async function setupRoutes(page: any, opts: MockOpts, overrides?: Record<string, (route: any) => Promise<void> | void>) {
  const data = fixtures(opts);
  await page.route("**/api/**", async (route: any) => {
    const url = route.request().url();
    if (url.includes("/api/ws") || url.includes("/api/login") || url.includes("/api/auth") || url.includes("/api/onboarding")) {
      await route.continue();
      return;
    }
    // Allow per-test overrides by pathname
    const u = new URL(url);
    const path = u.pathname;
    const method = route.request().method();

    // Check overrides first: key is like "GET /api/units/system/web.container" or "PUT /api/units/system/web.container"
    if (overrides) {
      const key = `${method} ${path}`;
      if (overrides[key]) {
        await overrides[key](route);
        return;
      }
      // also plain path without method
      if (overrides[path]) {
        await overrides[path](route);
        return;
      }
    }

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

export async function login(page: any) {
  const resp = await page.request.post("http://127.0.0.1:7789/api/login", {
    data: { username: "admin", password: "e2e-test-pass" },
  });
  if (!resp.ok()) {
    throw new Error(`e2e login failed: ${resp.status()} ${await resp.text()}`);
  }
  const headers = await resp.headersArray();
  const setCookie = headers.find((h: any) => h.name.toLowerCase() === "set-cookie")?.value || "";
  const match = setCookie.match(/rookery_session=([^;]+)/);
  if (match) {
    await page.context().addCookies([
      { name: "rookery_session", value: match[1], domain: "127.0.0.1", path: "/" },
    ]);
  }
}

export async function assertNoOverflow(page: any) {
  const ok = await page.evaluate(() => {
    const el = document.scrollingElement as HTMLElement;
    return el.scrollWidth <= window.innerWidth;
  });
  expect(ok).toBeTruthy();
}
