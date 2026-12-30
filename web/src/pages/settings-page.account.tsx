import { useEffect, useState, type FormEvent } from "react";
import { useLocation, useNavigate } from "react-router-dom";
import { useTranslation } from "react-i18next";
import { ShieldCheck, ShieldOff } from "lucide-react";
import { useAuth } from "@/context/auth-context.hooks";
import type { AuthRole } from "@/context/auth-context.shared";
import { claimSecurityReturn, takeSecurityReturn } from "@/lib/security-return";
import { securityReturnPath } from "@/lib/step-up-prerequisite";
import { apiClient } from "@/lib/api/client";
import { Button } from "@/components/ui/button";
import { InlineAlert } from "@/components/ui/inline-alert";
import { Input } from "@/components/ui/input";
import { TOTPSetupDialog } from "@/components/totp-setup-dialog";
import { TOTPDisableDialog } from "@/components/totp-disable-dialog";
import { RecoveryCodesManager } from "@/components/recovery-codes-manager";
import { cn } from "@/lib/utils";

export function AccountTab() {
  const { t } = useTranslation();
  const location = useLocation();
  const navigate = useNavigate();
  const { token, username, role, userId, totpEnabled, authTransitioning, setTotpEnabled } = useAuth();
  const demoModeEnabled = import.meta.env.VITE_ENABLE_DEMO_MODE === "true" && !token;
  const displayUsername = username?.trim() || (demoModeEnabled ? t("appShell.demoUser") : t("common.unknown"));
  const effectiveRole = role ?? (demoModeEnabled ? "viewer" : null);
  const roleLabels: Record<AuthRole, string> = {
    admin: t("users.roles.admin"),
    operator: t("users.roles.operator"),
    viewer: t("users.roles.viewer"),
  };
  const displayRole = effectiveRole ? roleLabels[effectiveRole] : t("common.unknown");
  const navigationState: unknown = location.state;
  const securityReturnTo =
    navigationState !== null &&
    typeof navigationState === "object" &&
    "securityReturnTo" in navigationState
      ? navigationState.securityReturnTo
      : undefined;
  const returnTo = securityReturnPath(securityReturnTo);
  useEffect(() => claimSecurityReturn(returnTo, location.key), [returnTo, location.key]);
  const [totpSetupOpen, setTotpSetupOpen] = useState(false);
  const [totpDisableOpen, setTotpDisableOpen] = useState(false);
  const [currentPassword, setCurrentPassword] = useState("");
  const [newPassword, setNewPassword] = useState("");
  const [confirmPassword, setConfirmPassword] = useState("");
  const [passwordMsg, setPasswordMsg] = useState<{ type: "success" | "error"; text: string } | null>(null);
  const [loading, setLoading] = useState(false);

  const handleChangePassword = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (!token) return;
    setPasswordMsg(null);
    if (newPassword !== confirmPassword) {
      setPasswordMsg({ type: "error", text: t("settings.account.passwordMismatch") });
      return;
    }
    if (newPassword.length < 8) {
      setPasswordMsg({ type: "error", text: t("settings.account.passwordTooShort") });
      return;
    }
    setLoading(true);
    try {
      await apiClient.changePassword(token, currentPassword, newPassword);
      setPasswordMsg({ type: "success", text: t("settings.account.passwordChanged") });
      setCurrentPassword("");
      setNewPassword("");
      setConfirmPassword("");
    } catch (err: unknown) {
      const message = err instanceof Error ? err.message : t("common.operationFailed");
      setPasswordMsg({ type: "error", text: message });
    } finally {
      setLoading(false);
    }
  };

  return (
    <div className="space-y-8 max-w-2xl">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <h2 className="text-lg font-semibold">{t("settings.account.title")}</h2>
        {returnTo ? (
          <Button
            type="button"
            variant="outline"
            disabled={authTransitioning}
            onClick={() => {
              const exact = takeSecurityReturn(userId, role);
              navigate(exact ?? returnTo, { replace: exact !== null });
            }}
          >
            {t("stepUp.returnToOperation")}
          </Button>
        ) : null}
      </div>

      {/* 会话信息 */}
      <div className="rounded-lg border border-border bg-card shadow-sm p-5 space-y-2">
        <h3 className="text-sm font-medium">{t("settings.account.sessionInfo")}</h3>
        <div className="flex flex-wrap gap-4 text-sm text-muted-foreground">
          <span>{t("settings.account.username")}: <strong className="text-foreground">{displayUsername}</strong></span>
          <span>{t("settings.account.role")}: <strong className="text-foreground">{displayRole}</strong></span>
        </div>
      </div>

      {token ? (
        <>
          {/* 修改密码 */}
          <div className="rounded-lg border border-border bg-card shadow-sm p-5 space-y-4">
            <h3 className="text-sm font-medium">{t("settings.account.changePassword")}</h3>
            <form className="space-y-3 max-w-sm" onSubmit={handleChangePassword}>
              <div className="space-y-1.5">
                <label htmlFor="current-password" className="block text-sm font-medium text-foreground">
                  {t("settings.account.currentPassword")}
                </label>
                <Input
                  id="current-password"
                  name="current-password"
                  type="password"
                  className="bg-background"
                  placeholder={t("settings.account.currentPassword")}
                  value={currentPassword}
                  onChange={(e) => setCurrentPassword(e.target.value)}
                  autoComplete="current-password"
                />
              </div>
              <div className="space-y-1.5">
                <label htmlFor="new-password" className="block text-sm font-medium text-foreground">
                  {t("settings.account.newPassword")}
                </label>
                <Input
                  id="new-password"
                  name="new-password"
                  type="password"
                  className="bg-background"
                  placeholder={t("settings.account.newPassword")}
                  value={newPassword}
                  onChange={(e) => setNewPassword(e.target.value)}
                  autoComplete="new-password"
                />
              </div>
              <div className="space-y-1.5">
                <label htmlFor="confirm-password" className="block text-sm font-medium text-foreground">
                  {t("settings.account.confirmPassword")}
                </label>
                <Input
                  id="confirm-password"
                  name="confirm-password"
                  type="password"
                  className="bg-background"
                  placeholder={t("settings.account.confirmPassword")}
                  value={confirmPassword}
                  onChange={(e) => setConfirmPassword(e.target.value)}
                  autoComplete="new-password"
                />
              </div>
              {passwordMsg && (
                <p
                  role={passwordMsg.type === "error" ? "alert" : "status"}
                  className={cn(
                    "text-xs",
                    passwordMsg.type === "error" ? "text-[hsl(var(--destructive-text))]" : "text-[hsl(var(--success-text))]"
                  )}
                >
                  {passwordMsg.text}
                </p>
              )}
              <Button type="submit" loading={loading} disabled={!currentPassword || !newPassword}>
                {t("settings.account.changePasswordBtn")}
              </Button>
            </form>
          </div>

          {/* 2FA section */}
          <div className="min-w-0 rounded-lg border border-border bg-card shadow-sm p-5 space-y-3">
            <h3 className="text-sm font-medium">{t("settings.account.twoFactor")}</h3>
            <div className="flex min-w-0 flex-wrap items-center gap-3">
              {totpEnabled ? (
                <>
                  <span className="inline-flex items-center gap-1.5 rounded-md bg-success/15 px-2.5 py-1 text-sm font-medium">
                    <ShieldCheck className="size-4 text-success" aria-hidden="true" />
                    <span className="text-[hsl(var(--success-text))]">
                      {t("settings.account.twoFactorEnabled")}
                    </span>
                  </span>
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    onClick={() => setTotpDisableOpen(true)}
                  >
                    {t("settings.account.disableTwoFactor")}
                  </Button>
                </>
              ) : (
                <>
                  <span className="inline-flex items-center gap-1.5 rounded-md bg-muted px-2.5 py-1 text-sm text-muted-foreground">
                    <ShieldOff className="size-4" aria-hidden="true" />
                    {t("settings.account.twoFactorDisabled")}
                  </span>
                  <Button
                    type="button"
                    size="sm"
                    onClick={() => setTotpSetupOpen(true)}
                  >
                    {t("settings.account.enableTwoFactor")}
                  </Button>
                </>
              )}
            </div>
            {totpEnabled ? <RecoveryCodesManager /> : null}
          </div>

          <TOTPSetupDialog
            open={totpSetupOpen}
            onOpenChange={setTotpSetupOpen}
            token={token}
          />
          <TOTPDisableDialog
            open={totpDisableOpen}
            onOpenChange={setTotpDisableOpen}
            token={token}
            onSuccess={() => setTotpEnabled(false)}
          />
        </>
      ) : (
        <InlineAlert
          tone="info"
          title={demoModeEnabled ? t("login.demoTitle") : undefined}
        >
          {t("users.errorNotLoggedIn")}
        </InlineAlert>
      )}
    </div>
  );
}
