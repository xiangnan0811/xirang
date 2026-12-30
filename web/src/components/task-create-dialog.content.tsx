import type { Dispatch, ReactNode, SetStateAction } from "react";
import { useTranslation } from "react-i18next";
import { ChoiceGroup } from "@/components/task-create-dialog.choice";
import {
  draftExecutor,
  type PolicyManagedSource,
  type TaskDraft,
  type TaskDraftErrors,
} from "@/components/task-create-dialog.draft";
import { Button } from "@/components/ui/button";
import { InlineAlert } from "@/components/ui/inline-alert";
import { Input } from "@/components/ui/input";

type TextFieldProps = {
  id: string;
  label: string;
  value: string;
  onChange: (value: string) => void;
  disabled: boolean;
  placeholder?: string;
  hint?: ReactNode;
  error?: string | null;
  type?: "text" | "password";
  autoComplete?: string;
  mono?: boolean;
};

export function TextField({
  id, label, value, onChange, disabled, placeholder, hint, error, type = "text", autoComplete = "off", mono,
}: TextFieldProps) {
  return (
    <div>
      <label htmlFor={id} className="mb-1 block text-sm font-medium">{label}</label>
      <Input
        id={id}
        type={type}
        className={mono ? "h-10 font-mono sm:h-9" : "h-10 sm:h-9"}
        placeholder={placeholder}
        value={value}
        disabled={disabled}
        autoComplete={autoComplete}
        spellCheck={false}
        onChange={(event) => onChange(event.target.value)}
        aria-invalid={error ? true : undefined}
        aria-describedby={[hint ? `${id}-hint` : null, error ? `${id}-error` : null].filter(Boolean).join(" ") || undefined}
      />
      {hint ? <p id={`${id}-hint`} className="mt-1 text-xs text-muted-foreground">{hint}</p> : null}
      {error ? <p id={`${id}-error`} role="alert" className="mt-1 text-xs text-destructive">{error}</p> : null}
    </div>
  );
}

type TaskContentProps = {
  draft: TaskDraft;
  setDraft: Dispatch<SetStateAction<TaskDraft>>;
  isEditing: boolean;
  saving: boolean;
  managedRclone: boolean;
  /** The selected policy fills in an empty directory. */
  sourceOptional: boolean;
  /** Set when the generating policy owns the source, which is then shown but not editable. */
  managedSource: PolicyManagedSource | null;
  savedSource?: string;
  savedTarget?: string;
  clearedDockerPath?: string | null;
  onReuseDockerPath?: () => void;
  onManualSourceEdit?: () => void;
  errors: TaskDraftErrors;
};

