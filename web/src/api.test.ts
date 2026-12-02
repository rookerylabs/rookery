import { afterEach, describe, expect, it, vi } from "vitest";
import {
  addNode,
  createToken,
  disableTOTP,
  enableTOTP,
  getMesh,
  login,
  refreshNode,
  request,
  saveMeshConfig,
  scanSSHFingerprint,
  setupTOTP,
} from "./api";
import { defaultAuth } from "./constants";

describe("api request helper", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it("sends X-Rookery-Request and JSON Content-Type on JSON mutations", async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(JSON.stringify({ ok: true }), { status: 200, headers: { "Content-Type": "application/json" } }),
    );
    vi.stubGlobal("fetch", fetchMock);

    const res = await request<{ ok: boolean }>("/api/units/system/web.container/action", {
      method: "POST",
      body: JSON.stringify({ action: "restart" }),
    });

    expect(res).toEqual({ status: 200, body: { ok: true } });
    const [, init] = fetchMock.mock.calls[0];
    const headers = init.headers as Headers;
    expect(headers.get("X-Rookery-Request")).toBe("1");
    expect(headers.get("Content-Type")).toBe("application/json");
  });

  it("preserves application/gzip Content-Type while adding X-Rookery-Request on restore uploads", async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(JSON.stringify({ changes: [] }), { status: 200, headers: { "Content-Type": "application/json" } }),
    );
    vi.stubGlobal("fetch", fetchMock);

    const blob = new Blob(["gzip-bytes"], { type: "application/gzip" });
    await request("/api/restore?dryRun=1", {
      method: "POST",
      body: blob,
      headers: { "Content-Type": "application/gzip" },
    });

    const [, init] = fetchMock.mock.calls[0];
    const headers = init.headers as Headers;
    expect(headers.get("X-Rookery-Request")).toBe("1");
    expect(headers.get("Content-Type")).toBe("application/gzip");
  });

  it("defaults to fail-closed auth state", () => {
    expect(defaultAuth.required).toBe(true);
    expect(defaultAuth.authenticated).toBe(false);
    expect(defaultAuth.readOnly).toBe(true);
  });

  it("marks auth unauthenticated on 401 responses", async () => {
    const fetchMock = vi.fn().mockResolvedValue(new Response(JSON.stringify({ error: "unauthorized" }), { status: 401 }));
    vi.stubGlobal("fetch", fetchMock);

    let state = { ...defaultAuth, authenticated: true };
    const setAuth = vi.fn((updater: any) => {
      state = typeof updater === "function" ? updater(state) : updater;
    });

    await expect(request("/api/units", {}, setAuth)).rejects.toThrow("authentication required");
    expect(state.authenticated).toBe(false);
  });

  it("passes through 422 validation payloads without throwing", async () => {
    const payload = { validation: { available: true, valid: false, output: "bad key" } };
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(JSON.stringify(payload), { status: 422, headers: { "Content-Type": "application/json" } }),
    );
    vi.stubGlobal("fetch", fetchMock);

    const res = await request<typeof payload>("/api/units/system/web.container", {
      method: "PUT",
      body: JSON.stringify({ content: "bad" }),
    });
    expect(res.status).toBe(422);
    expect(res.body).toEqual(payload);
  });

  it("surfaces totpRequired on 401 login challenge and sends totp when provided", async () => {
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({ error: "two-factor authentication code required", totpRequired: true }),
          { status: 401, headers: { "Content-Type": "application/json" } },
        ),
      )
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({ authenticated: true, username: "admin", role: "admin" }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        ),
      );
    vi.stubGlobal("fetch", fetchMock);

    const first = await login("admin", "secret");
    expect(first).toEqual({
      ok: false,
      error: "two-factor authentication code required",
      totpRequired: true,
    });
    expect(JSON.parse(fetchMock.mock.calls[0][1].body)).toEqual({ username: "admin", password: "secret" });

    const second = await login("admin", "secret", " 123456 ");
    expect(second).toEqual({ ok: true, username: "admin", role: "admin", onboarding: undefined });
    expect(JSON.parse(fetchMock.mock.calls[1][1].body)).toEqual({
      username: "admin",
      password: "secret",
      totp: "123456",
    });
  });

  it("does not clear auth session on invalid TOTP verification code 401", async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(JSON.stringify({ error: "invalid verification code" }), { status: 401 }),
    );
    vi.stubGlobal("fetch", fetchMock);

    let state = { ...defaultAuth, authenticated: true };
    const setAuth = vi.fn((updater: any) => {
      state = typeof updater === "function" ? updater(state) : updater;
    });

    await expect(enableTOTP("000000", setAuth)).rejects.toThrow("invalid verification code");
    expect(state.authenticated).toBe(true);
  });

  it("calls v0.3.0 mesh, node, TOTP, and node-scoped token endpoints cleanly", async () => {
    const fetchMock = vi.fn().mockImplementation(() =>
      Promise.resolve(new Response(JSON.stringify({ ok: true }), { status: 200 })),
    );
    vi.stubGlobal("fetch", fetchMock);

    await getMesh();
    await saveMeshConfig({ headscale: { url: "https://hs.local", apiKey: "k1" } });
    await scanSSHFingerprint("root@100.64.0.5");
    await addNode({ kind: "agent", id: "edge-1", url: "https://100.64.0.5:7666", token: "tok" });
    await refreshNode("edge-1");
    await setupTOTP();
    await disableTOTP("pw", "123456");
    await createToken("ci-edge", "viewer", undefined, ["edge-1", "nas"]);

    const calls = fetchMock.mock.calls.map(([url, init]) => [url, init?.method || "GET", init?.body ? JSON.parse(init.body) : undefined]);
    expect(calls).toEqual([
      ["/api/mesh", "GET", undefined],
      ["/api/mesh/config", "PUT", { headscale: { url: "https://hs.local", apiKey: "k1" } }],
      ["/api/nodes/ssh-fingerprint", "POST", { target: "root@100.64.0.5" }],
      ["/api/nodes", "POST", { kind: "agent", id: "edge-1", url: "https://100.64.0.5:7666", token: "tok" }],
      ["/api/nodes/edge-1/refresh", "POST", {}],
      ["/api/me/totp/setup", "POST", {}],
      ["/api/me/totp/disable", "POST", { password: "pw", code: "123456" }],
      ["/api/tokens", "POST", { name: "ci-edge", role: "viewer", nodes: ["edge-1", "nas"] }],
    ]);
  });
});
