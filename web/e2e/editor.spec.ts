import { test, expect } from "@playwright/test";
import { assertNoOverflow, login, populatedUnits, setupRoutes } from "./helpers";

const webContainerContent = `[Unit]
Description=web

[Container]
Image=nginx:latest
PublishPort=8080:80

[Service]
Restart=always

[Install]
WantedBy=default.target
`;

const webContainerUnit = {
  scope: "system",
  name: "web.container",
  kind: "container",
  active: "active",
  sub: "running",
  load: "loaded",
  image: "nginx:latest",
  description: "web",
  service: "web.service",
  path: "/etc/containers/systemd/web.container",
  unitFile: "enabled",
  scopeKind: "rootful",
};

test.describe("editor", () => {
  test("desktop 1280 open edit save happy path", async ({ page }) => {
    await page.setViewportSize({ width: 1280, height: 800 });
    let putCalled = false;
    let putBody: any = null;
    await setupRoutes(page, { units: populatedUnits }, {
      "GET /api/units/system/web.container": async (route: any) => {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({ unit: webContainerUnit, content: webContainerContent }),
        });
      },
      "PUT /api/units/system/web.container": async (route: any) => {
        putCalled = true;
        try {
          const raw = route.request().postData();
          putBody = raw ? JSON.parse(raw) : {};
        } catch { putBody = {}; }
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({
            unit: webContainerUnit,
            validation: { available: true, valid: true, output: "ok", stage: "generator" },
            created: false,
            warnings: [],
            hints: [],
          }),
        });
      },
      "POST /api/validate": async (route: any) => {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({ validation: { available: true, valid: true, output: "ok", stage: "generator" }, hints: [] }),
        });
      },
    });
    await login(page);
    await page.goto("/");
    await page.locator('a[href*="web.container"]').first().click();
    await expect(page.getByRole("heading", { name: "web.container" })).toBeVisible({ timeout: 8000 });
    await page.getByRole("button", { name: /editor/i }).click();

    const editor = page.locator(".cm-content").first();
    await expect(editor).toBeVisible({ timeout: 8000 });
    await expect(editor).toContainText("Image=nginx:latest");

    await assertNoOverflow(page);

    await editor.click();
    await page.keyboard.press("Control+End");
    await page.keyboard.press("End");
    await page.keyboard.type("\nPublishPort=9090:80");

    // Save button should be enabled
    const saveBtn = page.getByRole("button", { name: /Save \+ reload/i }).first();
    await expect(saveBtn).toBeEnabled();

    // No syntax errors
    await expect(page.getByTestId("syntax-errors")).toBeHidden();

    // Click Save+reload to open review box
    await saveBtn.click();
    const review = page.locator(".review-box");
    await expect(review).toBeVisible();
    await expect(review).toContainText("PublishPort=9090:80");

    // Confirm
    const confirm = review.getByRole("button", { name: /Confirm save/i });
    await confirm.click();

    // PUT should have been called with updated content
    await expect.poll(() => putCalled).toBe(true);
    expect(putBody?.content).toContain("PublishPort=9090:80");

    // Toast confirms saved + daemon-reload
    await expect(page.locator(".toast")).toContainText("saved web.container", { timeout: 5000 });
  });

  test("client-side save blocked on invalid syntax", async ({ page }) => {
    await page.setViewportSize({ width: 1280, height: 800 });
    let putCount = 0;
    await setupRoutes(page, { units: populatedUnits }, {
      "GET /api/units/system/web.container": async (route: any) => {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({ unit: webContainerUnit, content: webContainerContent }),
        });
      },
      "PUT /api/units/system/web.container": async (route: any) => {
        putCount++;
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({ unit: webContainerUnit, validation: { available: true, valid: true, output: "ok", stage: "generator" } }),
        });
      },
    });
    await login(page);
    await page.goto("/");
    await page.locator('a[href*="web.container"]').first().click();
    await expect(page.getByRole("heading", { name: "web.container" })).toBeVisible({ timeout: 8000 });
    await page.getByRole("button", { name: /editor/i }).click();
    const editor = page.locator(".cm-content").first();
    await expect(editor).toBeVisible({ timeout: 8000 });

    await editor.click();
    await page.keyboard.press("Control+End");
    await page.keyboard.press("End");
    await page.keyboard.type("\nbroken no equals");

    const saveBtn = page.getByRole("button", { name: /Save \+ reload/i }).first();
    await expect(saveBtn).toBeDisabled();
    // Check title / aria-disabled
    await expect(saveBtn).toHaveAttribute("title", /Fix syntax errors/);

    const syntax = page.getByTestId("syntax-errors");
    await expect(syntax).toBeVisible();
    await expect(syntax).toContainText(/line \d+:.*expected key=value/i);

    await assertNoOverflow(page);

    // Ensure no PUT fired
    await page.waitForTimeout(500);
    expect(putCount).toBe(0);

    // Fix the line: delete broken line
    await page.keyboard.press("Control+End");
    // Select last line and delete: press Shift+Home? Simpler: press Backspace many times
    for (let i = 0; i < "broken no equals".length + 1; i++) await page.keyboard.press("Backspace");

    // Now syntax errors should disappear and save re-enabled (still dirty? we removed the broken line, but we are back to original? Actually we added a newline+borken then removed it, so content should be original again -> not dirty -> disabled for different reason)
    // To keep dirty, type a valid line after fixing
    await page.keyboard.type("PublishPort=9090:80");
    await expect(syntax).toBeHidden();
    await expect(saveBtn).toBeEnabled();
  });

  test("server-side validation surfaced on 422", async ({ page }) => {
    await page.setViewportSize({ width: 1280, height: 800 });
    await setupRoutes(page, { units: populatedUnits }, {
      "GET /api/units/system/web.container": async (route: any) => {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({ unit: webContainerUnit, content: webContainerContent }),
        });
      },
      "PUT /api/units/system/web.container": async (route: any) => {
        await route.fulfill({
          status: 422,
          contentType: "application/json",
          body: JSON.stringify({ validation: { available: true, valid: false, output: "bad key: unknown directive", stage: "generator" } }),
        });
      },
      "POST /api/validate": async (route: any) => {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({ validation: { available: true, valid: false, output: "bad key: unknown directive", stage: "generator" }, hints: [] }),
        });
      },
    });
    await login(page);
    await page.goto("/");
    await page.locator('a[href*="web.container"]').first().click();
    await expect(page.getByRole("heading", { name: "web.container" })).toBeVisible({ timeout: 8000 });
    await page.getByRole("button", { name: /editor/i }).click();
    const editor = page.locator(".cm-content").first();
    await expect(editor).toBeVisible({ timeout: 8000 });

    await editor.click();
    await page.keyboard.press("Control+End");
    await page.keyboard.press("End");
    await page.keyboard.type("\nPublishPort=9090:80");

    const saveBtn = page.getByRole("button", { name: /Save \+ reload/i }).first();
    await expect(saveBtn).toBeEnabled();
    await saveBtn.click();
    const review = page.locator(".review-box");
    await expect(review).toBeVisible();
    await review.getByRole("button", { name: /Confirm save/i }).click();

    // Validation block should show diagnostic
    const validation = page.locator(".validation .output.err");
    await expect(validation).toBeVisible({ timeout: 5000 });
    await expect(validation).toContainText(/invalid.*generator/i);
    await expect(validation).toContainText("bad key");

    // No saved toast
    const toast = page.locator(".toast");
    // Wait a moment, toast should not contain saved
    await page.waitForTimeout(500);
    const toastText = await toast.allTextContents();
    expect(toastText.join(" ")).not.toContain("saved web.container");

    // Also test Validate button mirrors same shape
    const validateBtn = page.getByRole("button", { name: /Validate/i }).first();
    await validateBtn.click();
    await expect(validation).toContainText("bad key");
  });

  test("mobile 390 open edit save abbreviated with overflow check", async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    let putCalled = false;
    await setupRoutes(page, { units: populatedUnits }, {
      "GET /api/units/system/web.container": async (route: any) => {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({ unit: webContainerUnit, content: webContainerContent }),
        });
      },
      "PUT /api/units/system/web.container": async (route: any) => {
        putCalled = true;
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({ unit: webContainerUnit, validation: { available: true, valid: true, output: "ok", stage: "generator" } }),
        });
      },
    });
    await login(page);
    await page.goto("/");
    await page.locator('a[href*="web.container"]').first().click();
    await expect(page.getByRole("heading", { name: "web.container" })).toBeVisible({ timeout: 8000 });
    await page.getByRole("button", { name: /editor/i }).click();
    const editor = page.locator(".cm-content").first();
    await expect(editor).toBeVisible({ timeout: 8000 });
    await assertNoOverflow(page);

    await editor.click();
    await page.keyboard.press("Control+End");
    await page.keyboard.press("End");
    await page.keyboard.type("\nPublishPort=9090:80");
    await assertNoOverflow(page);

    // Trigger syntax error to test overflow after error list
    await page.keyboard.type("\nbroken no equals");
    const syntax = page.getByTestId("syntax-errors");
    await expect(syntax).toBeVisible();
    await assertNoOverflow(page);

    // Fix and save
    for (let i = 0; i < "broken no equals".length + 1; i++) await page.keyboard.press("Backspace");
    await expect(syntax).toBeHidden();

    const saveBtn = page.getByRole("button", { name: /Save \+ reload/i }).first();
    await expect(saveBtn).toBeEnabled();
    await saveBtn.click();
    const review = page.locator(".review-box");
    await expect(review).toBeVisible();
    await review.getByRole("button", { name: /Confirm save/i }).click();
    await expect.poll(() => putCalled).toBe(true);
    await expect(page.locator(".toast")).toContainText("saved web.container", { timeout: 5000 });
    await assertNoOverflow(page);
  });
});
