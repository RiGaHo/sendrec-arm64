import { afterEach, expect, it, vi } from "vitest";
import { MockXHR } from "../test-utils/mockXHR";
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
  class TestXHR extends MockXHR {
    protected transmit(blob: Blob) {
      sizes.push(blob.size);
      if (sizes.length === 2) this.status = 403;
      super.transmit(blob);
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

it.each(["load", "error", "abort"] as const)("ends a %s transfer before a later cancellation can reach the XHR again", async (event) => {
  const controller = new AbortController();
  const reason = new Error("user canceled");
  let xhr!: PendingXHR;
  class PendingXHR extends MockXHR {
    constructor() {
      super();
      xhr = this;
    }
    protected transmit() {}
    complete(event: "load" | "error") {
      this.finish(event);
    }
  }
  vi.stubGlobal("XMLHttpRequest", PendingXHR);
  const transfer = uploadVideoObject(
    { id: "v", shareToken: "share", uploadUrl: "https://storage.example.test/put" },
    "main", new Blob(["video"]), "video/webm", vi.fn(), controller.signal, vi.fn(),
  );
  const steps: string[] = [];
  const handler = xhr[`on${event}`];
  const loadend = xhr.onloadend;
  xhr[`on${event}`] = () => { steps.push(event); handler?.(); };
  xhr.onloadend = () => { steps.push("loadend"); loadend?.(); };

  if (event === "abort") {
    controller.abort(reason);
    await expect(transfer).rejects.toBe(reason);
    xhr.complete("load");
  } else {
    xhr.complete(event);
    if (event === "error") await expect(transfer).rejects.toThrow("Upload failed");
    else await expect(transfer).resolves.toBeUndefined();
    controller.abort(reason);
  }

  expect(steps).toEqual([event, "loadend"]);
  expect(xhr.abort).toHaveBeenCalledTimes(event === "abort" ? 1 : 0);
});
