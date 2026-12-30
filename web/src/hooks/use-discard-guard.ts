import { useEffect, useRef } from "react";
import { useTranslation } from "react-i18next";
import { useConfirm } from "@/hooks/use-confirm";

/**
 * Keeps unsaved edits from being dropped by Esc, the close button, Cancel or the backdrop. `requestLeave` runs
 * `leave` at once when nothing changed and otherwise only after an explicit confirmation; reloading or leaving the
 * page asks through the browser. Render `dialog` next to the guarded one.
 */
export function useDiscardGuard(dirty: boolean) {
  const { t } = useTranslation();
  const { confirm, dialog, cancelPending } = useConfirm();
  const askingRef = useRef(false);

  useEffect(() => {
    if (!dirty) return;
    const warn = (event: BeforeUnloadEvent) => event.preventDefault();
    window.addEventListener("beforeunload", warn);
    return () => window.removeEventListener("beforeunload", warn);
  }, [dirty]);

  const requestLeave = async (leave: () => void) => {
    if (!dirty) {
      leave();
      return;
    }
    if (askingRef.current) return;
    askingRef.current = true;
    const discard = await confirm({
      title: t("discardGuard.title"),
      description: t("discardGuard.description"),
      confirmText: t("discardGuard.discard"),
      cancelText: t("discardGuard.keep"),
      tone: "destructive",
    });
    askingRef.current = false;
    if (discard) leave();
  };

  return { requestLeave, dialog, cancelPending };
}
