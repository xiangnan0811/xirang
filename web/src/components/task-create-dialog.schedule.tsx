import { useTranslation } from "react-i18next";
import { CronGenerator } from "@/components/cron-generator";
import type { TaskDraft } from "@/components/task-create-dialog";

type TaskScheduleProps = {
  draft: TaskDraft;
  setDraft: React.Dispatch<React.SetStateAction<TaskDraft>>;
  saving: boolean;
  error?: string | null;
  onBuilderValidityChange?: (isValid: boolean) => void;
};

export function TaskSchedule({ draft, setDraft, saving, error, onBuilderValidityChange }: TaskScheduleProps) {
  const { t } = useTranslation();

  return (
    <div>
      <label htmlFor="task-editor-cron" className="mb-1 block text-sm font-medium">
        {t("taskCreate.cronOptional")}
      </label>
      <CronGenerator
        consumer="task"
        id="task-editor-cron"
        value={draft.cronSpec}
        onChange={(val) =>
          setDraft((prev) => ({ ...prev, cronSpec: val }))
        }
        onBuilderValidityChange={onBuilderValidityChange}
        disabled={Boolean(draft.dependsOnTaskId)}
        busy={saving}
      />
      {error && error !== t("cron.builderInvalidHint") ? (
        <p role="alert" className="mt-1 text-xs text-destructive">{error}</p>
      ) : null}
      <p className="mt-1 text-xs text-muted-foreground">
        {t("taskCreate.cronEmptyHint")}
      </p>
    </div>
  );
}
