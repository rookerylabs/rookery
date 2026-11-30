import { afterEach, describe, expect, it, vi } from "vitest";
import { request } from "./api";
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
});
