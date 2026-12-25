import { useRef } from "react";
import { useTranslation } from "react-i18next";
import { Copy, Download } from "lucide-react";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogBody,
  DialogCloseButton,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { InlineAlert } from "@/components/ui/inline-alert";
import { LoadingState } from "@/components/ui/loading-state";
import { Textarea } from "@/components/ui/textarea";
import type { LogsDiagnosticController } from "./use-logs-diagnostic";

interface LogsDiagnosticDialogProps {
  diagnostic: LogsDiagnosticController;
  scopeLabel?: string;
  onCloseAutoFocus: (event: Event) => void;
}

export function LogsDiagnosticDialog({ diagnostic, scopeLabel, onCloseAutoFocus }: LogsDiagnosticDialogProps) {
  const { t } = useTranslation();
  const previewRef = useRef<HTMLTextAreaElement>(null);
  const { view } = diagnostic;

  const copy = async () => {
    if (await diagnostic.copy()) return;
    // Clipboard access needs HTTPS or localhost; leave the text selected for a manual copy.
    previewRef.current?.focus();
    previewRef.current?.select();
  };

  return (
    <Dialog open={diagnostic.open} onOpenChange={(open) => { if (!open) diagnostic.close(); }}>
      <DialogContent
        size="lg"
        className="flex flex-col overflow-hidden md:max-w-3xl"
        onCloseAutoFocus={onCloseAutoFocus}
      >
        <DialogHeader>
          <DialogTitle className="min-w-0 pr-8 break-words">
            {t("logs.diagnostic.title")}
            {scopeLabel ? ` · ${scopeLabel}` : null}
          </DialogTitle>
          <DialogDescription>{t("logs.diagnostic.description")}</DialogDescription>
          <DialogCloseButton className="right-2 top-2 p-2" />
        </DialogHeader>
        <DialogBody className="min-h-0 flex-1 overflow-y-auto">
          {view?.status === "loading" ? (
            <LoadingState title={t("logs.diagnostic.loading")} rows={4} />
          ) : view?.status === "failed" ? (
            <div className="flex flex-wrap items-center gap-3">
              <InlineAlert tone="critical" className="min-w-0 flex-1">
                {t(`logs.diagnostic.loadFailed.${view.kind}`)}
              </InlineAlert>
              <Button variant="outline" size="sm" onClick={diagnostic.retry}>
                {t("common.retry")}
              </Button>
            </div>
          ) : view ? (
            <Textarea
              ref={previewRef}
              readOnly
              spellCheck={false}
              aria-label={t("logs.diagnostic.previewLabel")}
              className="h-[60dvh] resize-none font-mono text-xs leading-relaxed sm:h-[55dvh]"
              value={view.text}
            />
          ) : null}
        </DialogBody>
        {view?.status === "ready" ? (
          <DialogFooter className="flex-wrap">
            <span className="mr-auto self-center text-xs text-muted-foreground">{t("logs.diagnostic.scrollHint")}</span>
            <Button variant="outline" size="sm" onClick={() => void copy()}>
              <Copy className="mr-1 size-3.5" aria-hidden="true" />
              {t("common.copy")}
            </Button>
            <Button size="sm" onClick={diagnostic.download}>
              <Download className="mr-1 size-3.5" aria-hidden="true" />
              {t("logs.diagnostic.download")}
            </Button>
          </DialogFooter>
        ) : null}
      </DialogContent>
    </Dialog>
  );
}
