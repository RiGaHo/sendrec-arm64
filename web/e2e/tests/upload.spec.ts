import { test, expect } from "@playwright/test";
import { loginViaAPI } from "../helpers/auth";
import { fileURLToPath } from "url";
import { dirname, join } from "path";

const __filename = fileURLToPath(import.meta.url);
const __dirname = dirname(__filename);

test.describe("Upload", () => {
  test.beforeEach(async ({ page }) => {
    await loginViaAPI(page);
  });

  test("upload page renders", async ({ page }) => {
    await page.goto("/?tab=upload");
    await expect(
      page.getByRole("heading", { name: /new recording/i })
    ).toBeVisible();
    await expect(page.locator('[data-testid="file-input"]')).toBeAttached();
  });

  test("upload a video file and recover a lost finalization response", async ({ page }) => {
    await page.goto("/?tab=upload");

    const testVideoPath = join(__dirname, "..", "fixtures", "test-video.webm");
    const fileInput = page.locator('[data-testid="file-input"]');
    await fileInput.setInputFiles(testVideoPath);

    await expect(page.getByText(/1 file/i)).toBeVisible();

    let finalizations = 0;
    let aborts = 0;
    let puts = 0;
    page.on("request", request => {
      if (request.method() === "PUT" && new URL(request.url()).port === "3900") puts++;
      if (request.method() === "DELETE" && request.url().includes("/api/videos/")) aborts++;
    });
    await page.route(/\/api\/videos\/[^/]+$/, async route => {
      if (route.request().method() !== "PATCH" || ++finalizations !== 1) {
        await route.continue();
        return;
      }
      const response = await route.fetch();
      expect(response.status()).toBe(204);
      await route.abort("connectionreset");
    });

    await page.getByRole("button", { name: /upload \d+ video/i }).click();
    await page.getByRole("button", { name: "Retry finalization" }).click();
    expect(aborts).toBe(0);

    await expect(page.getByText(/upload complete/i)).toBeVisible({
      timeout: 60000,
    });
    expect(finalizations).toBe(2);
    expect(puts).toBe(1);
    expect(aborts).toBe(0);
  });

  test("uploaded video appears in library", async ({ page }) => {
    await page.goto("/library");
    await expect(page.locator(".video-card").first()).toBeVisible({
      timeout: 15000,
    });
  });
});
