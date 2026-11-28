import { createHash } from "node:crypto";
import { expect, test } from "@playwright/test";
import { getAccessToken, loginAsSecondUser, loginViaAPI } from "../helpers/auth";
import { query, queryRows } from "../helpers/db";

const PART_SIZE = 64 * 1024 * 1024;
const TOTAL_SIZE = 104 * 1024 * 1024 + 17;

test("Garage accepts browser multipart uploads with CORS and preserves the bytes", async ({ page, context }) => {
  await loginViaAPI(page);
  const headers = { Authorization: `Bearer ${getAccessToken(page)}` };
  await page.goto("/login");

  const created = await page.request.post("/api/videos/upload", {
    headers,
    data: { title: "Garage multipart verification", contentType: "video/mp4", fileSize: TOTAL_SIZE, multipart: true },
  });
  expect(created.status()).toBe(201);
  const plan = await created.json();
  expect(plan.partSize).toBe(PART_SIZE);
  expect(plan.uploadUrl).toBeFalsy();
  const videoAPI = `/api/videos/${plan.id}`;
  const path = `${videoAPI}/multipart/main`;

  try {
    expect((await page.request.post(`${path}/part`, { data: { number: 1 } })).status()).toBe(401);
    const outsider = await context.newPage();
    try {
      await loginAsSecondUser(outsider);
      expect((await outsider.request.post(`${path}/part`, {
        headers: { Authorization: `Bearer ${getAccessToken(outsider)}` },
        data: { number: 1 },
      })).status()).toBe(404);
    } finally {
      await outsider.close();
    }

    expect((await page.request.post(`${path}/part`, { headers, data: { number: 3 } })).status()).toBe(400);
    // An upload with no session ID returns 409 after decoding the whole
    // manifest. The legacy 64 KiB limit would reject this request first.
    const maximumManifest = { etags: Array.from({length: 10_000}, (_, index) => `"test-etag-${index}"`) };
    expect(Buffer.byteLength(JSON.stringify(maximumManifest))).toBeGreaterThan(64 * 1024);
    expect((await page.request.post(`${path}/complete`, { headers, data: maximumManifest })).status()).toBe(409);
    expect((await page.request.post(`${path}/part`, {
      headers, data: { number: 1, ...maximumManifest },
    })).status()).toBe(413);
    expect((await page.request.patch(videoAPI, { headers, data: { status: "ready" } })).status()).toBe(400);

    const etags: string[] = [];
    const expectedHash = createHash("sha256");
    for (const [index, size] of [PART_SIZE, TOTAL_SIZE - PART_SIZE].entries()) {
      const number = index + 1;
      const sign = await page.request.post(`${path}/part`, { headers, data: { number } });
      expect(sign.status()).toBe(200);
      const { uploadUrl } = await sign.json();
      expect(new URL(uploadUrl).hostname).toBe("localhost");
      expect(size).toBeLessThan(100_000_000);

      const result = await page.evaluate(async ({ uploadUrl, size, number }) => {
        const bytes = new Uint8Array(size).fill(number * 41);
        const response = await fetch(uploadUrl, { method: "PUT", body: new Blob([bytes]), credentials: "omit" });
        return { status: response.status, etag: response.headers.get("ETag") };
      }, { uploadUrl, size, number });
      expect(result.status).toBe(200);
      expect(result.etag).toBeTruthy();
      etags.push(result.etag!);
      expectedHash.update(Buffer.alloc(size, number * 41));

      if (number === 1) {
        expect((await page.request.post(`${path}/complete`, { headers, data: { etags } })).status()).toBe(400);
      }
    }

    expect((await page.request.post(`${path}/complete`, {
      headers, data: { etags: ["opaque-invalid-etag", etags[1]] },
    })).status()).toBe(400);

    for (let attempt = 0; attempt < 2; attempt++) {
      expect((await page.request.post(`${path}/complete`, { headers, data: { etags } })).status()).toBe(204);
    }

    const objects = await queryRows<{ state: string }>(
      "SELECT state FROM video_upload_objects WHERE video_id = $1 AND role = 'main'", [plan.id],
    );
    expect(objects).toEqual([{ state: "complete" }]);
    const finalized = await Promise.all([1, 2].map(() =>
      page.request.patch(videoAPI, { headers, data: { status: "ready" } }),
    ));
    expect(finalized.map((response) => response.status())).toEqual([204, 204]);

    const download = await page.request.get(`${videoAPI}/download`, { headers });
    expect(download.status()).toBe(200);
    const { downloadUrl } = await download.json();
    const object = await fetch(downloadUrl);
    expect(object.ok).toBe(true);
    expect(object.headers.get("content-type")).toBe("video/mp4");
    expect(object.headers.get("content-length")).toBe(String(TOTAL_SIZE));
    const hash = createHash("sha256");
    const reader = object.body!.getReader();
    for (;;) {
      const { done, value } = await reader.read();
      if (done) break;
      hash.update(value);
    }
    expect(hash.digest("hex")).toBe(expectedHash.digest("hex"));
  } finally {
    await page.request.delete(videoAPI, { headers });
  }
});

