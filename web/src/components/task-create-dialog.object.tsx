import type { Dispatch, SetStateAction } from "react";
import { useTranslation } from "react-i18next";
import { ArrowRight } from "lucide-react";
import { Button } from "@/components/ui/button";
import { ChoiceGroup } from "@/components/task-create-dialog.choice";
import { draftExecutor, type TaskDraft } from "@/components/task-create-dialog.draft";
import type { TaskRecord } from "@/types/domain";

type TaskObjectProps = {
  draft: TaskDraft;
  setDraft: Dispatch<SetStateAction<TaskDraft>>;
  editingTask: TaskRecord | null;
  /** Database sources are admin-written. */
  isAdmin: boolean;
  saving: boolean;
  /** Leaves this editor for a new policy; absent when the host page cannot open one. */
  onCreatePolicy?: () => void;
};

/** What to back up. A new task chooses it; an existing one shows it, since its saved copies belong to it. */
export function TaskObject({ draft, setDraft, editingTask, isAdmin, saving, onCreatePolicy }: TaskObjectProps) {
  const { t } = useTranslation();

  if (editingTask) {
    const executor = draftExecutor(draft);
    const sources = editingTask.backupSources?.sources ?? [];
    const count = (kind: string) => sources.filter((source) => source.kind === kind).length;
    const composedText = [
      count("files") ? t("taskCreate.summary.files", { count: count("files") }) : "",
      count("postgres") ? t("taskCreate.summary.postgres", { count: count("postgres") }) : "",
      count("sqlite") ? t("taskCreate.summary.sqlite", { count: count("sqlite") }) : "",
    ].filter(Boolean).join(t("taskCreate.summary.separator"));
    return (
      <section>
        <h3 className="mb-1 text-sm font-semibold">{t("taskCreate.object.legend")}</h3>
        <p className="text-sm">
          {executor === "composed" && composedText ? composedText : t(`taskCreate.executorTypes.${executor}`)}
        </p>
      </section>
    );
  }

  const adminHint = isAdmin ? undefined : t("taskCreate.adminRequired");
  return (
    <div className="space-y-3">
      <ChoiceGroup
        legend={t("taskCreate.object.legend")}
        value={draft.backupObject}
        className="sm:grid-cols-2"
        disabled={saving}
        onChange={(backupObject) => setDraft((prev) => ({ ...prev, backupObject }))}
        options={[
          { value: "files", label: t("taskCreate.object.files"), hint: t("taskCreate.object.filesHint") },
          { value: "database", label: t("taskCreate.object.database"), hint: adminHint ?? t("taskCreate.object.databaseHint"), disabled: !isAdmin },
          { value: "composed", label: t("taskCreate.object.composed"), hint: adminHint ?? t("taskCreate.object.composedHint"), disabled: !isAdmin },
          { value: "command", label: t("taskCreate.object.command"), hint: t("taskCreate.object.commandHint") },
        ]}
      />
      {draft.backupObject === "database" ? (
        <ChoiceGroup
          legend={t("taskCreate.database.legend")}
          value={draft.databaseKind}
          disabled={saving || !isAdmin}
          onChange={(databaseKind) => setDraft((prev) => ({ ...prev, databaseKind }))}
          options={[
            { value: "postgres", label: t("taskCreate.database.postgres"), hint: t("taskCreate.database.postgresHint") },
            { value: "sqlite", label: t("taskCreate.database.sqlite"), hint: t("taskCreate.database.sqliteHint") },
            { value: "service", label: t("taskCreate.database.service"), hint: t("taskCreate.database.serviceHint") },
          ]}
        />
      ) : null}
      {draft.backupObject === "database" && draft.databaseKind === "service" ? (
        <div className="rounded-md border border-border/70 bg-muted/30 p-3 text-sm">
          <p>{t("taskCreate.database.servicePolicy")}</p>
          {onCreatePolicy ? (
            <Button type="button" size="sm" className="mt-3 min-h-10 sm:min-h-8" disabled={saving} onClick={onCreatePolicy}>
              {t("taskCreate.database.createPolicy")}
              <ArrowRight className="size-3.5" aria-hidden="true" />
            </Button>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}
