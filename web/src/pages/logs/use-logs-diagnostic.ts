import { useLayoutEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "@/components/ui/toast-sonner";
import { apiClient } from "@/lib/api/client";
import { getAuthSessionGeneration, isAuthTransitionActive } from "@/lib/api/core";
import { createDatabaseRepairApi } from "@/lib/api/database-repair";
import {
  authIdentityMatches,
  classifyHistoryFailure,
  downloadTextFile,
  type HistoryFailureKind,
} from "../logs-page.utils";
import {
  buildLogsDiagnosticText,
  DIAGNOSTIC_RUN_LIMIT,
  logsDiagnosticFilename,
  type LogsDiagnosticCapture,
  type LogsDiagnosticReads,
} from "./logs-diagnostic.utils";

const databaseRepairApi = createDatabaseRepairApi();

export type LogsDiagnosticView =
  | { status: "loading" }
  | { status: "failed"; kind: HistoryFailureKind; capture: LogsDiagnosticCapture }
  | { status: "ready"; text: string; filename: string };

export interface LogsDiagnosticController {
  open: boolean;
  view: LogsDiagnosticView | null;
  start: (capture: LogsDiagnosticCapture) => void;
  retry: () => void;
  close: () => void;
  /** Resolves false when the text still needs to be copied by hand. */
  copy: () => Promise<boolean>;
  download: () => void;
}

/**
 * Owns one report at a time. Opening freezes the loaded log facts, and the finished
 * text is a single string shared by preview, copy and download. Any scope or auth
 * change drops the report and ignores work that is still in flight.
 */
export function useLogsDiagnostic({
  token,
  role,
  authGeneration,
  scopeKey,
}: {
  token: string | null;
  role: unknown;
  authGeneration: number;
  scopeKey: string;
}): LogsDiagnosticController {
  const { t } = useTranslation();
  const [open, setOpen] = useState(false);
  const [view, setView] = useState<LogsDiagnosticView | null>(null);
  const [previousScopeKey, setPreviousScopeKey] = useState(scopeKey);
  const lifetimeRef = useRef(0);
  const abortRef = useRef<AbortController | null>(null);

  if (previousScopeKey !== scopeKey) {
    setPreviousScopeKey(scopeKey);
    setOpen(false);
    setView(null);
  }
  const endLifetime = () => {
    abortRef.current?.abort();
    abortRef.current = null;
    lifetimeRef.current += 1;
    return lifetimeRef.current;
  };
  useLayoutEffect(() => () => {
    abortRef.current?.abort();
    abortRef.current = null;
    lifetimeRef.current += 1;
  }, [scopeKey]);

  const identityCurrent = () => authGeneration === getAuthSessionGeneration()
    && !isAuthTransitionActive()
    && authIdentityMatches(token, role);

  const start = (capture: LogsDiagnosticCapture) => {
    if (!token || !identityCurrent()) return;
    const lifetime = endLifetime();
    const controller = new AbortController();
    abortRef.current = controller;
    setOpen(true);
    setView({ status: "loading" });
    const { signal } = controller;
    const owns = () => lifetime === lifetimeRef.current && identityCurrent();
    const readRuns = async (): Promise<Omit<LogsDiagnosticReads, "repair">> => {
      if (capture.run) return { items: [capture.run.record], total: 1, runsReadAt: capture.run.readAt };
      const { items, total } = await apiClient.getTaskRuns(token, capture.taskId, {
        page: 1,
        pageSize: DIAGNOSTIC_RUN_LIMIT,
        signal,
      });
      return { items, total, runsReadAt: new Date() };
    };

    void (async () => {
      try {
        const [runs, repair] = await Promise.all([
          readRuns(),
          // The backup check only adds current context, so its failure is reported inside the text.
          databaseRepairApi.getDatabaseRepair(token, capture.taskId, { signal }).catch(() => null),
        ]);
        if (!owns()) return;
        if (runs.items.some((run) => run.id <= 0 || run.taskId !== capture.taskId)) {
          setView({ status: "failed", kind: "mismatch", capture });
          return;
        }
        setView({
          status: "ready",
          text: buildLogsDiagnosticText(capture, { ...runs, repair }, t),
          filename: logsDiagnosticFilename(capture),
        });
      } catch (error: unknown) {
        if (owns()) setView({ status: "failed", kind: classifyHistoryFailure(error), capture });
      }
    })();
  };

  const close = () => {
    endLifetime();
    setOpen(false);
  };

  const copy = async () => {
    if (view?.status !== "ready" || !identityCurrent()) return true;
    const lifetime = lifetimeRef.current;
    const owns = () => lifetime === lifetimeRef.current && identityCurrent();
    try {
      await navigator.clipboard.writeText(view.text);
      if (owns()) toast.success(t("common.copiedToClipboard"));
      return true;
    } catch {
      if (!owns()) return true;
      toast.error(t("common.copyFailed"));
      return false;
    }
  };

  return {
    open,
    view,
    start,
    retry: () => {
      if (view?.status === "failed") start(view.capture);
    },
    close,
    copy,
    download: () => {
      if (view?.status === "ready" && identityCurrent()) downloadTextFile(view.text, view.filename);
    },
  };
}
