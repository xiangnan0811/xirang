import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { InlineAlert } from "@/components/ui/inline-alert";
import { composedSetupPhase } from "@/components/task-create-dialog.composed.utils";
import { draftExecutor, isManagedRclone, type TaskDraft } from "@/components/task-create-dialog.draft";
import { apiClient } from "@/lib/api/client";
import { ApiError, getAuthSessionGeneration } from "@/lib/api/core";
import { formatRetentionRules } from "@/lib/retention-rules";
import type {
  BackupRetentionPolicy,
  RclonePublicationState,
  RsyncPublicationState,
  TaskRecord,
} from "@/types/domain";

const RETENTION_READ_LIMIT = 100;

type ResticRetentionState =
  | { kind: "loading" }
  | { kind: "noPermission" }
  | { kind: "unavailable" }
  | { kind: "incomplete" }
  | { kind: "ambiguous" }
  | { kind: "notLinked" }
  | { kind: "none" }
  | { kind: "ready"; repositoryPolicy: BackupRetentionPolicy | null; linkPolicy: BackupRetentionPolicy | null };

function ResticRetentionSummary({
  taskId,
  nodeId,
  authToken,
  isAdmin,
  open,
}: {
  taskId: number;
  nodeId: number;
  authToken: string | null;
  isAdmin: boolean;
  open: boolean;
}) {
  const { t } = useTranslation();
  const requestKey = open && isAdmin && authToken ? JSON.stringify([authToken, taskId, nodeId]) : null;
  const [loaded, setLoaded] = useState<{ key: string; state: ResticRetentionState } | null>(null);

  useEffect(() => {
    if (!requestKey || !authToken) return;
    const controller = new AbortController();
    const generation = getAuthSessionGeneration();
    const isCurrent = () => !controller.signal.aborted && generation === getAuthSessionGeneration();

    void (async () => {
      try {
        const [repoPage, policyPage] = await Promise.all([
          apiClient.listBackupRepositories(authToken, { limit: RETENTION_READ_LIMIT, signal: controller.signal }),
          apiClient.listRetentionPolicies(authToken, { limit: RETENTION_READ_LIMIT, signal: controller.signal }),
        ]);
        if (!isCurrent()) return;

        const hasBlockedRepo = repoPage.items.some((item) => item.status !== "available");
        const matches: Array<{ repositoryId: string; linkId: string }> = [];
        for (const item of repoPage.items) {
          if (item.status !== "available") continue;
          for (const lineage of item.value.lineages) {
            if (
              lineage.source === "task_link"
              && lineage.active
              && lineage.taskId === taskId
              && lineage.nodeId === nodeId
              && typeof lineage.taskRepositoryLinkId === "string"
              && lineage.taskRepositoryLinkId !== ""
            ) {
              matches.push({ repositoryId: item.value.id, linkId: lineage.taskRepositoryLinkId });
            }
          }
        }

        if (matches.length > 1) {
          setLoaded({ key: requestKey, state: { kind: "ambiguous" } });
          return;
        }
        if (repoPage.nextCursor !== null || hasBlockedRepo) {
          setLoaded({ key: requestKey, state: { kind: "incomplete" } });
          return;
        }
        if (matches.length === 0) {
          setLoaded({ key: requestKey, state: { kind: "notLinked" } });
          return;
        }

        const hasBlockedPolicy = policyPage.items.some((item) => item.status !== "available");
        if (policyPage.nextCursor !== null || hasBlockedPolicy) {
          setLoaded({ key: requestKey, state: { kind: "incomplete" } });
          return;
        }

        const { repositoryId, linkId } = matches[0];
        const activePolicies = policyPage.items.flatMap((item) => (
          item.status === "available" && item.value.status === "active" ? [item.value] : []
        ));
        const repoPolicies = activePolicies.filter(
          (policy) => policy.scopeKind === "repository" && policy.scopeId === repositoryId,
        );
        const linkPolicies = activePolicies.filter(
          (policy) => policy.scopeKind === "task_link" && policy.scopeId === linkId,
        );
        if (repoPolicies.length > 1 || linkPolicies.length > 1) {
          setLoaded({ key: requestKey, state: { kind: "ambiguous" } });
          return;
        }
        if (repoPolicies.length === 0 && linkPolicies.length === 0) {
          setLoaded({ key: requestKey, state: { kind: "none" } });
          return;
        }
        setLoaded({
          key: requestKey,
          state: {
            kind: "ready",
            repositoryPolicy: repoPolicies[0] ?? null,
            linkPolicy: linkPolicies[0] ?? null,
          },
        });
      } catch (error) {
        if (!isCurrent()) return;
        const status = error instanceof ApiError ? (error.httpStatus ?? error.status) : null;
        setLoaded({
          key: requestKey,
          state: { kind: status === 403 ? "noPermission" : "unavailable" },
        });
      }
    })();

    return () => controller.abort();
  }, [authToken, nodeId, requestKey, taskId]);

  if (!isAdmin || !authToken) {
    return (
      <p className="text-xs text-muted-foreground">
        {t("taskCreate.copies.resticRetention.noPermission")}
      </p>
    );
  }
  if (!open) return null;

  const state: ResticRetentionState = loaded?.key === requestKey ? loaded.state : { kind: "loading" };
  if (state.kind !== "ready") {
    return (
      <p className="text-xs text-muted-foreground" role={state.kind === "loading" ? "status" : undefined}>
        {t(`taskCreate.copies.resticRetention.${state.kind}`)}
      </p>
    );
  }

  return (
    <div className="space-y-1 rounded-md border border-border bg-muted/30 px-3 py-2 text-xs">
      {state.repositoryPolicy ? (
        <p className="text-foreground">
          {t("taskCreate.copies.resticRetention.repositoryScope", {
            rules: formatRetentionRules(state.repositoryPolicy.rules, t),
          })}
        </p>
      ) : null}
      {state.linkPolicy ? (
        <p className="text-foreground">
          {t("taskCreate.copies.resticRetention.taskLinkScope", {
            rules: formatRetentionRules(state.linkPolicy.rules, t),
          })}
        </p>
      ) : null}
      <p className="text-muted-foreground">{t("taskCreate.copies.resticRetention.scopeNote")}</p>
    </div>
  );
}

