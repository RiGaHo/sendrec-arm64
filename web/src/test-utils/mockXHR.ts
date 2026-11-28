import { vi } from "vitest";

export class MockXHR {
  status = 200;
  open = vi.fn();
  setRequestHeader = vi.fn();
  upload: { onprogress: ((event: ProgressEvent) => void) | null } = { onprogress: null };
  onload: (() => void) | null = null;
  onerror: (() => void) | null = null;
  onabort: (() => void) | null = null;
  onloadend: (() => void) | null = null;

  private inFlight = false;

  send = vi.fn((body: Blob) => {
    this.inFlight = true;
    this.transmit(body);
  });

  abort = vi.fn(() => this.finish("abort"));

  protected transmit(body: Blob) {
    this.progress(body.size, body.size);
    this.finish("load");
  }

  protected progress(loaded: number, total: number) {
    if (this.inFlight) {
      this.upload.onprogress?.(new ProgressEvent("progress", { lengthComputable: true, loaded, total }));
    }
  }

  protected finish(event: "load" | "error" | "abort") {
    if (!this.inFlight) return;
    this.inFlight = false;
    if (event !== "load") this.status = 0;
    try {
      this[`on${event}`]?.();
    } finally {
      this.onloadend?.();
    }
  }
}
