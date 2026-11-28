import { useEffect, useRef, useState } from "react";
import { canceledByUser } from "./videoUpload";

export function useVideoUpload() {
  const controller = useRef<AbortController | null>(null);
  const [failure, setFailure] = useState<{ error: Error; phase: "part" | "finalization" } | null>(null);
  const retry = useRef<(() => void) | null>(null);

  useEffect(() => () => controller.current?.abort(), []);

  function start() {
    controller.current = new AbortController();
    return controller.current.signal;
  }

  function retryPart(error: Error, phase: "part" | "finalization" = "part"): Promise<boolean> {
    const signal = controller.current?.signal;
    if (!signal || signal.aborted) return Promise.resolve(false);
    return new Promise((resolve) => {
      const cancel = () => finish(false);
      function finish(again: boolean) {
        signal?.removeEventListener("abort", cancel);
        retry.current = null;
        setFailure(null);
        resolve(again);
      }
      retry.current = () => finish(true);
      signal.addEventListener("abort", cancel, { once: true });
      setFailure({ error, phase });
    });
  }

  return {
    start, retryPart, failure,
    retry: () => retry.current?.(),
    cancel: () => controller.current?.abort(canceledByUser),
  };
}
