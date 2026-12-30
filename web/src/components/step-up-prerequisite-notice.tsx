import type { MouseEvent } from "react";
import { Link, useLocation } from "react-router-dom";
import { useTranslation } from "react-i18next";
import { useAuth } from "@/context/auth-context.hooks";
import { backupSecurityLocation } from "@/features/backup-assets/backup-security-location";
import {
  clearSecurityReturn,
  rememberSecurityReturn,
  stepUpReturnLocation,
  type StepUpReturnTarget,
} from "@/lib/security-return";
import { securityReturnPath } from "@/lib/step-up-prerequisite";
import { InlineAlert } from "@/components/ui/inline-alert";
import { Button } from "@/components/ui/button";

export function StepUpPrerequisiteNotice({ className, message, returnTarget }: {
  className?: string;
  message?: string;
  /** The exact node (on /app/nodes) or SSH key (on /app/ssh-keys) to come back to. */
  returnTarget?: StepUpReturnTarget;
}) {
  const { token, role, userId, totpEnabled, authTransitioning } = useAuth();
  const { pathname, search, hash } = useLocation();
  const { t } = useTranslation();
  if (!token || totpEnabled) return null;
  if (authTransitioning) {
    return <InlineAlert className={className}>{t("stepUp.authTransitioning")}</InlineAlert>;
  }
  const returnTo = securityReturnPath(pathname);
  const rememberLocation = (event: MouseEvent<HTMLAnchorElement>) => {
    // A new tab or window keeps this page open and starts without this tab's memory.
    if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    const target = returnTarget === undefined
      ? backupSecurityLocation(pathname, search, hash)
      : stepUpReturnLocation(pathname, returnTarget);
    if (target === null || returnTo === undefined) clearSecurityReturn();
    else rememberSecurityReturn({ target, returnTo, userId, role });
  };
  return (
    <InlineAlert tone="warning" className={className}>
      <p>{message ?? t("stepUp.prerequisiteNotice")}</p>
      <Button asChild size="sm" variant="outline" className="touch-target mt-2 min-h-11 lg:min-h-8">
        <Link
          to="/app/settings?tab=account"
          state={returnTo ? { securityReturnTo: returnTo } : undefined}
          onClick={rememberLocation}
        >
          {t("stepUp.enableTOTP")}
        </Link>
      </Button>
    </InlineAlert>
  );
}
