import { afterEach, expect, it, vi } from "vitest";
import { ApiError, apiFetch } from "./client";
import { finalizeVideoUpload, uploadVideoObject } from "./videoUpload";

vi.mock("./client", async (original) => ({
  ...await original<typeof import("./client")>(),
  apiFetch: vi.fn(),
}));

afterEach(() => {
  vi.resetAllMocks();
  vi.unstubAllGlobals();
});

it("re-signs only the failed webcam part and completes with opaque ETags", async () => {
  const sizes: number[] = [];
  const progress: number[] = [];
  class TestXHR {
    upload: { onprogress?: (event: { loaded: number }) => void } = {};
    onload?: () => void;
    onloadend?: () => void;
    status = 200;
    open() {}
    send(blob: Blob) {
      sizes.push(blob.size);
      this.upload.onprogress?.({ loaded: blob.size });
      if (sizes.length === 2) this.status = 403;
      this.onload?.();
      this.onloadend?.();
    }
    getResponseHeader() {
      return `"opaque-${sizes.length}"`;
    }
  }
  vi.stubGlobal("XMLHttpRequest", TestXHR);
  let completeAttempts = 0;
  vi.mocked(apiFetch).mockImplementation(async (path) => {
    if (path.endsWith("/complete") && ++completeAttempts === 1) throw new ApiError(502, "response lost");
    return { uploadUrl: "https://storage.example.test/put" } as never;
  });
  const retry = vi.fn().mockResolvedValue(true);
  await uploadVideoObject(
    { id: "v", shareToken: "share", webcamPartSize: 4 }, "webcam",
    new Blob(["abcdefghi"]), "video/webm", (value) => progress.push(value),
    new AbortController().signal, retry,
  );

  expect(sizes).toEqual([4, 4, 4, 1]);
  expect(retry).toHaveBeenCalledTimes(2);
  expect(retry).toHaveBeenLastCalledWith(expect.any(Error), "finalization");
  expect(progress).toContain(44);
  expect(progress.at(-1)).toBe(100);
  expect(vi.mocked(apiFetch).mock.calls.map(([path, options]) => [path, JSON.parse(String(options?.body))]))
    .toEqual([
      ["/api/videos/v/multipart/webcam/part", { number: 1 }],
      ["/api/videos/v/multipart/webcam/part", { number: 2 }],
      ["/api/videos/v/multipart/webcam/part", { number: 2 }],
      ["/api/videos/v/multipart/webcam/part", { number: 3 }],
      ["/api/videos/v/multipart/webcam/complete", { etags: ['"opaque-1"', '"opaque-3"', '"opaque-4"'] }],
      ["/api/videos/v/multipart/webcam/complete", { etags: ['"opaque-1"', '"opaque-3"', '"opaque-4"'] }],
    ]);
});

it("retries a lost status PATCH without issuing a delete and stops on a permanent error", async () => {
  const signal = new AbortController().signal;
  const retry = vi.fn().mockResolvedValue(true);
  const request = vi.mocked(apiFetch);
  request.mockRejectedValueOnce(new TypeError("connection lost"))
    .mockResolvedValueOnce(undefined)
    .mockRejectedValueOnce(new ApiError(400, "invalid object"));

  await finalizeVideoUpload("v", signal, retry);
  await expect(finalizeVideoUpload("v", signal, retry)).rejects.toThrow("invalid object");
  expect(retry).toHaveBeenCalledOnce();
  expect(request.mock.calls.map(([path, options]) => [path, options?.method])).toEqual([
    ["/api/videos/v", "PATCH"], ["/api/videos/v", "PATCH"], ["/api/videos/v", "PATCH"],
  ]);
});
