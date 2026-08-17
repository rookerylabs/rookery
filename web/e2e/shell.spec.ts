import { test, expect } from "@playwright/test";
import { assertNoOverflow, emptyUnits, login, populatedUnits, setupRoutes } from "./helpers";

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
