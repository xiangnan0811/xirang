import { useEffect, useLayoutEffect, useRef, useState } from "react";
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
import {
  credentialFieldHintKey,
  credentialFieldLabel,
  credentialFieldPlaceholder,
  credentialTypeLabel,
  isPrimaryCredentialField,
} from "@/components/credential-editor-dialog.utils";

type CredentialEditorDialogProps = {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  editingCredential?: AppCredential | null;
  onSaved: () => void;
  onCloseAutoFocus?: DialogCloseAutoFocus;
  /** Type selected when creating; the user may still switch among `allowedTypes`. */
  initialType?: string;
  /** Limits which types can be created; a single entry locks the type. */
  allowedTypes?: readonly string[];
  /**
   * Called once with the server-confirmed credential after a create, before `onSaved`. Never called for
   * an unknown result, after closing, or once the identity changed.
   */
  onCreated?: (credential: AppCredential) => void;
  /** The single-database dump connects as an explicit account, although the type itself allows none. */
  requirePostgresUser?: boolean;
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
  initialType,
  allowedTypes,
  onCreated,
  requirePostgresUser = false,
}: CredentialEditorDialogProps) {
  const { t } = useTranslation();
  const { token, role, authTransitioning } = useAuth();
  const mountedRef = useRef(false);
  const savingRef = useRef(false);
  const unknownRef = useRef(false);
  const recoveryReadRef = useRef<AbortController | null>(null);
  // Latest identity, so a reply that arrives after losing admin access is dropped.
  const identityRef = useRef({ token, role });
  useLayoutEffect(() => {
    identityRef.current = { token, role };
  }, [token, role]);
  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => { mountedRef.current = false; recoveryReadRef.current?.abort(); };
  }, []);

  const [profiles, setProfiles] = useState<ProfileSchema[]>([]);
  const [loadingProfiles, setLoadingProfiles] = useState(open && Boolean(token));
  const [selectedProfileId, setSelectedProfileId] = useState(editingCredential?.type ?? initialType ?? "");
  const [saving, setSaving] = useState(false);
  const [profileError, setProfileError] = useState(false);
  const [reload, setReload] = useState(0);
  const [saveError, setSaveError] = useState<string | null>(null);
  const [unknown, setUnknown] = useState<{ id?: number; name: string; status: "idle" | "loading" | "error" | "ready"; matches: AppCredential[] } | null>(null);
  const { confirm, dialog } = useConfirm();

  const [name, setName] = useState(editingCredential?.name ?? "");
  const [description, setDescription] = useState(editingCredential?.description ?? "");
  // Kept per type: switching away and back restores what was typed, and no value reaches another type.
  const [valuesByType, setValuesByType] = useState<Record<string, Record<string, string>>>(() => editingCredential
    ? { [editingCredential.type]: Object.fromEntries(
      Object.entries(editingCredential.config).map(([key, value]) => [key, value ?? ""]),
    ) }
    : {});
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [moreOpen, setMoreOpen] = useState(Boolean(editingCredential?.description || editingCredential?.config.port));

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

  const selectedProfile = profiles.find((p) => p.credentialType === selectedProfileId) ?? null;

  const selectableProfiles = isEditing || !allowedTypes
    ? profiles
    : profiles.filter((p) => allowedTypes.includes(p.credentialType));
  const hostProfiles = selectableProfiles.filter((p) => !p.isDocker);
  const dockerProfiles = selectableProfiles.filter((p) => p.isDocker);
  const fieldValues = valuesByType[selectedProfileId] ?? {};
  const isRequired = (field: ConfigField) => field.required
    || (requirePostgresUser && field.key === "user" && ["postgres", "docker-postgres"].includes(selectedProfileId));

  const clearError = (key: string) => {
    setErrors((prev) => (prev[key] ? { ...prev, [key]: "" } : prev));
  };

  const handleProfileChange = (value: string) => {
    setSelectedProfileId(value);
    setErrors({});
  };

  const handleFieldChange = (key: string, value: string) => {
    setValuesByType((prev) => ({
      ...prev,
      [selectedProfileId]: { ...prev[selectedProfileId], [key]: value },
    }));
    clearError(key);
  };

  const handleSubmit = async () => {
    if (!token || role !== "admin" || authTransitioning || isAuthTransitionActive() || savingRef.current || unknownRef.current) return;
    const profile = selectedProfile;
    if (!profile) return;

    const nextErrors: Record<string, string> = {};
    if (!name.trim()) nextErrors.name = t("credentials.validation.nameRequired");
    for (const field of profile.configSchema) {
      if (!isRequired(field) || fieldValues[field.key]?.trim()) continue;
      // A blank password on edit keeps the stored one.
      if (field.type === "password" && isEditing) continue;
      nextErrors[field.key] = t("credentials.validation.fieldRequired", { field: credentialFieldLabel(field, t) });
    }
    setErrors(nextErrors);
    const firstError = ["name", ...profile.configSchema.map((field) => field.key)].find((key) => nextErrors[key]);
    if (firstError) {
      document.getElementById(firstError === "name" ? "credential-name" : `credential-field-${firstError}`)?.focus();
      return;
    }

    const generation = getAuthSessionGeneration();
    const current = () => mountedRef.current && generation === getAuthSessionGeneration() && !isAuthTransitionActive()
      && identityRef.current.token === token && identityRef.current.role === "admin";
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
        containerName: fieldValues.container_name?.trim() || undefined,
      };

      const saved = editingCredential
        ? await api.update(token, editingCredential.id, input)
        : await api.create(token, input);
      if (!current()) return;
      toast.success(t(isEditing ? "credentials.updated" : "credentials.created"));
      if (!isEditing) onCreated?.(saved);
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
    const current = () => mountedRef.current && !controller.signal.aborted && generation === getAuthSessionGeneration() && !isAuthTransitionActive()
      && identityRef.current.token === token && identityRef.current.role === "admin";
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

  const renderField = (field: ConfigField) => {
    const id = `credential-field-${field.key}`;
    const isPassword = field.type === "password";
    const hintKey = credentialFieldHintKey(field.key, selectedProfileId);
    const error = errors[field.key];
    const describedBy = [
      hintKey && `${id}-hint`,
      isPassword && isEditing && `credential-password-impact-${field.key}`,
      error && `${id}-error`,
    ].filter(Boolean).join(" ") || undefined;
    return (
      <div key={field.key}>
        <label htmlFor={id} className="mb-1 block text-sm font-medium">
          {credentialFieldLabel(field, t)}
          {isRequired(field) ? (
            <span className="ml-0.5 text-destructive" aria-hidden="true">
              *
            </span>
          ) : null}
        </label>
        <Input
          id={id}
          type={isPassword ? "password" : field.type === "number" ? "number" : "text"}
          autoComplete={isPassword ? "new-password" : "off"}
          aria-required={isRequired(field) || undefined}
          aria-invalid={error ? true : undefined}
          aria-describedby={describedBy}
          placeholder={isPassword && isEditing ? t("credentials.leaveEmptyToKeep") : credentialFieldPlaceholder(field, t)}
          value={fieldValues[field.key] ?? ""}
          onChange={(event) => handleFieldChange(field.key, event.target.value)}
        />
        {hintKey ? <p id={`${id}-hint`} className="mt-1 text-xs text-muted-foreground">{t(hintKey)}</p> : null}
        {isPassword && isEditing ? (
          <p id={`credential-password-impact-${field.key}`} className="mt-1 text-xs text-muted-foreground">
            {t("credentials.referencesPasswordImpact")}
          </p>
        ) : null}
        {error ? <p id={`${id}-error`} role="alert" className="mt-1 text-xs text-destructive">{error}</p> : null}
      </div>
    );
  };

  const configSchema = selectedProfile?.configSchema ?? [];
  const primaryFields = configSchema.filter((field) => isRequired(field) || isPrimaryCredentialField(field.key));
  const secondaryFields = configSchema.filter((field) => !primaryFields.includes(field));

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
      {loadingProfiles ? <p role="status">{t("common.loading")}</p> : profileError || !selectableProfiles.length || (isEditing && !selectedProfile) ? (
        <InlineAlert tone="warning" title={t(profileError ? "accessRecovery.profilesError" : "accessRecovery.noProfile")}>
          <Button type="button" variant="outline" size="sm" onClick={() => {
            setProfileError(false);
            setLoadingProfiles(true);
            setReload((value) => value + 1);
          }}>{t("common.retry")}</Button>
        </InlineAlert>
      ) : null}
      <fieldset disabled={saving} className="min-w-0 space-y-3">
        <div>
          <label htmlFor="credential-type" className="mb-1 block text-sm font-medium">
            {t("credentials.typeLabel")}
            <span className="ml-0.5 text-destructive" aria-hidden="true">
              *
            </span>
          </label>
          <Select
            id="credential-type"
            containerClassName="w-full"
            value={selectedProfileId}
            onChange={(event) => handleProfileChange(event.target.value)}
            disabled={loadingProfiles || isEditing || (selectedProfile !== null && selectableProfiles.length === 1)}
          >
            <option value="">{t("credentials.selectType")}</option>
            {hostProfiles.length > 0 && (
              <optgroup label={t("credentials.groupNonDocker")}>
                {hostProfiles.map((p) => (
                  <option key={p.id} value={p.credentialType}>
                    {credentialTypeLabel(p.credentialType, t) ?? p.name}
                  </option>
                ))}
              </optgroup>
            )}
            {dockerProfiles.length > 0 && (
              <optgroup label={t("credentials.groupDocker")}>
                {dockerProfiles.map((p) => (
                  <option key={p.id} value={p.credentialType}>
                    {credentialTypeLabel(p.credentialType, t) ?? p.name}
                  </option>
                ))}
              </optgroup>
            )}
          </Select>
        </div>

        <div>
          <label htmlFor="credential-name" className="mb-1 block text-sm font-medium">
            {t("common.name")}
            <span className="ml-0.5 text-destructive" aria-hidden="true">
              *
            </span>
          </label>
          <Input
            id="credential-name"
            placeholder={t("credentials.namePlaceholder")}
            value={name}
            aria-required
            aria-invalid={errors.name ? true : undefined}
            aria-describedby={errors.name ? "credential-name-error" : undefined}
            onChange={(event) => { setName(event.target.value); clearError("name"); }}
          />
          {errors.name ? (
            <p id="credential-name-error" role="alert" className="mt-1 text-xs text-destructive">{errors.name}</p>
          ) : null}
        </div>

        {primaryFields.map(renderField)}

        <details
          open={moreOpen}
          onToggle={(event) => setMoreOpen(event.currentTarget.open)}
          className="rounded-md border border-border/70 px-3"
        >
          <summary className="cursor-pointer py-2.5 text-sm font-medium focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring">
            {t("credentials.moreSettings")}
          </summary>
          <div className="space-y-3 pb-3">
            {secondaryFields.map(renderField)}
            <div>
              <label htmlFor="credential-description" className="mb-1 block text-sm font-medium">
                {t("common.description")}
              </label>
              <Input
                id="credential-description"
                placeholder={t("credentials.descPlaceholder")}
                value={description}
                onChange={(event) => setDescription(event.target.value)}
              />
            </div>
          </div>
        </details>
      </fieldset>
    </FormDialog>
  );
}
