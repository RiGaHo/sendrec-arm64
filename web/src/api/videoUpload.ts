import { ApiError, apiFetch } from "./client";

export interface VideoUploadPlan {
  id: string;
  shareToken: string;
  uploadUrl?: string;
  webcamUploadUrl?: string;
  partSize?: number;
  webcamPartSize?: number;
}

export const canceledByUser = new Error("Upload canceled");
export type UploadRetry = (error: Error, phase?: "part" | "finalization") => Promise<boolean>;

async function retryFinalization(action: () => Promise<unknown>, signal: AbortSignal, retry: UploadRetry) {
  for (;;) {
    signal.throwIfAborted();
    try {
      await action();
      return;
    } catch (error) {
      signal.throwIfAborted();
      const temporary = error instanceof TypeError || (error instanceof ApiError &&
        (error.status === 408 || error.status === 429 || error.status >= 500));
      if (!temporary) throw error;
      const message = error instanceof Error ? error.message : "Request failed";
      if (!await retry(new Error(`Finalization interrupted: ${message}`), "finalization")) throw error;
    }
  }
}

export function finalizeVideoUpload(id: string, signal: AbortSignal, retry: UploadRetry) {
  return retryFinalization(() => apiFetch(`/api/videos/${id}`, {
    method: "PATCH", body: JSON.stringify({ status: "ready" }), signal,
  }), signal, retry);
}

function putBlob(
  url: string, blob: Blob, contentType: string | undefined,
  onProgress: (bytes: number) => void, signal: AbortSignal,
): Promise<XMLHttpRequest> {
  return new Promise((resolve, reject) => {
    signal.throwIfAborted();
    const xhr = new XMLHttpRequest();
    const abort = () => xhr.abort();
    xhr.open("PUT", url);
    if (contentType) xhr.setRequestHeader("Content-Type", contentType);
    xhr.upload.onprogress = (event) => onProgress(event.loaded);
    xhr.onload = () => {
      if (xhr.status >= 200 && xhr.status < 300) resolve(xhr);
      else reject(new Error(`Upload failed (HTTP ${xhr.status})`));
    };
    xhr.onerror = () => reject(new Error("Upload failed"));
    xhr.onabort = () => reject(signal.reason);
    xhr.onloadend = () => signal.removeEventListener("abort", abort);
    signal.addEventListener("abort", abort, { once: true });
    xhr.send(blob);
  });
}

export async function uploadVideoObject(
  plan: VideoUploadPlan, role: "main" | "webcam", blob: Blob, contentType: string,
  onProgress: (percent: number) => void, signal: AbortSignal,
  retryPart: UploadRetry,
): Promise<void> {
  const partSize = role === "main" ? plan.partSize : plan.webcamPartSize;
  const uploadUrl = role === "main" ? plan.uploadUrl : plan.webcamUploadUrl;
  if (!partSize) {
    if (!uploadUrl) throw new Error("Missing upload URL");
    await putBlob(uploadUrl, blob, contentType, (bytes) => onProgress(Math.round(100 * bytes / blob.size)), signal);
    onProgress(100);
    return;
  }

  const path = `/api/videos/${plan.id}/multipart/${role}`;
  const etags: string[] = [];
  for (let offset = 0; offset < blob.size; offset += partSize) {
    const chunk = blob.slice(offset, offset + partSize);
    for (;;) {
      signal.throwIfAborted();
      const number = etags.length + 1;
      try {
        const signed = await apiFetch<{ uploadUrl: string }>(`${path}/part`, {
          method: "POST", body: JSON.stringify({ number }), signal,
        });
        if (!signed?.uploadUrl) throw new Error("Missing part upload URL");
        const response = await putBlob(signed.uploadUrl, chunk, undefined, (bytes) => {
          onProgress(Math.round(100 * (offset + bytes) / blob.size));
        }, signal);
        const etag = response.getResponseHeader("ETag");
        if (!etag) throw new Error("Upload response has no ETag. Check the storage CORS configuration.");
        etags.push(etag);
        onProgress(Math.round(100 * (offset + chunk.size) / blob.size));
        break;
      } catch (error) {
        signal.throwIfAborted();
        onProgress(Math.round(100 * offset / blob.size));
        const message = error instanceof Error ? error.message : "Upload failed";
        if (!await retryPart(new Error(`Part ${number}: ${message}`))) throw error;
      }
    }
  }
  await retryFinalization(() => apiFetch(`${path}/complete`, {
    method: "POST", body: JSON.stringify({ etags }), signal,
  }), signal, retryPart);
}

export function abortVideoUpload(id: string) {
  return apiFetch(`/api/videos/${id}/upload`, { method: "DELETE", keepalive: true });
}
