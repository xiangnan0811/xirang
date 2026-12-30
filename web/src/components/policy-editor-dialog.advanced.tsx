import type { Dispatch, ReactNode, SetStateAction } from "react";
import { useTranslation } from "react-i18next";
import { BandwidthScheduleEditor } from "@/components/bandwidth-schedule-editor";
import type { PolicyDraft } from "@/components/policy-editor-dialog";
import { Input } from "@/components/ui/input";
import { Select } from "@/components/ui/select";
import { Switch } from "@/components/ui/switch";
import { Textarea } from "@/components/ui/textarea";
import type { EscalationPolicy } from "@/types/domain";

function toBoundedInt(value: string, fallback: number, min: number, max: number): number {
  const parsed = Number.parseInt(value, 10);
  if (!Number.isFinite(parsed)) {
    return fallback;
  }
  return Math.min(max, Math.max(min, parsed));
}

type NumberFieldProps = {
  id: string;
  label: string;
  value: number;
  /** Used while the input holds no number. */
  fallback: number;
  min: number;
  max: number;
  onChange: (value: number) => void;
};

function NumberField({ id, label, value, fallback, min, max, onChange }: NumberFieldProps) {
  return (
    <div>
      <label htmlFor={id} className="mb-1 block text-sm font-medium">{label}</label>
      <Input
        id={id}
        type="number"
        min={min}
        max={max}
        value={value}
        onChange={(event) => onChange(toBoundedInt(event.target.value, fallback, min, max))}
      />
    </div>
  );
}

function Section({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section className="space-y-3 border-t border-border/50 pt-4 first:border-t-0 first:pt-0">
      <h3 className="text-sm font-semibold">{title}</h3>
      {children}
    </section>
  );
}

type PolicyAdvancedProps = {
  draft: PolicyDraft;
  setDraft: Dispatch<SetStateAction<PolicyDraft>>;
  fieldId: string;
  /** The built-in database export replaces a pre-backup hook. */
  builtinExport: boolean;
  escalationPolicies: EscalationPolicy[];
  escalationsReady: boolean;
  escalationsMessage: ReactNode;
};