/** How files are saved and from where, or the command to run. Database rows are edited by `TaskComposedSources`. */
export function TaskContent({
  draft,
  setDraft,
  isEditing,
  saving,
  managedRclone,
  sourceOptional,
  managedSource,
  savedSource,
  savedTarget,
  clearedDockerPath = null,
  onReuseDockerPath,
  onManualSourceEdit,
  errors,
}: TaskContentProps) {
  const { t } = useTranslation();
  const executor = draftExecutor(draft);

  if (executor === "command") {
    return (
      <TextField
        id="task-editor-command"
        label={t("taskCreate.shellCommand")}
        placeholder={t("taskCreate.commandPlaceholder")}
        hint={t("taskCreate.shellCommandHint")}
        value={draft.command}
        disabled={saving}
        error={errors.command}
        mono
        onChange={(command) => setDraft((prev) => ({ ...prev, command }))}
      />
    );
  }

  return (
    <div className="space-y-4">
      {!isEditing ? (
        <div className="space-y-2">
          <ChoiceGroup
            legend={t("taskCreate.method.legend")}
            value={draft.filesMethod}
            disabled={saving}
            onChange={(filesMethod) => setDraft((prev) => ({ ...prev, filesMethod }))}
            options={[
              { value: "rsync", label: t("taskCreate.method.rsync"), hint: t("taskCreate.method.rsyncHint") },
              { value: "restic", label: t("taskCreate.method.restic"), hint: t("taskCreate.method.resticHint") },
              { value: "rclone", label: t("taskCreate.method.rclone"), hint: t("taskCreate.method.rcloneHint") },
            ]}
          />
          {draft.filesMethod === "restic" ? (
            <p
              id="task-editor-restic-offsite-hint"
              role="status"
              className="text-xs leading-relaxed text-muted-foreground [overflow-wrap:anywhere]"
            >
              {t("taskCreate.method.resticOffsiteHint")}
            </p>
          ) : null}
        </div>
      ) : null}

      {managedSource ? (
        <div>
          <p className="text-sm">
            <span className="font-medium">{t("taskCreate.sourcePath")}:</span>{" "}
            {managedSource === "database_only"
              ? t("taskCreate.policyManagedNoSource")
              : <span className="whitespace-pre-wrap break-all font-mono text-xs">{savedSource}</span>}
          </p>
          <p className="mt-1 text-xs text-muted-foreground">{t("taskCreate.policyManagedSourceHint")}</p>
        </div>
      ) : (
        <div className="space-y-2">
          {clearedDockerPath ? (
            <InlineAlert tone="warning" title={t("taskCreate.dockerPathClearedTitle")}>
              <p>{t("taskCreate.dockerPathClearedDesc", { path: clearedDockerPath })}</p>
              {onReuseDockerPath ? (
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  className="mt-2 min-h-10 sm:min-h-8"
                  disabled={saving}
                  onClick={onReuseDockerPath}
                >
                  {t("taskCreate.dockerPathReuse")}
                </Button>
              ) : null}
            </InlineAlert>
          ) : null}
          <TextField
            id="task-editor-source"
            label={t(sourceOptional ? "taskCreate.sourcePathOptional" : "taskCreate.sourcePath")}
            placeholder="/data/source"
            hint={sourceOptional ? t("taskCreate.sourcePathOptionalHint") : undefined}
            value={draft.rsyncSource}
            disabled={saving}
            error={errors.source}
            mono
            onChange={(rsyncSource) => {
              onManualSourceEdit?.();
              setDraft((prev) => ({ ...prev, rsyncSource }));
            }}
          />
        </div>
      )}

      {executor === "rclone" ? (
        managedRclone ? (
          <InlineAlert tone="info">{t("rcloneVersioning.managedEditorNotice")}</InlineAlert>
        ) : (
          <TextField
            id="task-editor-target"
            label={t("taskCreate.rcloneRemotePath")}
            placeholder="s3:my-bucket/backups"
            hint={t("taskCreate.rcloneRemoteHint")}
            value={draft.rcloneTarget}
            disabled={saving}
            error={errors.target}
            mono
            onChange={(rcloneTarget) => setDraft((prev) => ({ ...prev, rcloneTarget }))}
          />
        )
      ) : null}

      {executor === "restic" ? (
        <TextField
          id="task-editor-restic-password"
          type="password"
          autoComplete="new-password"
          label={t("taskCreate.resticRepoPassword")}
          placeholder={draft.resticPasswordConfigured ? t("taskCreate.resticPasswordKeepPlaceholder") : t("taskCreate.resticPassword")}
          hint={isEditing && draft.resticPasswordConfigured
            ? t("taskCreate.resticPasswordConfigured")
            : t("taskCreate.resticPasswordUnset")}
          value={draft.resticPassword}
          disabled={saving}
          error={errors.password}
          onChange={(resticPassword) => setDraft((prev) => ({ ...prev, resticPassword }))}
        />
      ) : null}

      {executor === "rsync" || executor === "restic" ? (
        <p className="text-xs text-muted-foreground">
          <span className="font-medium">{t("taskCreate.autoTargetPath")}:</span>{" "}
          {!isEditing ? (
            <span>{t("taskCreate.autoTargetAssignedOnCreate")}</span>
          ) : savedTarget?.trim() ? (
            <span className="whitespace-pre-wrap break-all font-mono text-foreground">{savedTarget}</span>
          ) : (
            <span>{t("taskCreate.autoTargetNotRecorded")}</span>
          )}
        </p>
      ) : null}
    </div>
  );
}
