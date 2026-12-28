import { useState } from "react";
import { useTranslation } from "react-i18next";
import { Button } from "@/components/ui/button";
import { LoadingState } from "@/components/ui/loading-state";

interface SavedItem { id: number; name: string; enabled: boolean }

export function ReportSaveReview({ target, read, onContinue }: {
  target: { id?: number; name: string };
  read: () => Promise<SavedItem[]>;
  onContinue: () => void;
}) {
  const { t } = useTranslation();
  const [matches, setMatches] = useState<SavedItem[] | null>(null);
  const [loading, setLoading] = useState(false);
  const [failed, setFailed] = useState(false);
  const check = async () => {
    setLoading(true);
    setFailed(false);
    setMatches(null);
    try {
      const items = await read();
      setMatches(items.filter(item => target.id != null ? item.id === target.id : item.name === target.name));
    } catch {
      setFailed(true);
    } finally {
      setLoading(false);
    }
  };
  return (
    <div className="space-y-2 rounded-md border p-3 text-sm">
      <p role="alert">{t("reports.saveUnknown")}</p>
      {loading && <LoadingState rows={1} />}
      {failed && <p role="alert">{t("reports.loadFailed")}</p>}
      {matches && <div role="status">
        <p>{t("reports.checked", { name: target.name, count: matches.length })}</p>
        {matches.map(item => <p key={item.id} className="break-words">#{item.id} · {item.name} · {t(item.enabled ? "common.enabled" : "common.disabled")}</p>)}
        {target.id != null && matches.length === 0 && <p>{t("reports.missingTarget")}</p>}
      </div>}
      <div className="flex flex-wrap gap-2">
        <Button type="button" variant="outline" size="sm" disabled={loading} onClick={check}>{t("reports.checkSave")}</Button>
        {matches && (target.id == null || matches.length > 0) && (
          <Button type="button" variant="outline" size="sm" onClick={onContinue}>{t("reports.continueEditing")}</Button>
        )}
      </div>
    </div>
  );
}
