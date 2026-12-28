import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { Shield } from "lucide-react";
import { toast } from "@/components/ui/toast-sonner";
import { FormDialog, type DialogCloseAutoFocus } from "@/components/ui/form-dialog";
import { Input } from "@/components/ui/input";
import { Select } from "@/components/ui/select";
import { useAuth } from "@/context/auth-context.hooks";
import { ApiError, getAuthSessionGeneration, isAuthTransitionActive } from "@/lib/api/core";
import {
  createCredentialsApi,
  type AppCredential,
  type AppCredentialInput,
  type ConfigField,
  type ProfileSchema,
} from "@/lib/api/credentials";
import { getErrorMessage } from "@/lib/utils";
import { useConfirm } from "@/hooks/use-confirm";
import { InlineAlert } from "@/components/ui/inline-alert";
import { Button } from "@/components/ui/button";

type CredentialEditorDialogProps = {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  editingCredential?: AppCredential | null;
  onSaved: () => void;
  onCloseAutoFocus?: DialogCloseAutoFocus;
};

export function CredentialEditorDialog(props: CredentialEditorDialogProps) {
  return <CredentialEditorSession key={`${props.open}:${props.editingCredential?.id}`} {...props} />;
}

function CredentialEditorSession({
  open,
  onOpenChange,
  editingCredential,
  onSaved,
  onCloseAutoFocus,
}: CredentialEditorDialogProps) {
  const { t } = useTranslation();
  const { token, role, authTransitioning } = useAuth();
  const mountedRef = useRef(false);
  const savingRef = useRef(false);
  const unknownRef = useRef(false);
  const recoveryReadRef = useRef<AbortController | null>(null);
  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => { mountedRef.current = false; recoveryReadRef.current?.abort(); };
  }, []);

  const [profiles, setProfiles] = useState<ProfileSchema[]>([]);
  const [loadingProfiles, setLoadingProfiles] = useState(open && Boolean(token));
  const [selectedProfileId, setSelectedProfileId] = useState(editingCredential?.type ?? "");
  const [saving, setSaving] = useState(false);
  const [profileError, setProfileError] = useState(false);
  const [reload, setReload] = useState(0);
  const [saveError, setSaveError] = useState<string | null>(null);
  const [unknown, setUnknown] = useState<{ id?: number; name: string; status: "idle" | "loading" | "error" | "ready"; matches: AppCredential[] } | null>(null);
  const { confirm, dialog } = useConfirm();

  const [name, setName] = useState(editingCredential?.name ?? "");
  const [description, setDescription] = useState(editingCredential?.description ?? "");
  const [fieldValues, setFieldValues] = useState<Record<string, string>>(() =>
    Object.fromEntries(Object.entries(editingCredential?.config ?? {}).map(([key, value]) => [key, value ?? ""])),
  );

  const isEditing = Boolean(editingCredential);

  // Fetch profiles when dialog opens
  useEffect(() => {
    if (!open || !token) return;
    const controller = new AbortController();
    const { signal } = controller;
    createCredentialsApi().listProfiles(token, signal)
      .then((data) => { if (!signal.aborted) setProfiles(data); })
      .catch(() => { if (!signal.aborted) setProfileError(true); })
      .finally(() => { if (!signal.aborted) setLoadingProfiles(false); });
    return () => controller.abort();
  }, [open, token, reload]);

  const selectedProfile = useMemo(
    () => profiles.find((p) => p.credentialType === selectedProfileId) ?? null,
    [profiles, selectedProfileId],
  );

  const profileOptions = useMemo(() => {
    const nonDocker = profiles.filter((p) => !p.isDocker);
    const docker = profiles.filter((p) => p.isDocker);
    return { nonDocker, docker };
  }, [profiles]);

  const handleProfileChange = (value: string) => {
    setSelectedProfileId(value);
    if (!isEditing) {
      setFieldValues({});
    }
  };

  const handleFieldChange = (key: string, value: string) => {
    setFieldValues((prev) => ({ ...prev, [key]: value }));
  };

  const handleSubmit = async () => {
    if (!token || role !== "admin" || authTransitioning || isAuthTransitionActive() || savingRef.current || unknownRef.current) return;
    if (!name.trim()) {
      toast.error(t("credentials.validation.nameRequired"));
      return;
    }
    if (!selectedProfileId) {
      toast.error(t("credentials.validation.typeRequired"));
      return;
    }

    const profile = selectedProfile;
    if (!profile) {
      toast.error(t("credentials.validation.invalidProfile"));
      return;
    }

    // Validate required fields
    for (const field of profile.configSchema) {
      if (field.required && !fieldValues[field.key]?.trim()) {
        // For password on edit, allow empty (means preserve)
        if (field.type === "password" && isEditing) continue;
        toast.error(
          t("credentials.validation.fieldRequired", { field: field.label }),
        );
        return;
      }
    }

    // Validate container_name for docker types
    if (profile.isDocker && !fieldValues.container_name?.trim()) {
      toast.error(t("credentials.validation.containerNameRequired"));
      return;
    }

    const generation = getAuthSessionGeneration();
    const current = () => mountedRef.current && generation === getAuthSessionGeneration() && !isAuthTransitionActive();
    savingRef.current = true;
    if (editingCredential && (fieldValues.password?.trim() || ["host", "port", "user", "container_name"].some(
      (field) => (fieldValues[field]?.trim() ?? "") !== (editingCredential.config[field] ?? ""),
    ))) {
      const accepted = await confirm({
        title: t("accessRecovery.confirmCredential", { name: editingCredential.name }),
        description: t("accessRecovery.impact", {
          policies: editingCredential.referenceCount,
          sources: editingCredential.composedReferenceCount ?? t("common.unknown"),
        }),
        confirmText: t("common.save"),
      });
      if (!accepted || !current()) { savingRef.current = false; return; }
    }
    setSaveError(null);
    setSaving(true);
    try {
      const api = createCredentialsApi();
      const input: AppCredentialInput = {
        type: selectedProfileId,
        name: name.trim(),
        description: description.trim() || undefined,
        host: fieldValues.host?.trim() || undefined,
        port: fieldValues.port?.trim() || undefined,
        user: fieldValues.user?.trim() || undefined,
        password: fieldValues.password?.trim() || undefined,
        containerName: profile.isDocker
          ? fieldValues.container_name?.trim() || undefined
          : undefined,
      };

      if (isEditing && editingCredential) {
        await api.update(token, editingCredential.id, input);
      } else {
        await api.create(token, input);
      }
      if (!current()) return;
      toast.success(t(isEditing ? "credentials.updated" : "credentials.created"));
      onSaved();
      onOpenChange(false);
    } catch (error) {
      if (!current()) return;
      const status = error instanceof ApiError ? error.httpStatus ?? error.status : undefined;
      if (typeof status !== "number" || status < 400 || status >= 500 || status === 408) {
        unknownRef.current = true;
        setUnknown({ id: editingCredential?.id, name: name.trim(), status: "idle", matches: [] });
      } else {
        setSaveError(getErrorMessage(error));
      }
    } finally {
      savingRef.current = false;
      if (current()) setSaving(false);
    }
  };

  const checkUnknown = async () => {
    const target = unknown;
    if (!target || target.status === "loading" || !token || role !== "admin" || authTransitioning || isAuthTransitionActive()) return;
    const generation = getAuthSessionGeneration();
    const controller = new AbortController();
    recoveryReadRef.current = controller;
    const current = () => mountedRef.current && !controller.signal.aborted && generation === getAuthSessionGeneration() && !isAuthTransitionActive();
    setUnknown({ ...target, status: "loading", matches: [] });
    try {
      const rows = await createCredentialsApi().list(token, controller.signal, { strict: true });
      if (!current()) return;
      setUnknown({ ...target, status: "ready", matches: rows.filter((item) => target.id ? item.id === target.id : item.name === target.name) });
    } catch {
      if (current()) setUnknown({ ...target, status: "error", matches: [] });
    } finally {
      if (recoveryReadRef.current === controller) recoveryReadRef.current = null;
    }
  };

  const renderField = (field: ConfigField) => (
    <div key={field.key}>
      <label
        htmlFor={`credential-field-${field.key}`}
        className="mb-1 block text-sm font-medium"
      >
        {field.label}
        {field.required ? (
          <span className="ml-0.5 text-destructive" aria-hidden="true">
            *
          </span>
        ) : null}
      </label>
      <Input
        id={`credential-field-${field.key}`}
        type={field.type === "number" ? "number" : "text"}
        placeholder={field.placeholder ?? ""}
        value={fieldValues[field.key] ?? ""}
        onChange={(event) =>
          handleFieldChange(field.key, event.target.value)
        }
      />
    </div>
  );

  const renderPasswordField = (field: ConfigField) => (
    <div key={field.key}>
      <label
        htmlFor={`credential-field-${field.key}`}
        className="mb-1 block text-sm font-medium"
      >
        {field.label}
        {field.required ? (
          <span className="ml-0.5 text-destructive" aria-hidden="true">
            *
          </span>
        ) : null}
      </label>
      <Input
        id={`credential-field-${field.key}`}
        type="password"
        aria-describedby={isEditing ? `credential-password-impact-${field.key}` : undefined}
        placeholder={
          isEditing
            ? t("credentials.leaveEmptyToKeep")
            : (field.placeholder ?? "")
        }
        value={fieldValues[field.key] ?? ""}
        onChange={(event) =>
          handleFieldChange(field.key, event.target.value)
        }
      />
      {isEditing ? (
        <p id={`credential-password-impact-${field.key}`} className="mt-1 text-xs text-muted-foreground">
          {t("credentials.referencesPasswordImpact")}
        </p>
      ) : null}
    </div>
  );

  return (
    <FormDialog
      open={open}
      onOpenChange={(next) => {
        if (!next) recoveryReadRef.current?.abort();
        onOpenChange(next);
      }}
      onCloseAutoFocus={onCloseAutoFocus}
      size="sm"
      icon={<Shield className="size-5 text-primary" />}
      title={
        isEditing ? t("credentials.editTitle") : t("credentials.createTitle")
      }
      description={
        isEditing ? t("credentials.editDesc") : t("credentials.createDesc")
      }
      saving={saving || Boolean(dialog)}
      lockWhileSaving
      submitDisabled={loadingProfiles || !selectedProfile || Boolean(unknown)}
      onSubmit={handleSubmit}
      submitLabel={isEditing ? t("common.save") : t("common.create")}
    >
      {dialog}
      {saveError && <InlineAlert tone="critical">{saveError}</InlineAlert>}
      {unknown && <InlineAlert tone="warning" title={t("accessRecovery.writeUnknown")}>
        <p>{t("accessRecovery.credentialReadHint")}</p>
        <p>{t("accessRecovery.discardUnknown")}</p>
        <Button type="button" variant="outline" size="sm" disabled={unknown.status === "loading"} onClick={() => void checkUnknown()}>{t("accessRecovery.checkCredentials")}</Button>
        {unknown.status === "loading" && <p role="status">{t("common.loading")}</p>}
        {unknown.status === "error" && <p role="alert">{t("accessRecovery.readFailed")}</p>}
        {unknown.status === "ready" && <div>
          {!unknown.matches.length && <p>{t("accessRecovery.noCredentialMatch")}</p>}
          {unknown.matches.map((item) => <p key={item.id}>#{item.id} · {item.name} · {item.type} · {item.description || "—"}</p>)}
          <Button type="button" variant="outline" size="sm" onClick={() => { unknownRef.current = false; setUnknown(null); }}>{t("accessRecovery.resumeEditing")}</Button>
        </div>}
      </InlineAlert>}
      {loadingProfiles ? <p role="status">{t("common.loading")}</p> : profileError || !profiles.length || (isEditing && !selectedProfile) ? (
        <InlineAlert tone="warning" title={t(profileError ? "accessRecovery.profilesError" : "accessRecovery.noProfile")}>
          <Button type="button" variant="outline" size="sm" onClick={() => {
            setProfileError(false);
            setLoadingProfiles(true);
            setReload((value) => value + 1);
          }}>{t("common.retry")}</Button>
        </InlineAlert>
      ) : null}
      <fieldset disabled={saving} className="min-w-0 space-y-3">
      {/* Name */}
      <div>
        <label
          htmlFor="credential-name"
          className="mb-1 block text-sm font-medium"
        >
          {t("common.name")}
          <span className="ml-0.5 text-destructive" aria-hidden="true">
            *
          </span>
        </label>
        <Input
          id="credential-name"
          placeholder={t("credentials.namePlaceholder")}
          value={name}
          onChange={(event) => setName(event.target.value)}
        />
      </div>

      {/* Description */}
      <div>
        <label
          htmlFor="credential-description"
          className="mb-1 block text-sm font-medium"
        >
          {t("common.description")}
        </label>
        <Input
          id="credential-description"
          placeholder={t("credentials.descPlaceholder")}
          value={description}
          onChange={(event) => setDescription(event.target.value)}
        />
      </div>

      {/* Profile type selector */}
      <div>
        <label
          htmlFor="credential-type"
          className="mb-1 block text-sm font-medium"
        >
          {t("common.type")}
          <span className="ml-0.5 text-destructive" aria-hidden="true">
            *
          </span>
        </label>
        <Select
          id="credential-type"
          containerClassName="w-full"
          value={selectedProfileId}
          onChange={(event) => handleProfileChange(event.target.value)}
          disabled={loadingProfiles || isEditing}
        >
          <option value="">{t("credentials.selectType")}</option>
          {profileOptions.nonDocker.length > 0 && (
            <optgroup label={t("credentials.groupNonDocker")}>
              {profileOptions.nonDocker.map((p) => (
                <option key={p.id} value={p.credentialType}>
                  {p.name}
                </option>
              ))}
            </optgroup>
          )}
          {profileOptions.docker.length > 0 && (
            <optgroup label={t("credentials.groupDocker")}>
              {profileOptions.docker.map((p) => (
                <option key={p.id} value={p.credentialType}>
                  {p.name}
                </option>
              ))}
            </optgroup>
          )}
        </Select>
        {selectedProfile?.description && (
          <p className="mt-1 text-xs text-muted-foreground">
            {selectedProfile.description}
          </p>
        )}
      </div>

      {/* Dynamic config fields */}
      {selectedProfile?.configSchema?.map((field) =>
        field.type === "password"
          ? renderPasswordField(field)
          : renderField(field),
      )}
      </fieldset>
    </FormDialog>
  );
}