function publicationStateTone(state: RsyncPublicationState | RclonePublicationState): "success" | "warning" | "destructive" | "info" | "neutral" {
  switch (state) {
    case "ready":
    case "committed":
      return "success";
    case "preparing":
    case "verifying":
    case "capability_settling":
      return "info";
    case "at_risk":
    case "failed":
    case "blocked":
      return "destructive";
    case "preflight_required":
    case "credential_setup_required":
    case "degraded":
    case "rollback_prepared":
      return "warning";
    default:
      return "neutral";
  }
}

type TaskVersionsProps = {
  draft: TaskDraft;
  editingTask: TaskRecord | null;
  /** The task's policy backs up a database service only, which never keeps versions. */
  databaseOnly: boolean;
  isAdmin: boolean;
  authToken?: string | null;
  open?: boolean;
  /** Opens the existing version setup for the saved task; absent when it is not eligible. */
  onManageVersions?: () => void;
  saving: boolean;
};

/** How many copies this task keeps, as configured now; it never promises history that is not set up. */
export function TaskVersions({
  draft,
  editingTask,
  databaseOnly,
  isAdmin,
  authToken = null,
  open = true,
  onManageVersions,
  saving,
}: TaskVersionsProps) {
  const { t } = useTranslation();
  const executor = draftExecutor(draft);
  // A method picked in this draft has no saved version setup yet.
  const saved = editingTask?.executorType === executor ? editingTask : null;
  const composedActivated = saved !== null && composedSetupPhase(saved) === "activated";
  const rsync = saved?.rsyncPublication && (executor === "rsync" || composedActivated) ? saved.rsyncPublication : null;
  const rclone = executor === "rclone" ? saved?.rclonePublication ?? null : null;
  const versioned = executor === "rsync"
    ? rsync !== null && rsync.mode !== "legacy_mutable"
    : executor === "rclone" && isManagedRclone(saved);
  const canVersion = executor === "rsync" || executor === "rclone";
  const copies = databaseOnly ? "databaseOnly" : versioned ? "versioned" : executor;
  const isSavedResticUnchanged = !databaseOnly
    && executor === "restic"
    && editingTask !== null
    && editingTask.executorType === "restic"
    && draft.nodeId === String(editingTask.nodeId);

  return (
    <section className="space-y-2">
      <h3 className="text-sm font-semibold">{t("taskCreate.copies.legend")}</h3>
      <p className="text-sm">{t(`taskCreate.copies.${copies}`)}</p>

      {!databaseOnly && executor === "restic" ? (
        isSavedResticUnchanged ? (
          <ResticRetentionSummary
            taskId={editingTask.id}
            nodeId={editingTask.nodeId}
            authToken={authToken}
            isAdmin={isAdmin}
            open={open}
          />
        ) : (
          <p className="text-xs text-muted-foreground">{t("taskCreate.copies.resticUnbound")}</p>
        )
      ) : null}

      {rsync ? (
        <div className="space-y-2 rounded-md border border-border bg-muted/30 px-3 py-2.5">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <p className="text-xs text-muted-foreground">{t("rsyncVersioning.currentMode")}</p>
              <p className="text-sm font-medium">{t(`rsyncVersioning.mode.${rsync.mode}`)}</p>
            </div>
            <Badge tone={publicationStateTone(rsync.state)}>{t(`rsyncVersioning.state.${rsync.state}`)}</Badge>
          </div>
          {rsync.state === "blocked" ? (
            <InlineAlert tone="critical">{t(`rsyncVersioning.reason.${rsync.reasonCode}`)}</InlineAlert>
          ) : null}
        </div>
      ) : null}
      {rclone ? (
        <div className="space-y-2 rounded-md border border-border bg-muted/30 px-3 py-2.5">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <p className="text-xs text-muted-foreground">{t("rcloneVersioning.currentMode")}</p>
              <p className="text-sm font-medium">{t(`rcloneVersioning.mode.${rclone.mode}`)}</p>
            </div>
            <Badge tone={publicationStateTone(rclone.state)}>{t(`rcloneVersioning.state.${rclone.state}`)}</Badge>
          </div>
          {rclone.state === "blocked" || rclone.state === "at_risk" ? (
            <InlineAlert tone="critical">{t(`rcloneVersioning.reason.${rclone.reasonCode}`)}</InlineAlert>
          ) : null}
        </div>
      ) : null}

      {canVersion && !databaseOnly ? (
        saved && onManageVersions ? (
          <Button type="button" size="sm" variant="outline" className="min-h-10 sm:min-h-8" disabled={saving} onClick={onManageVersions}>
            {t(versioned ? "taskCreate.copies.manage" : "taskCreate.copies.setUp")}
          </Button>
        ) : (
          <p id="task-editor-versions-hint" className="text-xs text-muted-foreground">
            {t(!isAdmin
              ? "taskCreate.copies.askAdmin"
              : !editingTask
                ? "taskCreate.copies.afterCreate"
                : saved ? "taskCreate.copies.unavailable" : "taskCreate.copies.saveFirst")}
          </p>
        )
      ) : null}
    </section>
  );
}
