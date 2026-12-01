import { useTranslation } from "react-i18next";
import { Badge } from "@/components/ui/badge";
import { Input } from "@/components/ui/input";
import { InlineAlert } from "@/components/ui/inline-alert";
import { Select } from "@/components/ui/select";
import type {
  NodeRecord,
  PolicyRecord,
  RclonePublicationState,
  RsyncPublicationState,
  TaskExecutorType,
  TaskRecord,
} from "@/types/domain";
import type { TaskDraft } from "@/components/task-create-dialog";
import { composedSetupPhase } from "@/components/task-create-dialog.composed.utils";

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

type TaskBasicsProps = {
  draft: TaskDraft;
  setDraft: React.Dispatch<React.SetStateAction<TaskDraft>>;
  nodes: NodeRecord[];
  policies: PolicyRecord[];
  tasks?: TaskRecord[];
  editingTask?: TaskRecord | null;
  /** Composed is offered to admins on create and kept (locked) on composed tasks. */
  allowComposedExecutor?: boolean;
  saving: boolean;
  errors?: { name?: string | null; nodeId?: string | null };
};

export function TaskBasics({
  draft,
  setDraft,
  nodes,
  policies,
  tasks,
  editingTask,
  allowComposedExecutor = false,
  saving,
  errors,
}: TaskBasicsProps) {
  const { t } = useTranslation();
  const managedRclone = editingTask?.executorType === "rclone"
    && editingTask.rclonePublication?.mode !== undefined
    && editingTask.rclonePublication.mode !== "legacy_mutable";
  const boundPolicyId = editingTask?.policyId ?? null;
  // An activated composed task's recovery points are bound to its node; the backend rejects a node change.
  const composedActivated = editingTask != null && composedSetupPhase(editingTask) === "activated";
  const nodeDescribedBy = [
    errors?.nodeId ? "task-editor-node-error" : null,
    composedActivated ? "task-editor-node-locked" : null,
  ].filter(Boolean).join(" ") || undefined;
  const selectablePolicies = policies.filter(
    (policy) => !policy.isTemplate || (editingTask != null && boundPolicyId === policy.id),
  );

  return (
    <>
      <div>
        <label htmlFor="task-editor-name" className="mb-1 block text-sm font-medium">
          {t("taskCreate.taskName")}
        </label>
        <Input
          id="task-editor-name"
          name="task-name"
          placeholder={t("taskCreate.taskNamePlaceholder")}
          value={draft.name}
          disabled={saving}
          onChange={(event) =>
            setDraft((prev) => ({ ...prev, name: event.target.value }))
          }
          aria-invalid={errors?.name ? true : undefined}
          aria-describedby={errors?.name ? "task-editor-name-error" : undefined}
        />
        {errors?.name ? (
          <p id="task-editor-name-error" role="alert" className="mt-1 text-xs text-destructive">{errors.name}</p>
        ) : null}
      </div>

      <div>
        <label htmlFor="task-editor-node" className="mb-1 block text-sm font-medium">
          {t("taskCreate.targetNode")}
        </label>
        <Select
          id="task-editor-node"
          containerClassName="w-full"
          value={draft.nodeId}
          disabled={saving || composedActivated}
          onChange={(event) =>
            setDraft((prev) => ({ ...prev, nodeId: event.target.value }))
          }
          aria-invalid={errors?.nodeId ? true : undefined}
          aria-describedby={nodeDescribedBy}
        >
          <option value="">{t("taskCreate.selectNode")}</option>
          {nodes.map((node) => (
            <option key={node.id} value={String(node.id)}>
              {node.name} ({node.host})
            </option>
          ))}
        </Select>
        {composedActivated ? (
          <p id="task-editor-node-locked" className="mt-1 text-xs text-muted-foreground">
            {t("composedSources.nodeLocked")}
          </p>
        ) : null}
        {errors?.nodeId ? (
          <p id="task-editor-node-error" role="alert" className="mt-1 text-xs text-destructive">{errors.nodeId}</p>
        ) : null}
      </div>

      <div>
        <label htmlFor="task-editor-policy" className="mb-1 block text-sm font-medium">
          {t("taskCreate.relatedPolicy")}
        </label>
        <Select
          id="task-editor-policy"
          containerClassName="w-full"
          value={draft.policyId}
          disabled={saving}
          onChange={(event) =>
            setDraft((prev) => ({ ...prev, policyId: event.target.value }))
          }
        >
          <option value="">{t("taskCreate.noPolicyCustom")}</option>
          {selectablePolicies.map((policy) => (
            <option key={policy.id} value={String(policy.id)}>
              {policy.name}
            </option>
          ))}
        </Select>
      </div>

      <div>
        <label htmlFor="task-editor-executor-type" className="mb-1 block text-sm font-medium">
          {t("taskCreate.executorType")}
        </label>
        <Select
          id="task-editor-executor-type"
          containerClassName="w-full"
          value={draft.executorType}
          disabled={saving || managedRclone || editingTask?.executorType === "composed"}
          onChange={(event) =>
            setDraft((prev) => ({
              ...prev,
              executorType: event.target.value as TaskExecutorType,
            }))
          }
        >
          <option value="rsync">{t("taskCreate.executorTypes.rsync")}</option>
          <option value="command">{t("taskCreate.executorTypes.command")}</option>
          <option value="restic">{t("taskCreate.executorTypes.restic")}</option>
          <option value="rclone">{t("taskCreate.executorTypes.rclone")}</option>
          {allowComposedExecutor ? (
            <option value="composed">{t("taskCreate.executorTypes.composed")}</option>
          ) : null}
        </Select>
      </div>

      {/* An unbound composed task reports the legacy default summary; its mode only means something once activated. */}
      {(draft.executorType === "rsync" || composedActivated) && editingTask?.rsyncPublication ? (
        <div className="space-y-2 rounded-md border border-border bg-muted/30 px-3 py-2.5">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <p className="text-xs text-muted-foreground">{t("rsyncVersioning.currentMode")}</p>
              <p className="text-sm font-medium">{t("rsyncVersioning.mode." + editingTask.rsyncPublication.mode)}</p>
            </div>
            <Badge tone={publicationStateTone(editingTask.rsyncPublication.state)}>
              {t("rsyncVersioning.state." + editingTask.rsyncPublication.state)}
            </Badge>
          </div>
          {editingTask.rsyncPublication.state === "blocked" ? (
            <InlineAlert tone="critical">
              {t("rsyncVersioning.reason." + editingTask.rsyncPublication.reasonCode)}
            </InlineAlert>
          ) : null}
        </div>
      ) : null}

      {draft.executorType === "rclone" && editingTask?.rclonePublication ? (
        <div className="space-y-2 rounded-md border border-border bg-muted/30 px-3 py-2.5">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <p className="text-xs text-muted-foreground">{t("rcloneVersioning.currentMode")}</p>
              <p className="text-sm font-medium">{t(`rcloneVersioning.mode.${editingTask.rclonePublication.mode}`)}</p>
            </div>
            <Badge tone={publicationStateTone(editingTask.rclonePublication.state)}>
              {t(`rcloneVersioning.state.${editingTask.rclonePublication.state}`)}
            </Badge>
          </div>
          {editingTask.rclonePublication.state === "blocked" || editingTask.rclonePublication.state === "at_risk" ? (
            <InlineAlert tone="critical">
              {t(`rcloneVersioning.reason.${editingTask.rclonePublication.reasonCode}`)}
            </InlineAlert>
          ) : null}
        </div>
      ) : null}

      {tasks && tasks.length > 0 && (
        <div>
          <label htmlFor="task-editor-depends-on" className="mb-1 block text-sm font-medium">
            {t("taskCreate.dependsOnTask")}
          </label>
          <Select
            id="task-editor-depends-on"
            containerClassName="w-full"
            value={draft.dependsOnTaskId}
            disabled={saving}
            onChange={(event) =>
              setDraft((prev) => ({
                ...prev,
                dependsOnTaskId: event.target.value,
                cronSpec: event.target.value ? "" : prev.cronSpec,
              }))
            }
          >
            <option value="">{t("taskCreate.noDependency")}</option>
            {tasks
              .filter((t) => t.id !== editingTask?.id)
              .map((t) => (
                <option key={t.id} value={String(t.id)}>
                  {t.name ?? t.policyName}
                </option>
              ))}
          </Select>
          {draft.dependsOnTaskId && (
            <p className="mt-1 text-xs text-muted-foreground">
              {t("taskCreate.dependsOnHint")}
            </p>
          )}
        </div>
      )}
    </>
  );
}
