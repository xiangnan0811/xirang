import type { Dispatch, SetStateAction } from "react";
import { useTranslation } from "react-i18next";
import { Plus } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Select } from "@/components/ui/select";
import type { TaskDraft } from "@/components/task-create-dialog.draft";
import type { NodeRecord } from "@/types/domain";

type TaskNodeFieldProps = {
  draft: TaskDraft;
  setDraft: Dispatch<SetStateAction<TaskDraft>>;
  nodes: NodeRecord[];
  /** Why the node cannot be changed, or null. */
  lockedReason: string | null;
  /** A node chosen elsewhere that this list does not contain yet. Never replaced by another node. */
  pendingNodeId: number | null;
  onSelect: () => void;
  onNodeChange?: (nodeId: string) => void;
  onRefresh?: () => void;
  refreshing: boolean;
  /** Admins connect a node on top of this form; others are told whom to ask. */
  onConnectNode?: () => void;
  saving: boolean;
  error?: string | null;
};

export function TaskNodeField({
  draft,
  setDraft,
  nodes,
  lockedReason,
  pendingNodeId,
  onSelect,
  onNodeChange,
  onRefresh,
  refreshing,
  onConnectNode,
  saving,
  error,
}: TaskNodeFieldProps) {
  const { t } = useTranslation();
  const savedMissing = draft.nodeId !== "" && !nodes.some((node) => String(node.id) === draft.nodeId);
  return (
    <div>
      <label htmlFor="task-editor-node" className="mb-1 block text-sm font-semibold">
        {t("taskCreate.targetNode")}
      </label>
      <Select
        id="task-editor-node"
        containerClassName="w-full"
        className="h-10 sm:h-9"
        value={draft.nodeId}
        disabled={saving || lockedReason !== null}
        onChange={(event) => {
          const nodeId = event.target.value;
          onSelect();
          if (onNodeChange) onNodeChange(nodeId);
          else setDraft((prev) => ({ ...prev, nodeId }));
        }}
        aria-invalid={error ? true : undefined}
        aria-describedby={[
          error ? "task-editor-node-error" : null,
          lockedReason ? "task-editor-node-locked" : null,
          pendingNodeId !== null ? "task-editor-node-pending" : null,
        ].filter(Boolean).join(" ") || undefined}
      >
        <option value="">{t("taskCreate.selectNode")}</option>
        {savedMissing ? <option value={draft.nodeId}>{t("taskCreate.nodeFallback", { id: draft.nodeId })}</option> : null}
        {nodes.map((node) => (
          <option key={node.id} value={String(node.id)}>
            {node.name} ({node.host})
          </option>
        ))}
      </Select>
      {lockedReason ? (
        <p id="task-editor-node-locked" className="mt-1 text-xs text-muted-foreground">{lockedReason}</p>
      ) : null}
      {error ? (
        <p id="task-editor-node-error" role="alert" className="mt-1 text-xs text-destructive">{error}</p>
      ) : null}
      {pendingNodeId !== null ? (
        <div id="task-editor-node-pending" role="status" className="mt-2 flex flex-wrap items-center gap-2 text-xs">
          <span>{t(refreshing ? "taskCreate.nodePending" : "taskCreate.nodeNotVisible", { id: pendingNodeId })}</span>
          {onRefresh ? (
            <Button type="button" size="sm" variant="outline" disabled={saving || refreshing} onClick={onRefresh}>
              {t("taskCreate.refreshNodes")}
            </Button>
          ) : null}
        </div>
      ) : null}
      {lockedReason === null ? (
        onConnectNode ? (
          <Button
            id="task-editor-connect-node"
            type="button"
            size="sm"
            variant="outline"
            className="mt-2 min-h-10 sm:min-h-8"
            disabled={saving}
            onClick={onConnectNode}
          >
            <Plus className="size-3.5" aria-hidden="true" />
            {t("taskCreate.connectNode")}
          </Button>
        ) : (
          <p className="mt-1 text-xs text-muted-foreground">{t("taskCreate.connectNodeAdmin")}</p>
        )
      ) : null}
    </div>
  );
}

type TaskNameFieldProps = {
  draft: TaskDraft;
  setDraft: Dispatch<SetStateAction<TaskDraft>>;
  saving: boolean;
  error?: string | null;
};

export function TaskNameField({ draft, setDraft, saving, error }: TaskNameFieldProps) {
  const { t } = useTranslation();
  return (
    <div>
      <label htmlFor="task-editor-name" className="mb-1 block text-sm font-semibold">
        {t("taskCreate.taskName")}
      </label>
      <Input
        id="task-editor-name"
        name="task-name"
        className="h-10 sm:h-9"
        placeholder={t("taskCreate.taskNamePlaceholder")}
        value={draft.name}
        disabled={saving}
        onChange={(event) => {
          const name = event.target.value;
          setDraft((prev) => ({ ...prev, name }));
        }}
        aria-invalid={error ? true : undefined}
        aria-describedby={error ? "task-editor-name-error" : undefined}
      />
      {error ? (
        <p id="task-editor-name-error" role="alert" className="mt-1 text-xs text-destructive">{error}</p>
      ) : null}
    </div>
  );
}
