import { lazy, Suspense } from "react";
import { Gauge } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Button, type ButtonProps } from "@/components/ui/button";
import {
  Dialog,
  DialogBody,
  DialogCloseButton,
  DialogContent,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog";
import { LoadingState } from "@/components/ui/loading-state";
import type { AuthContextValue } from "@/context/auth-context.shared";

const LazyProcessingCoveragePanel = lazy(() =>
  import("./processing-coverage-panel").then((module) => ({
    default: module.ProcessingCoveragePanel,
  }))
);

export type ProcessingCoverageRuntime = Pick<AuthContextValue, "token" | "role" | "ensureStepUpProof">;

/**
 * Admin entry to processing coverage. The panel and its requests load only
 * after the dialog opens.
 */
export function ProcessingCoverageDialog({
  runtime,
  variant = "ghost",
  className,
}: {
  runtime: ProcessingCoverageRuntime;
  variant?: ButtonProps["variant"];
  className?: string;
}) {
  const { t } = useTranslation();
  const title = t("backupAssets.adminProcessing.title");
  return (
    <Dialog>
      <DialogTrigger asChild>
        <Button type="button" variant={variant} size="sm" className={className}>
          <Gauge className="size-4" aria-hidden />
          {title}
        </Button>
      </DialogTrigger>
      <DialogContent size="lg" aria-label={title} aria-describedby={undefined}>
        <DialogHeader className="border-b border-border">
          <DialogTitle>{title}</DialogTitle>
          <DialogCloseButton aria-label={title} />
        </DialogHeader>
        <DialogBody className="max-h-[75dvh] overflow-y-auto p-0">
          <Suspense fallback={<LoadingState title={t("backupAssets.adminProcessing.loading")} rows={7} />}>
            <LazyProcessingCoveragePanel
              token={runtime.token}
              role={runtime.role}
              ensureStepUpProof={runtime.ensureStepUpProof}
            />
          </Suspense>
        </DialogBody>
      </DialogContent>
    </Dialog>
  );
}