/** Settings most policies never change, including retention fields that only affect older Restic tasks. */
export function PolicyAdvanced({
  draft,
  setDraft,
  fieldId,
  builtinExport,
  escalationPolicies,
  escalationsReady,
  escalationsMessage,
}: PolicyAdvancedProps) {
  const { t } = useTranslation();
  const update = (patch: Partial<PolicyDraft>) => setDraft((prev) => ({ ...prev, ...patch }));

  return (
    <div className="space-y-4 border-t border-border/40 px-3 py-4">
      <Section title={t("policyEditor.checksTitle")}>
        <div className="grid gap-3 md:grid-cols-2">
          <div>
            <div id="policy-verify-label" className="mb-1 text-sm font-medium">{t("policyEditor.backupVerify")}</div>
            <div className="flex h-10 items-center gap-2 rounded-md border border-border/60 px-3 text-sm">
              <Switch
                aria-labelledby="policy-verify-label"
                checked={draft.verifyEnabled}
                onCheckedChange={(checked) => update({ verifyEnabled: checked })}
              />
              <span className="text-muted-foreground">{draft.verifyEnabled ? t("common.enabled") : t("common.disabled")}</span>
            </div>
          </div>
          {draft.verifyEnabled ? (
            <NumberField
              id="policy-edit-sample-rate"
              label={t("policyEditor.sampleRate")}
              value={draft.verifySampleRate}
              fallback={10}
              min={1}
              max={100}
              onChange={(verifySampleRate) => update({ verifySampleRate })}
            />
          ) : null}
          <NumberField
            id="policy-edit-threshold"
            label={t("policyEditor.failureThreshold")}
            value={draft.criticalThreshold}
            fallback={2}
            min={1}
            max={10}
            onChange={(criticalThreshold) => update({ criticalThreshold })}
          />
        </div>
        <div>
          <label htmlFor="policy-edit-escalation" className="mb-1 block text-sm font-medium">
            {t("escalation.tabTitle")}
          </label>
          {escalationsMessage}
          <Select
            id="policy-edit-escalation"
            disabled={!escalationsReady}
            value={draft.escalationPolicyId == null ? "" : String(draft.escalationPolicyId)}
            onChange={(event) => update({ escalationPolicyId: event.target.value === "" ? null : Number(event.target.value) })}
          >
            <option value="">{t("policyRecovery.escalationNone")}</option>
            {draft.escalationPolicyId != null && !escalationPolicies.some((p) => p.id === draft.escalationPolicyId) ? (
              <option value={String(draft.escalationPolicyId)}>{t("policyRecovery.currentEscalation", { id: draft.escalationPolicyId })}</option>
            ) : null}
            {escalationPolicies.map((p) => (
              <option key={p.id} value={String(p.id)}>{p.name}</option>
            ))}
          </Select>
          {escalationsReady && escalationPolicies.length === 0 ? (
            <p className="mt-1 text-xs text-muted-foreground">{t("policyRecovery.escalationsEmpty")}</p>
          ) : null}
        </div>
      </Section>

      <Section title={t("policyEditor.scriptsTitle")}>
        <div>
          <label htmlFor="policy-edit-pre-hook" className="mb-1 block text-sm font-medium">{t("policyEditor.preHook")}</label>
          <Textarea
            id="policy-edit-pre-hook"
            className="min-h-16 font-mono text-xs"
            placeholder={builtinExport ? undefined : t("policyEditor.preHookPlaceholder")}
            value={draft.preHook ?? ""}
            readOnly={builtinExport}
            aria-describedby={builtinExport ? `${fieldId}-pre-hook-hint` : undefined}
            onChange={(event) => update({ preHook: event.target.value })}
          />
          {builtinExport ? (
            <p id={`${fieldId}-pre-hook-hint`} className="mt-1 text-xs text-muted-foreground">{t("policyEditor.preHookBuiltinHint")}</p>
          ) : null}
        </div>
        <div>
          <label htmlFor="policy-edit-post-hook" className="mb-1 block text-sm font-medium">{t("policyEditor.postHook")}</label>
          <Textarea
            id="policy-edit-post-hook"
            className="min-h-16 font-mono text-xs"
            placeholder={t("policyEditor.postHookPlaceholder")}
            value={draft.postHook ?? ""}
            aria-describedby={builtinExport ? `${fieldId}-post-hook-hint` : undefined}
            onChange={(event) => update({ postHook: event.target.value })}
          />
          {builtinExport ? (
            <p id={`${fieldId}-post-hook-hint`} className="mt-1 text-xs text-muted-foreground">{t("policyEditor.postHookBuiltinHint")}</p>
          ) : null}
        </div>
        <NumberField
          id="policy-edit-hook-timeout"
          label={t("policyEditor.hookTimeout")}
          value={draft.hookTimeoutSeconds ?? 300}
          fallback={300}
          min={1}
          max={3600}
          onChange={(hookTimeoutSeconds) => update({ hookTimeoutSeconds })}
        />
      </Section>

      <Section title={t("policyEditor.retryTitle")}>
        <div className="grid gap-3 md:grid-cols-2">
          <NumberField
            id="policy-edit-max-retries"
            label={t("policyEditor.maxRetries")}
            value={draft.maxRetries ?? 2}
            fallback={2}
            min={0}
            max={10}
            onChange={(maxRetries) => update({ maxRetries })}
          />
          <NumberField
            id="policy-edit-retry-base"
            label={t("policyEditor.retryBaseSeconds")}
            value={draft.retryBaseSeconds ?? 30}
            fallback={30}
            min={10}
            max={3600}
            onChange={(retryBaseSeconds) => update({ retryBaseSeconds })}
          />
        </div>
        {(draft.maxRetries ?? 0) > 0 ? (
          <p className="text-xs text-muted-foreground">
            {t("policyEditor.retryPreview")}
            {Array.from({ length: draft.maxRetries ?? 0 }, (_, i) => {
              const delay = (draft.retryBaseSeconds ?? 30) * Math.pow(2, i);
              return delay >= 60 ? `${(delay / 60).toFixed(1)}m` : `${delay}s`;
            }).join(" → ")}
          </p>
        ) : null}
        <BandwidthScheduleEditor
          value={draft.bandwidthSchedule ?? ""}
          onChange={(bandwidthSchedule) => update({ bandwidthSchedule })}
        />
      </Section>

      <Section title={t("policyEditor.slaTargets")}>
        <div className="grid gap-3 md:grid-cols-2">
          <NumberField
            id="policy-edit-rpo-minutes"
            label={t("policyEditor.rpoTarget")}
            value={draft.rpoMinutes ?? 0}
            fallback={0}
            min={0}
            max={10080}
            onChange={(rpoMinutes) => update({ rpoMinutes })}
          />
          <NumberField
            id="policy-edit-rto-minutes"
            label={t("policyEditor.rtoTarget")}
            value={draft.rtoMinutes ?? 0}
            fallback={0}
            min={0}
            max={10080}
            onChange={(rtoMinutes) => update({ rtoMinutes })}
          />
        </div>
        <p className="text-xs text-muted-foreground">{t("policyEditor.slaTargetsHint")}</p>
      </Section>

      <Section title={t("policyEditor.retentionTitle")}>
        <p className="text-xs text-muted-foreground">{t("policyEditor.retentionDaysHint")}</p>
        <fieldset className="min-w-0">
          <legend className="mb-1 text-sm font-medium">{t("policyEditor.retentionMode")}</legend>
          <div className="flex flex-wrap gap-x-4 gap-y-2">
            {(["simple", "gfs"] as const).map((mode) => (
              <label key={mode} className="flex min-h-10 cursor-pointer items-center gap-2 text-sm sm:min-h-0">
                <input
                  type="radio"
                  name={`${fieldId}-retention-mode`}
                  value={mode}
                  className="size-4 shrink-0 accent-primary dark:[color-scheme:dark]"
                  checked={draft.retentionMode === mode}
                  onChange={() => update({ retentionMode: mode })}
                />
                {t(mode === "simple" ? "policyEditor.retentionSimple" : "policyEditor.retentionGFS")}
              </label>
            ))}
          </div>
        </fieldset>
        {draft.retentionMode === "gfs" ? (
          <>
            <p className="text-xs text-muted-foreground">{t("policyEditor.retentionGFSHint")}</p>
            <div className="grid gap-3 md:grid-cols-2">
              {([
                ["keepDaily", "policy-edit-keep-daily", 365],
                ["keepWeekly", "policy-edit-keep-weekly", 104],
                ["keepMonthly", "policy-edit-keep-monthly", 120],
                ["keepYearly", "policy-edit-keep-yearly", 30],
              ] as const).map(([key, id, max]) => (
                <NumberField
                  key={key}
                  id={id}
                  label={t(`policyEditor.${key}`)}
                  value={draft[key] ?? 0}
                  fallback={0}
                  min={0}
                  max={max}
                  onChange={(value) => update({ [key]: value })}
                />
              ))}
            </div>
          </>
        ) : (
          <NumberField
            id="policy-edit-retention-days"
            label={t("policyEditor.retentionDays")}
            value={draft.retentionDays ?? 7}
            fallback={7}
            min={1}
            max={3650}
            onChange={(retentionDays) => update({ retentionDays })}
          />
        )}
      </Section>

      <p className="border-t border-border/50 pt-3 text-xs text-muted-foreground">{t("policyEditor.drill.unavailableDesc")}</p>
    </div>
  );
}