test("an unfinished multipart webcam blocks finalization and is purged on cancellation", async ({ page }) => {
  await loginViaAPI(page);
  const headers = { Authorization: `Bearer ${getAccessToken(page)}` };
  await page.goto("/login");

  const created = await page.request.post("/api/videos", {
    headers,
    data: {
      title: "Mixed upload plan",
      fileSize: 4,
      contentType: "video/webm",
      webcamFileSize: PART_SIZE + 1,
      webcamContentType: "video/webm",
      duration: 2,
      multipart: true,
    },
  });
  expect(created.status()).toBe(201);
  const plan = await created.json();
  expect(plan.uploadUrl).toBeTruthy();
  expect(plan.partSize).toBeUndefined();
  expect(plan.webcamPartSize).toBe(PART_SIZE);

  const videoAPI = `/api/videos/${plan.id}`;
  const abortPath = `${videoAPI}/upload`;
  try {
    const main = await page.evaluate(async (url) => {
      const result = await fetch(url, {
        method: "PUT", headers: { "Content-Type": "video/webm" }, body: "main", credentials: "omit",
      });
      return result.status;
    }, plan.uploadUrl as string);
    expect(main).toBe(200);
    const signed = await page.request.post(`${videoAPI}/multipart/webcam/part`, { headers, data: { number: 2 } });
    expect(signed.status()).toBe(200);
    const abandoned = (await signed.json()).uploadUrl as string;

    // Reproduce the durable state left when Garage creates the session but
    // the app stops before committing its upload ID.
    await query(
      "UPDATE video_upload_objects SET upload_id = NULL, state = 'pending' WHERE video_id = $1 AND role = 'webcam'",
      [plan.id],
    );
    const recovered = await page.request.post(`${videoAPI}/multipart/webcam/part`, {
      headers, data: { number: 2 },
    });
    expect(recovered.status()).toBe(200);
    const { uploadUrl } = await recovered.json();
    expect(new URL(uploadUrl).searchParams.get("uploadId")).not.toBe(new URL(abandoned).searchParams.get("uploadId"));
    expect((await fetch(abandoned, { method: "PUT", body: "x" })).status).toBe(404);

    const webcamTail = await page.evaluate(async (url) => {
      const result = await fetch(url, { method: "PUT", body: new Blob(["x"]), credentials: "omit" });
      return { status: result.status, etag: result.headers.get("ETag") };
    }, uploadUrl as string);
    expect(webcamTail.status).toBe(200);
    expect(webcamTail.etag).toBeTruthy();

    expect((await page.request.patch(videoAPI, { headers, data: { status: "ready" } })).status()).toBe(400);
    expect((await page.request.delete(abortPath, { headers })).status()).toBe(204);
    expect((await page.request.delete(abortPath, { headers })).status()).toBe(204);
    await expect.poll(async () => {
      const videos = await queryRows<{ purged: boolean }>(
        "SELECT file_purged_at IS NOT NULL AS purged FROM videos WHERE id = $1", [plan.id],
      );
      return videos[0]?.purged;
    }).toBe(true);

    // The presigned URL still has time left, so a rejected PUT verifies that
    // Garage discarded its upload ID.
    const afterAbort = await fetch(uploadUrl, { method: "PUT", body: "x" });
    expect(afterAbort.status).toBe(404);
  } finally {
    await page.request.delete(abortPath, { headers });
  }
});
