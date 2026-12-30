import { useEffect, useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { Shield, UserPlus, Users } from "lucide-react";
import { Button } from "@/components/ui/button";
import { EmptyState } from "@/components/ui/empty-state";
import { Input } from "@/components/ui/input";
import { LoadingState } from "@/components/ui/loading-state";
import { Select } from "@/components/ui/select";
import { toast } from "@/components/ui/toast-sonner";
import { useConfirm } from "@/hooks/use-confirm";
import { useAuth } from "@/context/auth-context.hooks";
import { apiClient } from "@/lib/api/client";
import {
  getAuthIdentitySnapshot,
  getAuthSessionGeneration,
  isAuthTransitionActive,
} from "@/lib/api/core";
import { getErrorMessage } from "@/lib/utils";
import type { UserRecord } from "@/types/domain";

type RoleType = UserRecord["role"];

const roleKeys: RoleType[] = ["admin", "operator", "viewer"];

export function UsersTab() {
  const { token, role } = useAuth();
  return <UsersTabContent key={`${token ?? ""}:${role}`} />;
}

function UsersTabContent() {
  const { t } = useTranslation();

  const roleOptions = roleKeys.map((key) => ({
    value: key,
    label: t(`users.roles.${key}`),
  }));

  const roleLabel = (role: RoleType) =>
    roleOptions.find((item) => item.value === role)?.label ?? role;
  const { confirm, dialog } = useConfirm();
  const { token, userId } = useAuth();

  const [users, setUsers] = useState<UserRecord[]>([]);
  const [loadingUsers, setLoadingUsers] = useState(Boolean(token));

  const [newUsername, setNewUsername] = useState("");
  const [newUserPassword, setNewUserPassword] = useState("");
  const [newUserRole, setNewUserRole] = useState<RoleType>("operator");
  const [creatingUser, setCreatingUser] = useState(false);

  const [roleDrafts, setRoleDrafts] = useState<Record<number, RoleType>>({});
  const [passwordDrafts, setPasswordDrafts] = useState<Record<number, string>>({});
  const [savingUserMap, setSavingUserMap] = useState<Record<number, boolean>>({});
  const [deletingUserMap, setDeletingUserMap] = useState<Record<number, boolean>>({});
  const mountedRef = useRef(true);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  const captureSession = () => {
    if (!token || isAuthTransitionActive()) return null;
    const snapshot = getAuthIdentitySnapshot();
    if (snapshot.token !== token || snapshot.role !== "admin") return null;
    const generation = getAuthSessionGeneration();
    return () => {
      if (!mountedRef.current || isAuthTransitionActive() || getAuthSessionGeneration() !== generation) {
        return false;
      }
      const current = getAuthIdentitySnapshot();
      return current.token === token && current.role === "admin";
    };
  };

  useEffect(() => {
    if (!token) return;
    const generation = getAuthSessionGeneration();
    const isCurrent = () => {
      if (isAuthTransitionActive() || getAuthSessionGeneration() !== generation) return false;
      const current = getAuthIdentitySnapshot();
      return current.token === token && current.role === "admin";
    };
    let cancelled = false;
    apiClient.getUsers(token)
      .then((rows) => {
        if (cancelled || !isCurrent()) return;
        setUsers(rows);
        setRoleDrafts(Object.fromEntries(rows.map((item) => [item.id, item.role])));
      })
      .catch((error: unknown) => {
        if (!cancelled && isCurrent()) toast.error(t("users.loadFailed", { error: getErrorMessage(error) }));
      })
      .finally(() => {
        if (!cancelled && isCurrent()) setLoadingUsers(false);
      });
    return () => { cancelled = true; };
  }, [t, token]);

  const sortedUsers = useMemo(() => {
    return [...users].sort((a, b) => a.id - b.id);
  }, [users]);

  const handleCreateUser = async () => {
    if (!token) {
      toast.error(t("users.errorNotLoggedIn"));
      return;
    }
    if (!newUsername.trim() || !newUserPassword.trim()) {
      toast.error(t("users.errorUsernamePasswordRequired"));
      return;
    }
    if (newUserPassword.trim().length < 12) {
      toast.error(t("users.errorPasswordTooShort"));
      return;
    }

    const isCurrent = captureSession();
    if (!isCurrent) return;

    setCreatingUser(true);
    try {
      const created = await apiClient.createUser(token, {
        username: newUsername.trim(),
        password: newUserPassword,
        role: newUserRole,
      });
      if (!isCurrent()) return;
      setUsers((prev) => [...prev, created]);
      setRoleDrafts((prev) => ({ ...prev, [created.id]: created.role }));
      setPasswordDrafts((prev) => ({ ...prev, [created.id]: "" }));
      setNewUsername("");
      setNewUserPassword("");
      setNewUserRole("operator");
      toast.success(t("users.createSuccess"));
    } catch (error) {
      if (isCurrent()) toast.error(t("users.createFailed", { error: getErrorMessage(error) }));
    } finally {
      if (isCurrent()) setCreatingUser(false);
    }
  };

  const handleUpdateUser = async (target: UserRecord) => {
    if (!token) {
      toast.error(t("users.errorNotLoggedIn"));
      return;
    }
    const isCurrent = captureSession();
    if (!isCurrent) return;

    const isSelf = userId === target.id;
    const roleValue = isSelf ? target.role : (roleDrafts[target.id] ?? target.role);
    const passwordValue = (passwordDrafts[target.id] ?? "").trim();

    if (roleValue !== target.role) {
      const confirmed = await confirm({
        title: t("settings.users.confirmRoleChangeTitle"),
        description: t(
          passwordValue
            ? "settings.users.confirmRoleChangeWithPasswordDesc"
            : "settings.users.confirmRoleChangeDesc",
          {
            username: target.username,
            id: target.id,
            fromRole: roleLabel(target.role),
            toRole: roleLabel(roleValue),
          },
        ),
        confirmText: t("settings.users.confirmRoleChangeAction"),
        cancelText: t("common.cancel"),
        tone: roleValue === "admin" || target.role === "admin" ? "destructive" : undefined,
      });
      if (!confirmed || !isCurrent()) return;
    }

    setSavingUserMap((prev) => ({ ...prev, [target.id]: true }));
    try {
      const updated = await apiClient.updateUser(token, target.id, {
        role: roleValue,
        password: passwordValue || undefined,
      });
      if (!isCurrent()) return;
      setUsers((prev) =>
        prev.map((item) => (item.id === target.id ? updated : item)),
      );
      setRoleDrafts((prev) => ({ ...prev, [target.id]: updated.role }));
      setPasswordDrafts((prev) => ({ ...prev, [target.id]: "" }));
      toast.success(t("users.updateSuccess"));
    } catch (error) {
      if (isCurrent()) toast.error(t("users.updateFailed", { error: getErrorMessage(error) }));
    } finally {
      if (isCurrent()) setSavingUserMap((prev) => ({ ...prev, [target.id]: false }));
    }
  };

  const handleDeleteUser = async (target: UserRecord) => {
    if (!token) {
      toast.error(t("users.errorNotLoggedIn"));
      return;
    }
    const isCurrent = captureSession();
    if (!isCurrent) return;

    const confirmed = await confirm({
      title: t("users.confirmDeleteTitle"),
      description: t("users.confirmDeleteDesc", { username: target.username }),
      confirmText: t("common.delete"),
      cancelText: t("common.cancel"),
      tone: "destructive",
    });
    if (!confirmed || !isCurrent()) return;

    setDeletingUserMap((prev) => ({ ...prev, [target.id]: true }));
    try {
      await apiClient.deleteUser(token, target.id);
      if (!isCurrent()) return;
      setUsers((prev) => prev.filter((item) => item.id !== target.id));
      toast.success(t("users.deleteSuccess"));
    } catch (error) {
      if (isCurrent()) toast.error(t("users.deleteFailed", { error: getErrorMessage(error) }));
    } finally {
      if (isCurrent()) setDeletingUserMap((prev) => ({ ...prev, [target.id]: false }));
    }
  };

  return (
    <div className="space-y-6 max-w-4xl">
      <h2 className="text-lg font-semibold flex items-center gap-2">
        <Users className="size-5" aria-hidden="true" />
        {t("users.userManagement")}
      </h2>

      <div className="rounded-lg border border-border bg-card shadow-sm p-5 space-y-4">
        <h3 className="text-sm font-medium flex items-center gap-2">
          <UserPlus className="size-4" aria-hidden="true" />
          {t("users.createUser")}
        </h3>
        <div className="grid gap-2 md:grid-cols-4">
          <Input
            placeholder={t("users.newUsername")}
            aria-label={t("users.newUsername")}
            value={newUsername}
            onChange={(event) => setNewUsername(event.target.value)}
          />
          <Input
            type="password"
            placeholder={t("users.initialPassword")}
            aria-label={t("users.initialPassword")}
            value={newUserPassword}
            onChange={(event) => setNewUserPassword(event.target.value)}
          />
          <Select
            aria-label={t("users.role")}
            value={newUserRole}
            onChange={(event) => setNewUserRole(event.target.value as RoleType)}
          >
            {roleOptions.map((item) => (
              <option key={item.value} value={item.value}>{item.label}</option>
            ))}
          </Select>
          <Button className="h-11 md:h-9" loading={creatingUser} onClick={handleCreateUser}>
            <UserPlus className="mr-2 size-4" aria-hidden="true" />
            {t("users.createUser")}
          </Button>
        </div>
      </div>

      {loadingUsers ? (
        <LoadingState description={t("users.loadingDesc")} />
      ) : sortedUsers.length === 0 ? (
        <EmptyState title={t("users.emptyTitle")} description={t("users.emptyDesc")} />
      ) : (
        <div className="space-y-2">
          {sortedUsers.map((item) => {
            const isSelf = userId === item.id;
            return (
              <div key={item.id} className="rounded-xl border border-border p-3">
                <div className="grid gap-2 md:grid-cols-[1fr_160px_1fr_auto] md:items-center">
                  <div>
                    <p className="font-medium">{item.username}</p>
                    <p className="text-xs text-muted-foreground">
                      ID: {item.id} · {roleLabel(item.role)}
                      {item.totpEnabled ? (
                        <span className="ml-1.5 inline-flex items-center gap-0.5 rounded bg-success/15 px-1.5 py-0.5 text-micro font-medium">
                          <Shield className="size-2.5 text-success" aria-hidden="true" />
                          <span className="text-[hsl(var(--success-text))]">2FA</span>
                        </span>
                      ) : null}
                    </p>
                  </div>
                  <Select
                    aria-label={t("users.roleForUser", { username: item.username })}
                    value={roleDrafts[item.id] ?? item.role}
                    onChange={(event) =>
                      setRoleDrafts((prev) => ({
                        ...prev,
                        [item.id]: event.target.value as RoleType,
                      }))
                    }
                    disabled={isSelf}
                  >
                    {roleOptions.map((one) => (
                      <option key={one.value} value={one.value}>{one.label}</option>
                    ))}
                  </Select>
                  <Input
                    type="password"
                    aria-label={t("users.passwordForUser", { username: item.username })}
                    value={passwordDrafts[item.id] ?? ""}
                    onChange={(event) =>
                      setPasswordDrafts((prev) => ({
                        ...prev,
                        [item.id]: event.target.value,
                      }))
                    }
                    placeholder={t("users.passwordKeepEmpty")}
                  />
                  <div className="flex justify-end gap-2">
                    <Button
                      size="sm"
                      variant="outline"
                      className="h-11 md:h-8"
                      loading={Boolean(savingUserMap[item.id])}
                      onClick={() => void handleUpdateUser(item)}
                    >
                      {t("common.save")}
                    </Button>
                    <Button
                      size="sm"
                      variant="destructive"
                      className="h-11 md:h-8"
                      disabled={isSelf}
                      loading={Boolean(deletingUserMap[item.id])}
                      onClick={() => void handleDeleteUser(item)}
                    >
                      {t("common.delete")}
                    </Button>
                  </div>
                </div>
              </div>
            );
          })}
        </div>
      )}

      {dialog}
    </div>
  );
}
