import { useEffect, useRef, type RefObject } from "react";
import { useLocation } from "react-router-dom";

/** Any of these means the user has taken over the position. */
const USER_INPUT = ["wheel", "touchstart", "pointerdown", "keydown"] as const;

/**
 * Brings a section into view and focuses its heading when the current link targets `#id` and its content is `ready`.
 * Panels above it load later and push it away, so it is kept in place until the user first scrolls, clicks or types.
 * Following the same link again repeats this.
 */
export function useHashFocus<T extends HTMLElement>(id: string, ready: boolean): RefObject<T> {
  const { hash, key } = useLocation();
  const headingRef = useRef<T>(null);
  const targeted = ready && hash === `#${id}`;

  useEffect(() => {
    if (!targeted) return;
    const released = new AbortController();
    const align = () => {
      if (!released.signal.aborted) document.getElementById(id)?.scrollIntoView?.({ block: "start" });
    };
    const layout = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(align);
    released.signal.addEventListener("abort", () => layout?.disconnect());
    for (const type of USER_INPUT) {
      window.addEventListener(type, () => released.abort(), { passive: true, signal: released.signal });
    }
    const frame = window.requestAnimationFrame(() => {
      align();
      headingRef.current?.focus({ preventScroll: true });
      if (!released.signal.aborted) layout?.observe(document.body);
    });
    return () => {
      window.cancelAnimationFrame(frame);
      released.abort();
    };
  }, [id, key, targeted]);

  return headingRef;
}
