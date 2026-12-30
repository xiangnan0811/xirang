import { useSyncExternalStore } from "react";

/** Below the `md` breakpoint, where Tailwind's `md:` classes stop applying. */
const PHONE_QUERY = "(max-width: 767px)";

function subscribe(onChange: () => void): () => void {
  const media = window.matchMedia(PHONE_QUERY);
  media.addEventListener("change", onChange);
  return () => media.removeEventListener("change", onChange);
}

/**
 * For content that must exist once whichever layout is shown, such as a control that takes focus back.
 * Prefer CSS breakpoints for everything else.
 */
export function usePhoneLayout(): boolean {
  return useSyncExternalStore(subscribe, () => window.matchMedia(PHONE_QUERY).matches, () => false);
}
