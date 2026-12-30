import { useCallback, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { AlertTriangle, ShieldAlert } from "lucide-react";
import { useAuth } from "@/context/auth-context.hooks";
import { Button } from "@/components/ui/button";
import { InlineAlert } from "@/components/ui/inline-alert";
import { formatTime } from "@/lib/date-utils";
import { cn, getErrorMessage } from "@/lib/utils";
import { createSettingsApi, type SecurityRiskItem, type SecurityRiskSummary, type SettingDef, type ResolvedSetting, type SettingsResponse } from "@/lib/api/settings-api";

const settingsApi = createSettingsApi();

const CATEGORY_ORDER = ["security", "node_monitor", "retention", "storage", "alert", "anomaly"];

const riskToneClasses: Record<SecurityRiskItem["severity"], string> = {
  info: "border-info/30 bg-info/10 text-[hsl(var(--info-text))]",
  warning: "border-warning/30 bg-warning/10 text-[hsl(var(--warning-text))]",
  critical: "border-destructive/30 bg-destructive/10 text-[hsl(var(--destructive-text))]",
};

const riskSeverityOrder: Record<SecurityRiskItem["severity"], number> = {
  critical: 0,
  warning: 1,
  info: 2,
};

function sortSecurityRiskItems(items: SecurityRiskItem[]): SecurityRiskItem[] {
  return items
    .map((item, index) => ({ item, index }))
    .sort((a, b) => {
      const severityDiff = riskSeverityOrder[a.item.severity] - riskSeverityOrder[b.item.severity];
      if (severityDiff !== 0) return severityDiff;
      const countDiff = b.item.count - a.item.count;
      if (countDiff !== 0) return countDiff;
      return a.index - b.index;
    })
    .map(({ item }) => item);
}

export function SystemTab() {
  const { token } = useAuth();
  return <SystemTabContent key={token ?? ""} />;
}

function SystemTabContent() {
  const { t } = useTranslation();
  const { token } = useAuth();
  const [definitions, setDefinitions] = useState<SettingDef[]>([]);
  const [values, setValues] = useState<Record<string, ResolvedSetting>>({});
  const [editValues, setEditValues] = useState<Record<string, string>>({});
  const [loading, setLoading] = useState(Boolean(token));
  const [settingsError, setSettingsError] = useState<string | null>(null);
  const [retryingSettings, setRetryingSettings] = useState(false);
  const [saving, setSaving] = useState(false);
  const [resetting, setResetting] = useState(false);
  const [message, setMessage] = useState<{ type: "success" | "error"; text: string } | null>(null);

  const [securityRisk, setSecurityRisk] = useState<SecurityRiskSummary | null>(null);
  const [securityRiskError, setSecurityRiskError] = useState<string | null>(null);

  const mountedRef = useRef(true);
  const settingsRequestIdRef = useRef(0);
  const settingsErrorRef = useRef<string | null>(null);
  const retryingSettingsRef = useRef(false);
  const writePendingRef = useRef(false);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      settingsRequestIdRef.current += 1;
      retryingSettingsRef.current = false;
      writePendingRef.current = false;
    };
  }, []);

  const updateSettingsError = useCallback((nextError: string | null) => {
    settingsErrorRef.current = nextError;
    setSettingsError(nextError);
  }, []);

  const applySettingsSuccess = useCallback((res: SettingsResponse) => {
    setDefinitions(res.definitions);
    setValues(res.values);
    const edits: Record<string, string> = {};
    for (const [key, val] of Object.entries(res.values)) {
      edits[key] = val.value;
    }
    setEditValues(edits);
    updateSettingsError(null);
  }, [updateSettingsError]);

  const loadSettings = useCallback((signal?: AbortSignal) => {
    if (!token) return;
    const requestId = ++settingsRequestIdRef.current;
    return Promise.allSettled([
      settingsApi.getSettings(token),
      settingsApi.getSecurityRiskSummary(token),
    ]).then(([settingsResult, riskResult]) => {
      if (signal?.aborted || !mountedRef.current) return;
      if (settingsRequestIdRef.current === requestId) {
        if (settingsResult.status === "fulfilled") {
          applySettingsSuccess(settingsResult.value);
        } else {
          updateSettingsError(getErrorMessage(settingsResult.reason));
        }
      }
      if (riskResult.status === "fulfilled") {
        setSecurityRisk(riskResult.value);
        setSecurityRiskError(null);
      } else {
        setSecurityRisk(null);
        setSecurityRiskError(getErrorMessage(riskResult.reason));
      }
      setLoading(false);
    });
  }, [applySettingsSuccess, token, updateSettingsError]);

  const retryLoadSettings = useCallback(async () => {
    if (!token || retryingSettingsRef.current || writePendingRef.current) return;
    retryingSettingsRef.current = true;
    setRetryingSettings(true);
    const requestId = ++settingsRequestIdRef.current;
    try {
      const res = await settingsApi.getSettings(token);
      if (!mountedRef.current || settingsRequestIdRef.current !== requestId) return;
      applySettingsSuccess(res);
    } catch (err: unknown) {
      if (!mountedRef.current || settingsRequestIdRef.current !== requestId) return;
      updateSettingsError(getErrorMessage(err));
    } finally {
      if (settingsRequestIdRef.current === requestId) {
        retryingSettingsRef.current = false;
        if (mountedRef.current) {
          setRetryingSettings(false);
        }
      }
    }
  }, [applySettingsSuccess, token, updateSettingsError]);

  useEffect(() => {
    const controller = new AbortController();
    void loadSettings(controller.signal);
    return () => controller.abort();
  }, [loadSettings]);

  const handleSave = async () => {
    if (!token || writePendingRef.current || retryingSettingsRef.current || settingsErrorRef.current !== null) return;
    setMessage(null);
    const changes: Record<string, string> = {};
    for (const [key, val] of Object.entries(editValues)) {
      if (values[key]?.value !== val) {
        changes[key] = val;
      }
    }
    if (Object.keys(changes).length === 0) {
      setMessage({ type: "success", text: t("settings.system.noChanges") });
      return;
    }
    writePendingRef.current = true;
    setSaving(true);
    try {
      await settingsApi.updateSettings(token, changes);
      if (!mountedRef.current) return;
      setMessage({ type: "success", text: t("settings.system.saved") });
      await loadSettings();
    } catch (err: unknown) {
      if (!mountedRef.current) return;
      const msg = err instanceof Error ? err.message : t("common.operationFailed");
      setMessage({ type: "error", text: msg });
    } finally {
      writePendingRef.current = false;
      if (mountedRef.current) {
        setSaving(false);
      }
    }
  };

  const handleReset = async (key: string) => {
    if (!token || writePendingRef.current || retryingSettingsRef.current || settingsErrorRef.current !== null) return;
    writePendingRef.current = true;
    setResetting(true);
    try {
      await settingsApi.resetSetting(token, key);
      if (!mountedRef.current) return;
      await loadSettings();
    } catch { /* ignore */ } finally {
      writePendingRef.current = false;
      if (mountedRef.current) {
        setResetting(false);
      }
    }
  };

  if (loading) {
    return <div className="py-8 text-center text-muted-foreground">{t("common.loading")}</div>;
  }

  const controlsDisabled = Boolean(settingsError) || retryingSettings || saving || resetting;
  const grouped = CATEGORY_ORDER.map((cat) => ({
    category: cat,
    items: definitions.filter((d) => d.category === cat),
  })).filter((g) => g.items.length > 0);
  const sortedSecurityRiskItems = securityRisk ? sortSecurityRiskItems(securityRisk.items) : [];
  const securityRiskGeneratedAtText = securityRisk?.generatedAt ? formatTime(securityRisk.generatedAt) : null;

  const categoryLabels: Record<string, string> = {
    security: t("settings.system.catSecurity"),
    node_monitor: t("settings.system.catNodeMonitor"),
    retention: t("settings.system.catRetention"),
    storage: t("settings.system.catStorage"),
    alert: t("settings.system.catAlert"),
    anomaly: t("anomaly.settings.sectionTitle"),
  };

  const sourceBadge = (source: string) => {
    const colors: Record<string, string> = {
      db: "bg-info/10 text-[hsl(var(--info-text))]",
      env: "bg-warning/10 text-[hsl(var(--warning-text))]",
      default: "bg-muted text-foreground/85",
    };
    return (
      <span className={cn("rounded px-1.5 py-0.5 text-micro font-medium uppercase", colors[source] || colors.default)}>
        {source}
      </span>
    );
  };

  return (
    <div className="space-y-6 max-w-3xl">
      <h2 className="text-lg font-semibold">{t("settings.system.title")}</h2>

      <section
        aria-labelledby="security-risk-summary-title"
        className="rounded-lg border border-border bg-card shadow-sm p-5 space-y-4"
      >
        <div className="flex items-start gap-3">
          <span className="mt-0.5 rounded-full bg-warning/10 p-2 text-[hsl(var(--warning-text))]">
            <ShieldAlert className="size-4" aria-hidden />
          </span>
          <div className="space-y-1">
            <h3 id="security-risk-summary-title" className="text-sm font-semibold">
              {t("settings.system.securityRisk.title")}
            </h3>
            <p className="text-xs text-muted-foreground">
              {t("settings.system.securityRisk.description")}
            </p>
          </div>
        </div>

        {securityRiskError ? (
          <p className="rounded-md border border-destructive/30 bg-destructive/5 px-3 py-2 text-sm text-[hsl(var(--destructive-text))]" role="status">
            {t("settings.system.securityRisk.loadFailed")}: {securityRiskError}
          </p>
        ) : null}

        {securityRisk ? (
          <>
            <p className="text-xs text-muted-foreground" role="status">
              {t("settings.system.securityRisk.summary", {
                total: securityRisk.summary.totalRisks,
                categories: securityRisk.summary.categories,
              })}
              {securityRiskGeneratedAtText ? ` · ${t("settings.system.securityRisk.generatedAt", { time: securityRiskGeneratedAtText })}` : null}
            </p>
            <div className="grid gap-3 md:grid-cols-2">
              {sortedSecurityRiskItems.map((item) => (
                <article key={item.code} className="rounded-md border border-border bg-background/60 p-3 space-y-2">
                  <div className="flex items-start justify-between gap-3">
                    <div>
                      <h4 className="text-sm font-medium">
                        {t(`settings.system.securityRisk.items.${item.code}.title`, { defaultValue: item.title })}
                      </h4>
                      <p className="mt-1 text-xs text-muted-foreground">
                        {t(`settings.system.securityRisk.items.${item.code}.description`, { defaultValue: item.description })}
                      </p>
                    </div>
                    <span className={cn("shrink-0 rounded-full border px-2 py-0.5 text-xs font-medium", riskToneClasses[item.severity])}>
                      {t("settings.system.securityRisk.count", { count: item.count })}
                    </span>
                  </div>
                  {item.examples.length > 0 ? (
                    <ul className="space-y-1 text-xs text-muted-foreground" aria-label={t("settings.system.securityRisk.examplesLabel")}>
                      {item.examples.map((example) => (
                        <li key={example} className="truncate">{example}</li>
                      ))}
                    </ul>
                  ) : (
                    <p className="text-xs text-muted-foreground">{t("settings.system.securityRisk.noExamples")}</p>
                  )}
                </article>
              ))}
            </div>
          </>
        ) : null}
      </section>

      {settingsError ? (
        <InlineAlert tone="critical" title={t("settings.system.loadFailed")}>
          <div className="flex flex-wrap items-center gap-3 pt-1">
            <span>{settingsError}</span>
            <Button
              type="button"
              size="sm"
              variant="outline"
              onClick={() => void retryLoadSettings()}
              disabled={retryingSettings || saving || resetting}
            >
              {t("common.retry")}
            </Button>
          </div>
        </InlineAlert>
      ) : null}

      {grouped.map(({ category, items }) => (
        <div key={category} className="rounded-lg border border-border bg-card shadow-sm p-5 space-y-4">
          <h3 className="text-sm font-semibold">{categoryLabels[category] || category}</h3>
          {items.map((def) => {
            const resolved = values[def.key];
            return (
              <div key={def.key} className="flex items-center gap-4">
                <div className="flex-1 min-w-0">
                  <div className="flex items-center gap-2">
                    <p className="text-sm font-medium truncate">{def.description}</p>
                    {def.requiresRestart && (
                      <span className="inline-flex items-center gap-0.5 text-micro text-[hsl(var(--warning-text))]" title={t("settings.system.requiresRestart")}>
                        <AlertTriangle className="size-3" aria-hidden />
                        {t("settings.system.restart")}
                      </span>
                    )}
                  </div>
                  <div className="flex items-center gap-2 mt-0.5">
                    <code className="text-mini text-muted-foreground">{def.key}</code>
                    {resolved && sourceBadge(resolved.source)}
                  </div>
                </div>
                <div className="flex items-center gap-2 shrink-0">
                  {def.type === "bool" ? (
                    <select
                      id={def.key}
                      aria-label={def.description}
                      disabled={controlsDisabled}
                      className="h-8 rounded-md border border-input bg-background px-2 text-sm w-24 disabled:cursor-not-allowed disabled:opacity-50"
                      value={editValues[def.key] || ""}
                      onChange={(e) => {
                        if (controlsDisabled) return;
                        setEditValues((prev) => ({ ...prev, [def.key]: e.target.value }));
                      }}
                    >
                      <option value="true">{t("common.enabled")}</option>
                      <option value="false">{t("common.disabled")}</option>
                    </select>
                  ) : (
                    <input
                      id={def.key}
                      aria-label={def.description}
                      disabled={controlsDisabled}
                      className="h-8 w-28 rounded-md border border-input bg-background px-2 text-sm disabled:cursor-not-allowed disabled:opacity-50"
                      value={editValues[def.key] || ""}
                      onChange={(e) => {
                        if (controlsDisabled) return;
                        setEditValues((prev) => ({ ...prev, [def.key]: e.target.value }));
                      }}
                    />
                  )}
                  {resolved?.source === "db" && (
                    <Button
                      type="button"
                      variant="ghost"
                      size="sm"
                      className="h-8 text-xs"
                      disabled={controlsDisabled}
                      onClick={() => void handleReset(def.key)}
                    >
                      {t("settings.system.reset")}
                    </Button>
                  )}
                </div>
              </div>
            );
          })}
        </div>
      ))}

      {message && (
        <p className={cn("text-sm", message.type === "error" ? "text-[hsl(var(--destructive-text))]" : "text-[hsl(var(--success-text))]")}>
          {message.text}
        </p>
      )}

      {grouped.length > 0 ? (
        <Button type="button" onClick={() => void handleSave()} disabled={controlsDisabled}>
          {saving ? t("common.loading") : t("common.save")}
        </Button>
      ) : null}
    </div>
  );
}
