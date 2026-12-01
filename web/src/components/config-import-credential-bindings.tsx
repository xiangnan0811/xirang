import { Loader2 } from "lucide-react";
import { Link } from "react-router-dom";
import { useTranslation } from "react-i18next";
import { Button } from "@/components/ui/button";
import { InlineAlert } from "@/components/ui/inline-alert";
import { Select } from "@/components/ui/select";
import type { ComposedCredentialReference } from "@/lib/config-import-bindings";

const MAX_VISIBLE_USES = 5;

/** Local PostgreSQL credential offered as a binding target; only identity fields, never config or secrets. */
export type ConfigImportLocalCredential = {
  id: number;
  name: string;
};

export type ConfigImportLocalCredentials =
  | { status: "loading" }
  | { status: "error"; message: string }
  | { status: "ready"; list: ConfigImportLocalCredential[] };

type ConfigImportCredentialBindingsProps = {
  references: ComposedCredentialReference[];
  choices: Readonly<Record<string, string>>;
  credentials: ConfigImportLocalCredentials;
  /** Every reference has a compatible choice, and the current preview does not already reflect them. */
  canPreview: boolean;
  /** The choices were sent with the current (loaded, loading or failed) preview; any change discards it. */
  applied: boolean;
  disabled: boolean;
  onChoiceChange: (foreignId: number, value: string) => void;
  onRetryLoad: () => void;
  onPreview: () => void;
};

export function ConfigImportCredentialBindings({
  references,
  choices,
  credentials,
  canPreview,
  applied,
  disabled,
  onChoiceChange,
  onRetryLoad,
  onPreview,
}: ConfigImportCredentialBindingsProps) {
  const { t } = useTranslation();
  const ready = credentials.status === "ready";
  const empty = ready && credentials.list.length === 0;

  return (
    <section className="space-y-3 rounded-md border border-border/70 p-3" aria-labelledby="config-import-bindings-title">
      <div className="space-y-1">
        <h3 id="config-import-bindings-title" className="text-sm font-semibold">{t("configImportBindings.title")}</h3>
        <p className="text-xs text-muted-foreground">{t("configImportBindings.description")}</p>
      </div>

      {credentials.status === "loading" ? (
        <p className="flex items-center gap-2 text-xs text-muted-foreground" role="status">
          <Loader2 className="size-3.5 animate-spin" aria-hidden />
          {t("configImportBindings.loading")}
        </p>
      ) : null}
      {credentials.status === "error" ? (
        <InlineAlert tone="critical" title={t("configImportBindings.loadFailed")}>
          <p className="break-words">{credentials.message}</p>
          <Button type="button" variant="outline" size="sm" className="mt-2" onClick={onRetryLoad} disabled={disabled}>
            {t("configImportBindings.retryLoad")}
          </Button>
        </InlineAlert>
      ) : null}
      {empty ? (
        <InlineAlert tone="warning" live={false}>
          <p>{t("configImportBindings.none")}</p>
          <Link className="mt-1 inline-block text-xs font-medium text-primary underline underline-offset-4" to="/app/credentials">
            {t("configImportBindings.openCredentials")}
          </Link>
        </InlineAlert>
      ) : null}

      <ul className="space-y-3">
        {references.map((reference) => {
          const key = String(reference.foreignId);
          const selectId = `config-import-binding-${key}`;
          const usesId = `${selectId}-uses`;
          const visibleUses = reference.uses.slice(0, MAX_VISIBLE_USES);
          const hiddenUses = reference.uses.length - visibleUses.length;
          return (
            <li key={key} className="grid gap-1.5 sm:grid-cols-[minmax(0,1fr)_minmax(0,16rem)] sm:items-start sm:gap-3">
              <div className="min-w-0">
                <label htmlFor={selectId} className="text-sm font-medium">
                  {t("configImportBindings.foreignCredential", { id: reference.foreignId })}
                </label>
                <div id={usesId} className="text-xs text-muted-foreground">
                  <p>{t("configImportBindings.useCount", { count: reference.uses.length })}</p>
                  <ul className="mt-0.5 space-y-0.5">
                    {visibleUses.map((use, position) => (
                      <li key={`${use.taskIndex}:${use.sourceId}:${position}`} className="break-words">
                        {use.taskName
                          ? t("configImportBindings.use", { task: use.taskName, source: use.sourceId, database: use.database })
                          : t("configImportBindings.useUnnamedTask", { index: use.taskIndex, source: use.sourceId, database: use.database })}
                      </li>
                    ))}
                  </ul>
                  {hiddenUses > 0 ? <p>{t("configImportBindings.usesTruncated", { count: hiddenUses })}</p> : null}
                </div>
              </div>
              <Select
                id={selectId}
                aria-describedby={usesId}
                value={choices[key] ?? ""}
                disabled={disabled || !ready || empty}
                onChange={(event) => onChoiceChange(reference.foreignId, event.target.value)}
              >
                <option value="">{t("configImportBindings.choose")}</option>
                {ready
                  ? credentials.list.map((credential) => (
                    <option key={credential.id} value={String(credential.id)}>
                      {t("configImportBindings.optionLabel", { name: credential.name, id: credential.id })}
                    </option>
                  ))
                  : null}
              </Select>
            </li>
          );
        })}
      </ul>

      {applied ? (
        <p className="text-xs text-muted-foreground">{t("configImportBindings.changedAfterPreview")}</p>
      ) : (
        <div className="flex flex-wrap items-center justify-between gap-2">
          <p className="text-xs text-muted-foreground">{t("configImportBindings.pending")}</p>
          <Button type="button" size="sm" onClick={canPreview ? onPreview : undefined} disabled={disabled || !canPreview}>
            {t("configImportBindings.previewWithBindings")}
          </Button>
        </div>
      )}
    </section>
  );
}
