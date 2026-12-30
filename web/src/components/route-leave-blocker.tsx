import { useContext, useEffect, useLayoutEffect, useRef, type RefObject } from "react";
import { useTranslation } from "react-i18next";
import { UNSAFE_DataRouterContext as DataRouterContext, useBlocker } from "react-router-dom";
import { useConfirm } from "@/hooks/use-confirm";
import { getAuthSessionGeneration, isAuthTransitionActive } from "@/lib/api/core";

type RouteLeaveBlockerProps = {
  /** Set just before a navigation the user already confirmed. */
  leavingRef?: RefObject<boolean>;
};

/**
 * Mount beside a form while it holds unsaved edits: going to another page then asks first, with the same question
 * as closing the form. Signing out or switching identity is never held up. Mount only one at a time.
 */
export function RouteLeaveBlocker(props: RouteLeaveBlockerProps) {
  // Navigation can only be held by a data router; the browser's own warning covers the rest.
  return useContext(DataRouterContext) ? <Blocker {...props} /> : null;
}

function Blocker({ leavingRef }: RouteLeaveBlockerProps) {
  const { t } = useTranslation();
  const { confirm, dialog } = useConfirm();
  const generationRef = useRef(-1);
  const askingRef = useRef(false);
  useLayoutEffect(() => { generationRef.current = getAuthSessionGeneration(); }, []);

  const blocker = useBlocker(({ currentLocation, nextLocation }) =>
    currentLocation.pathname !== nextLocation.pathname
    && leavingRef?.current !== true
    && !isAuthTransitionActive()
    && generationRef.current === getAuthSessionGeneration());

  useEffect(() => {
    if (blocker.state !== "blocked" || askingRef.current) return;
    askingRef.current = true;
    void confirm({
      title: t("discardGuard.title"),
      description: t("discardGuard.description"),
      confirmText: t("discardGuard.discard"),
      cancelText: t("discardGuard.keep"),
      tone: "destructive",
    }).then((discard) => {
      askingRef.current = false;
      if (discard) blocker.proceed();
      else blocker.reset();
    });
  }, [blocker, confirm, t]);

  return dialog;
}
