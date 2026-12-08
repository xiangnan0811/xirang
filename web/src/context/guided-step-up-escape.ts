import { guidedStepUpEscapeVetoes } from "@/context/auth-context.shared";

/**
 * Escape-key guard for the dialog that hosts a guided proof request. An Escape typed inside the pending
 * guided prompt belongs to that prompt, never to its host: vetoes the host's dismissal and returns true.
 * Remembers this exact event when the veto alone prevented it, so the prompt can still cancel itself with it.
 */
export function vetoGuidedStepUpEscape(event: KeyboardEvent): boolean {
  const { target } = event;
  // The provider marks its step-up dialog `data-guided-step-up="true"` only while a guided proof is pending.
  if (!(target instanceof Element) || target.closest('[data-guided-step-up="true"]') === null) return false;
  if (!event.defaultPrevented) {
    guidedStepUpEscapeVetoes.add(event);
    event.preventDefault();
  }
  return true;
}
