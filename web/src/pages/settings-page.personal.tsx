import { useTranslation } from "react-i18next";
import { useTheme } from "@/context/theme-context.hooks";
import { useRefreshInterval } from "@/hooks/use-user-preferences";
import { setLanguage, type SupportedLanguage } from "@/i18n";

export function PersonalTab() {
  const { t, i18n } = useTranslation();
  const { theme, setTheme, density, setDensity, powerMode, setPowerMode } = useTheme();
  const [refreshInterval, setRefreshInterval] = useRefreshInterval();

  const selectClass = "h-9 rounded-md border border-input bg-background px-3 text-sm";

  return (
    <div className="space-y-6 max-w-2xl">
      <h2 className="text-lg font-semibold">{t("settings.personal.title")}</h2>

      <div className="rounded-lg border border-border bg-card shadow-sm p-5 space-y-6">
        {/* 主题 */}
        <div className="flex items-center justify-between gap-4">
          <label htmlFor="pref-theme" className="text-sm font-medium">{t("settings.personal.theme")}</label>
          <select id="pref-theme" className={selectClass} value={theme} onChange={(e) => setTheme(e.target.value as "light" | "dark")}>
            <option value="light">{t("settings.personal.themeLight")}</option>
            <option value="dark">{t("settings.personal.themeDark")}</option>
            <option value="system">{t("settings.personal.themeSystem")}</option>
          </select>
        </div>

        {/* 显示密度 */}
        <div className="flex items-center justify-between gap-4">
          <label htmlFor="pref-density" className="text-sm font-medium">{t("settings.personal.density")}</label>
          <select id="pref-density" className={selectClass} value={density} onChange={(e) => setDensity(e.target.value as "comfortable" | "compact")}>
            <option value="comfortable">{t("settings.personal.densityComfortable")}</option>
            <option value="compact">{t("settings.personal.densityCompact")}</option>
          </select>
        </div>

        {/* 省电模式 */}
        <div className="flex items-center justify-between gap-4">
          <div>
            <label htmlFor="pref-power-mode" className="text-sm font-medium">{t("settings.personal.powerMode")}</label>
            <p className="text-xs text-muted-foreground">{t("settings.personal.powerModeDesc")}</p>
          </div>
          <select id="pref-power-mode" className={selectClass} value={powerMode} onChange={(e) => setPowerMode(e.target.value as "normal" | "save")}>
            <option value="normal">{t("settings.personal.powerNormal")}</option>
            <option value="save">{t("settings.personal.powerSave")}</option>
          </select>
        </div>

        {/* 语言 */}
        <div className="flex items-center justify-between gap-4">
          <label htmlFor="pref-language" className="text-sm font-medium">{t("settings.personal.language")}</label>
          <select id="pref-language" className={selectClass} value={i18n.language} onChange={(e) => void setLanguage(e.target.value as SupportedLanguage)}>
            <option value="zh">中文</option>
            <option value="en">English</option>
          </select>
        </div>

        {/* 自动刷新间隔 */}
        <div className="flex items-center justify-between gap-4">
          <div>
            <label htmlFor="pref-refresh-interval" className="text-sm font-medium">{t("settings.personal.refreshInterval")}</label>
            <p className="text-xs text-muted-foreground">{t("settings.personal.refreshIntervalDesc")}</p>
          </div>
          <select id="pref-refresh-interval" className={selectClass} value={String(refreshInterval)} onChange={(e) => setRefreshInterval(e.target.value)}>
            <option value="0">{t("settings.personal.refreshOff")}</option>
            <option value="30">30s</option>
            <option value="60">60s</option>
            <option value="120">120s</option>
            <option value="300">300s</option>
          </select>
        </div>
      </div>
    </div>
  );
}
