import { afterEach, expect, it, vi } from "vitest";
import { apiFetch } from "./client";
import { uploadVideoObject } from "./videoUpload";

vi.mock("./client", () => ({ apiFetch: vi.fn() }));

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
  vi.mocked(apiFetch).mockResolvedValue({ uploadUrl: "https://storage.example.test/put" });
  const retry = vi.fn().mockResolvedValue(true);
  await uploadVideoObject(
    { id: "v", shareToken: "share", webcamPartSize: 4 }, "webcam",
    new Blob(["abcdefghi"]), "video/webm", (value) => progress.push(value),
    new AbortController().signal, retry,
  );

  expect(sizes).toEqual([4, 4, 4, 1]);
  expect(retry).toHaveBeenCalledOnce();
  expect(progress).toContain(44);
  expect(progress.at(-1)).toBe(100);
  expect(vi.mocked(apiFetch).mock.calls.map(([path, options]) => [path, JSON.parse(String(options?.body))]))
    .toEqual([
      ["/api/videos/v/multipart/webcam/part", { number: 1 }],
      ["/api/videos/v/multipart/webcam/part", { number: 2 }],
      ["/api/videos/v/multipart/webcam/part", { number: 2 }],
      ["/api/videos/v/multipart/webcam/part", { number: 3 }],
      ["/api/videos/v/multipart/webcam/complete", { etags: ['"opaque-1"', '"opaque-3"', '"opaque-4"'] }],
    ]);
});
