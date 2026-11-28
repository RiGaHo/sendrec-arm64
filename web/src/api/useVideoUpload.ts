import { useEffect, useRef, useState } from "react";

export function useVideoUpload() {
  const controller = useRef<AbortController | null>(null);
  const [partError, setPartError] = useState<Error | null>(null);
  const retry = useRef<(() => void) | null>(null);

  useEffect(() => () => controller.current?.abort(), []);

  function start() {
    controller.current = new AbortController();
    return controller.current.signal;
  }

  function retryPart(error: Error): Promise<boolean> {
    const signal = controller.current?.signal;
    if (!signal || signal.aborted) return Promise.resolve(false);
    return new Promise((resolve) => {
      const cancel = () => finish(false);
      function finish(again: boolean) {
        signal?.removeEventListener("abort", cancel);
        retry.current = null;
        setPartError(null);
        resolve(again);
      }
      retry.current = () => finish(true);
      signal.addEventListener("abort", cancel, { once: true });
      setPartError(error);
    });
  }

  return {
    start, retryPart, partError,
    retry: () => retry.current?.(),
    cancel: () => controller.current?.abort(),
  };
}
