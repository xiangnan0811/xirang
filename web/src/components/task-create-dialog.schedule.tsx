import type { Dispatch, SetStateAction } from "react";
import { useTranslation } from "react-i18next";
import { CronGenerator } from "@/components/cron-generator";
import { ChoiceGroup } from "@/components/task-create-dialog.choice";
import {
  draftExecutor,
  draftSchedule,
  draftScheduleMode,
  type ScheduleMode,
  type TaskDraft,
  type TaskDraftErrors,
} from "@/components/task-create-dialog.draft";
import { Button } from "@/components/ui/button";
import { Select } from "@/components/ui/select";
import { newTaskDailyCron } from "@/lib/cron-utils";
import type { PolicyRecord, TaskRecord } from "@/types/domain";

type TaskScheduleProps = {
  draft: TaskDraft;
  setDraft: Dispatch<SetStateAction<TaskDraft>>;
  tasks: TaskRecord[];
  editingTask: TaskRecord | null;
  /** The draft as loaded, to tell whether the schedule was changed. */
  savedDraft: TaskDraft | null;
  selectedPolicy: PolicyRecord | undefined;
  /** A composed task stays paused until its sources are checked and activated. */
  awaitingSetup: boolean;
  saving: boolean;
  errors: TaskDraftErrors;
  onBuilderValidityChange: (isValid: boolean) => void;
};

/** Exactly one of: by hand, on a schedule, after another task. Each keeps its own settings while hidden. */
export function TaskSchedule({
  draft,
  setDraft,
  tasks,
  editingTask,
  savedDraft,
  selectedPolicy,
  awaitingSetup,
  saving,
  errors,
  onBuilderValidityChange,
}: TaskScheduleProps) {
  const { t } = useTranslation();
  const mode = draftScheduleMode(draft);
  const composed = draftExecutor(draft) === "composed";
  const upstreamTasks = tasks.filter((item) => item.id !== editingTask?.id);
  const policyCron = composed ? "" : selectedPolicy?.cron.trim() ?? "";
  const current = draftSchedule(draft);
  const saved = savedDraft ? draftSchedule(savedDraft) : null;
  // The policy keeps its own plan for tasks that never set one; a task's explicit plan replaces it for good.
  const leavesPolicySchedule = editingTask?.source === "policy" && saved !== null
    && (current.cronSpec !== saved.cronSpec || current.dependsOnTaskId !== saved.dependsOnTaskId);

  const changeMode = (next: ScheduleMode) => {
    // Leaving the schedule drops an unfinished edit; the last valid plan is what comes back.
    if (next !== "scheduled") onBuilderValidityChange(true);
    setDraft((prev) => ({
      ...prev,
      scheduleMode: next,
      cronSpec: next === "scheduled" && !prev.cronSpec.trim() ? newTaskDailyCron() : prev.cronSpec,
    }));
  };

  return (
    <div className="space-y-3">
      <ChoiceGroup
        legend={t("taskCreate.schedule.legend")}
        value={mode}
        className={composed ? "sm:grid-cols-2" : "sm:grid-cols-3"}
        disabled={saving}
        onChange={changeMode}
        options={[
          { value: "manual", label: t("taskCreate.schedule.manual") },
          { value: "scheduled", label: t("taskCreate.schedule.scheduled") },
          ...(composed ? [] : [{ value: "after" as const, label: t("taskCreate.schedule.after") }]),
        ]}
      />

      {mode === "manual" ? (
        <p className="text-xs text-muted-foreground">{t("taskCreate.schedule.manualHint")}</p>
      ) : null}

      {mode === "scheduled" ? (
        <>
          <CronGenerator
            consumer="task"
            id="task-editor-cron"
            value={draft.cronSpec}
            onChange={(cronSpec) => setDraft((prev) => ({ ...prev, cronSpec }))}
            onBuilderValidityChange={onBuilderValidityChange}
            busy={saving}
          />
          {errors.cronSpec ? (
            <p role="alert" className="text-xs text-destructive">{errors.cronSpec}</p>
          ) : null}
          <p className="text-xs leading-relaxed text-muted-foreground [overflow-wrap:anywhere]">
            {t("taskCreate.schedule.zoneHint")}
          </p>
          {policyCron && policyCron !== draft.cronSpec.trim() ? (
            <Button
              type="button"
              size="sm"
              variant="outline"
              className="h-auto min-h-10 max-w-full whitespace-normal py-1.5 text-left sm:min-h-8"
              disabled={saving}
              onClick={() => setDraft((prev) => ({ ...prev, cronSpec: policyCron }))}
            >
              {t("taskCreate.schedule.copyPolicy")}
            </Button>
          ) : null}
        </>
      ) : null}

      {mode === "after" ? (
        <div>
          <label htmlFor="task-editor-depends-on" className="mb-1 block text-sm font-medium">
            {t("taskCreate.dependsOnTask")}
          </label>
          <Select
            id="task-editor-depends-on"
            containerClassName="w-full"
            className="h-10 sm:h-9"
            value={draft.dependsOnTaskId}
            disabled={saving}
            aria-invalid={errors.dependsOn ? true : undefined}
            aria-describedby={errors.dependsOn ? "task-editor-depends-on-error" : "task-editor-depends-on-hint"}
            onChange={(event) => {
              const dependsOnTaskId = event.target.value;
              setDraft((prev) => ({ ...prev, dependsOnTaskId }));
            }}
          >
            <option value="">{t("taskCreate.noDependency")}</option>
            {draft.dependsOnTaskId && !upstreamTasks.some((item) => String(item.id) === draft.dependsOnTaskId) ? (
              <option value={draft.dependsOnTaskId}>{t("taskCreate.taskFallback", { id: draft.dependsOnTaskId })}</option>
            ) : null}
            {upstreamTasks.map((item) => (
              <option key={item.id} value={String(item.id)}>{item.name ?? item.policyName}</option>
            ))}
          </Select>
          {errors.dependsOn ? (
            <p id="task-editor-depends-on-error" role="alert" className="mt-1 text-xs text-destructive">{errors.dependsOn}</p>
          ) : (
            <p id="task-editor-depends-on-hint" className="mt-1 text-xs text-muted-foreground">{t("taskCreate.dependsOnHint")}</p>
          )}
        </div>
      ) : null}

      {awaitingSetup ? <p className="text-xs text-muted-foreground">{t("taskCreate.schedule.awaitingSetup")}</p> : null}
      {leavesPolicySchedule ? <p className="text-xs text-muted-foreground">{t("taskCreate.schedule.leavesPolicy")}</p> : null}
    </div>
  );
}
