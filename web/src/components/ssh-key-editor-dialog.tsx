import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { KeyRound, Upload } from "lucide-react";
import { toast } from "@/components/ui/toast-sonner";
import { FormDialog, type DialogCloseAutoFocus } from "@/components/ui/form-dialog";
import { Input } from "@/components/ui/input";
import { Select } from "@/components/ui/select";
import { Switch } from "@/components/ui/switch";
import { Textarea } from "@/components/ui/textarea";
import { InlineAlert } from "@/components/ui/inline-alert";
import { StepUpPrerequisiteNotice } from "@/components/step-up-prerequisite-notice";
import { useDialogDraft } from "@/hooks/use-dialog-draft";
import { useDiscardGuard } from "@/hooks/use-discard-guard";
import { useAuth } from "@/context/auth-context.hooks";
import {
  parseSSHKeyType,
  type NewSSHKeyInput,
  type SSHKeyRecord,
} from "@/types/domain";
import {
  preserveSSHPurposeScope,
  retiredSSHPurposesIn,
  splitSSHPurposes,
  SSH_PURPOSE_GROUPS,
  unofferedSSHPurposesIn,
} from "@/lib/ssh-purpose-scope";
import { ApiError, getAuthSessionGeneration, isAuthTransitionActive, isStepUpRequiredError } from "@/lib/api/core";
import { STEP_UP_ACTIONS } from "@/lib/step-up-storage";
import {
  type SSHKeyReplacementOptions,
  SSHKeyReplacementProofError,
} from "@/lib/ssh-key-replacement";
import { StepUpPrerequisiteError } from "@/lib/step-up-prerequisite";

type SSHKeyDraft = NewSSHKeyInput & {
  id?: string;
};

const PRIVATE_KEY_LIMIT_BYTES = 128 * 1024;

// In form order: a refused submission focuses the first invalid field.
const FIELD_IDS = {
  name: "ssh-key-edit-name",
  username: "ssh-key-edit-username",
  allowedPurposes: "ssh-key-edit-purposes-restricted",
  allowedNodeIds: "ssh-key-edit-node-ids",
  privateKey: "ssh-key-edit-private-key",
};
type FieldKey = keyof typeof FIELD_IDS;
type FieldErrors = Partial<Record<FieldKey, string>>;

/** Content that can never be a usable private key; anything else is left to the service to parse. */
function privateKeyErrorKey(privateKey: string): string | null {
  const text = privateKey.trim();
  if (new TextEncoder().encode(text).length > PRIVATE_KEY_LIMIT_BYTES) return "sshKeys.validation.privateKeyTooLarge";
  if (/^(ssh-(rsa|dss|ed25519)|ecdsa-sha2-\S+|sk-\S+) /.test(text)) return "sshKeys.validation.publicKeyGiven";
  if (/^PuTTY-User-Key-File-/.test(text)) return "sshKeys.validation.puttyKeyGiven";
  return null;
}

const emptyDraft: SSHKeyDraft = {
  name: "",
  username: "",
  keyType: "auto",
  privateKey: "",
  disabled: false,
  expiresAt: "",
  allowedPurposes: "",
  allowedNodeIds: "",
  allowedNodeTags: "",
};

function toDraft(key: SSHKeyRecord): SSHKeyDraft {
  return {
    id: key.id,
    name: key.name,
    username: key.username,
    keyType: key.keyType,
    privateKey: "",
    disabled: key.disabled,
    expiresAt: key.expiresAt ?? "",
    allowedPurposes: key.allowedPurposes,
    allowedNodeIds: key.allowedNodeIds,
    allowedNodeTags: key.allowedNodeTags,
  };
}

type SSHKeyEditorDialogProps = {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  editingKey?: SSHKeyRecord | null;
  confirming?: boolean;
  onSave: (draft: SSHKeyDraft, options: SSHKeyReplacementOptions) => Promise<void>;
  onCloseAutoFocus?: DialogCloseAutoFocus;
};

export function SSHKeyEditorDialog(props: SSHKeyEditorDialogProps) {
  const { role, token, authTransitioning = false } = useAuth();
  const authGeneration = getAuthSessionGeneration();
  const sessionKey = [
    props.open ? "1" : "0",
    props.editingKey?.id ?? "",
    token ?? "",
    role ?? "",
    String(authGeneration),
    authTransitioning ? "1" : "0",
  ].join("|");
  return <SSHKeyEditorDialogSession key={sessionKey} {...props} />;
}

function SSHKeyEditorDialogSession({
  open,
  onOpenChange,
  editingKey,
  confirming,
  onSave,
  onCloseAutoFocus,
}: SSHKeyEditorDialogProps) {
  const { t } = useTranslation();
  const { totpEnabled, ensureStepUpProof } = useAuth();
  const [draft, setDraft] = useDialogDraft<SSHKeyDraft, SSHKeyRecord>(
    open,
    emptyDraft,
    editingKey,
    toDraft,
  );
  const [saving, setSaving] = useState(false);
  const [editorSaveDisabled, setEditorSaveDisabled] = useState(false);
  const [unknownWarning, setUnknownWarning] = useState<string | null>(null);
  const [determinateError, setDeterminateError] = useState<string | null>(null);
  const [prerequisiteError, setPrerequisiteError] = useState(false);
  const [fieldErrors, setFieldErrors] = useState<FieldErrors>({});
  // An empty list means "every purpose", so clearing the last checkbox must stay different from choosing no limit.
  const [purposesRestricted, setPurposesRestricted] = useState(() => splitSSHPurposes(editingKey?.allowedPurposes).length > 0);
  const focusFieldRef = useRef<FieldKey | null>(null);
  const feedbackRef = useRef<HTMLDivElement>(null);

  const baseline = editingKey ? toDraft(editingKey) : emptyDraft;
  const effectivePurposes = purposesRestricted ? preserveSSHPurposeScope(draft.allowedPurposes) : "";
  const dirty = open && !saving && !editorSaveDisabled && (
    effectivePurposes !== preserveSSHPurposeScope(baseline.allowedPurposes)
    || purposesRestricted !== (splitSSHPurposes(baseline.allowedPurposes).length > 0)
    || (Object.keys(baseline) as (keyof SSHKeyDraft)[]).some((field) => field !== "allowedPurposes" && draft[field] !== baseline[field])
  );
  const { requestLeave, dialog: discardDialog } = useDiscardGuard(dirty);

  // Focus runs after the shared dialog handed focus back to the submit button.
  useEffect(() => {
    const field = focusFieldRef.current;
    if (!field) return;
    focusFieldRef.current = null;
    const element = document.getElementById(FIELD_IDS[field]);
    element?.focus();
    element?.scrollIntoView?.({ block: "center" });
  }, [fieldErrors]);
  useEffect(() => {
    if (determinateError || unknownWarning || prerequisiteError) {
      feedbackRef.current?.scrollIntoView?.({ block: "center" });
    }
  }, [determinateError, unknownWarning, prerequisiteError]);

  const editField = <K extends keyof SSHKeyDraft>(field: K, value: SSHKeyDraft[K]) => {
    setDeterminateError(null);
    setDraft((prev) => ({ ...prev, [field]: value }));
    setFieldErrors((prev) => {
      if (!(field in prev)) return prev;
      const next = { ...prev };
      delete next[field as FieldKey];
      return next;
    });
  };

  const fileInputRef = useRef<HTMLInputElement>(null);
  const generationRef = useRef(0);
  const submitLockRef = useRef(false);
  const operationAbortRef = useRef<AbortController | null>(null);
  const fileReaderRef = useRef<FileReader | null>(null);
  const fileReaderGenerationRef = useRef(0);

  useLayoutEffect(() => {
    generationRef.current += 1;
    return () => {
      generationRef.current += 1;
      operationAbortRef.current?.abort();
      fileReaderRef.current?.abort();
      fileReaderRef.current = null;
    };
  }, []);

  // Synchronously revoke any pending FileReader so its completion cannot
  // mutate the draft. Bumping the reader generation invalidates the callback
  // even if abort() is not honoured before the load event fires.
  const invalidatePendingFileRead = () => {
    fileReaderGenerationRef.current += 1;
    fileReaderRef.current?.abort();
    fileReaderRef.current = null;
  };

  const handleOpenChange = (nextOpen: boolean) => {
    if (nextOpen) {
      onOpenChange(true);
      return;
    }
    void requestLeave(() => {
      operationAbortRef.current?.abort();
      invalidatePendingFileRead();
      onOpenChange(false);
    });
  };

  const isEditing = Boolean(draft.id);
  const hasCandidatePrivateKey = draft.privateKey.trim().length > 0;
  const showEarlyPrerequisite = isEditing && hasCandidatePrivateKey && totpEnabled === false;

  const handleFileUpload = (event: React.ChangeEvent<HTMLInputElement>) => {
    const file = event.target.files?.[0];
    if (!file) return;
    if (file.size > PRIVATE_KEY_LIMIT_BYTES) {
      toast.error(t("sshKeys.fileTooLarge", { limit: "128 KB" }));
      event.target.value = "";
      return;
    }
    fileReaderRef.current?.abort();
    const reader = new FileReader();
    fileReaderRef.current = reader;
    const readerGen = ++fileReaderGenerationRef.current;
    const localGen = generationRef.current;

    reader.onload = (e) => {
      if (
        fileReaderRef.current !== reader ||
        fileReaderGenerationRef.current !== readerGen ||
        generationRef.current !== localGen
      ) {
        return;
      }
      const content = e.target?.result;
      if (typeof content === "string") {
        editField("privateKey", content);
      }
    };
    reader.onerror = () => {
      if (
        fileReaderRef.current !== reader ||
        fileReaderGenerationRef.current !== readerGen ||
        generationRef.current !== localGen
      ) {
        return;
      }
      toast.error(t("sshKeys.fileReadFailed"));
    };
    reader.readAsText(file);
    // 重置 input 以便同一文件可再次选择
    event.target.value = "";
  };

  const validate = (): FieldErrors => {
    const errors: FieldErrors = {};
    if (!draft.name.trim()) errors.name = t("sshKeys.validation.nameRequired");
    if (!draft.username.trim()) errors.username = t("sshKeys.validation.usernameRequired");
    const privateKeyError = privateKeyErrorKey(draft.privateKey);
    if (privateKeyError) errors.privateKey = t(privateKeyError);
    else if (!isEditing && !hasCandidatePrivateKey) errors.privateKey = t("sshKeys.validation.privateKeyRequired");
    if (purposesRestricted && !effectivePurposes) errors.allowedPurposes = t("sshKeys.validation.purposesRequired");
    if (
      draft.allowedNodeIds !== baseline.allowedNodeIds
      && draft.allowedNodeIds.split(/[,\s;，]+/).some((id) => id && !(/^[1-9]\d*$/.test(id) && Number.isSafeInteger(Number(id))))
    ) {
      errors.allowedNodeIds = t("sshKeys.validation.nodeIdsInvalid");
    }
    return errors;
  };

  const handleSave = async () => {
    if (submitLockRef.current || saving || editorSaveDisabled) return;
    const errors = validate();
    focusFieldRef.current = (Object.keys(FIELD_IDS) as FieldKey[]).find((field) => errors[field]) ?? null;
    setFieldErrors(errors);
    if (focusFieldRef.current) return;
    submitLockRef.current = true;
    // The submission captures the current draft; a pending file read must not
    // later replace the displayed candidate or repopulate a cleared secret.
    invalidatePendingFileRead();
    setSaving(true);
    setDeterminateError(null);
    setPrerequisiteError(false);

    operationAbortRef.current?.abort();
    const controller = new AbortController();
    operationAbortRef.current = controller;

    const localGen = generationRef.current;
    const sessionGen = getAuthSessionGeneration();

    const isCurrent = () => {
      return (
        open &&
        generationRef.current === localGen &&
        getAuthSessionGeneration() === sessionGen &&
        !isAuthTransitionActive() &&
        !controller.signal.aborted
      );
    };

    const options: SSHKeyReplacementOptions = {
      signal: controller.signal,
      isCurrent,
      requestProof: async () => {
        if (!isCurrent()) {
          throw new DOMException("SSH key replacement no longer belongs to its owner", "AbortError");
        }
        return await ensureStepUpProof(STEP_UP_ACTIONS.sshKeyReplace, {
          persist: false,
          reuseCached: false,
          signal: controller.signal,
        });
      },
    };

    try {
      await onSave(
        {
          ...draft,
          // Omit an unchanged field. A repeated local hour cannot identify the original instant.
          expiresAt: editingKey && draft.expiresAt === (editingKey.expiresAt ?? "") ? undefined : draft.expiresAt ?? "",
          allowedPurposes: effectivePurposes,
        },
        options,
      );
    } catch (error) {
      if (!isCurrent() || (error instanceof Error && error.name === "AbortError")) {
        return;
      }
      handleSaveError(error);
    } finally {
      if (
        isCurrent() &&
        operationAbortRef.current === controller &&
        !controller.signal.aborted
      ) {
        submitLockRef.current = false;
        setSaving(false);
      }
    }
  };

  const handleSaveError = (error: unknown) => {
    // 1. SSHKeyReplacementProofError
    if (error instanceof SSHKeyReplacementProofError) {
      const cause = error.cause;
      if (cause instanceof Error && cause.message === t("stepUp.cancelled")) {
        // OTP cancellation keeps same current draft, no success
        return;
      }
      if (
        cause instanceof StepUpPrerequisiteError ||
        (cause instanceof Error && (cause as { code?: string }).code === "TOTP_REQUIRED")
      ) {
        setPrerequisiteError(true);
        return;
      }
      // other proof failures safe localized '二次验证未完成，未继续保存'
      setDeterminateError(t("sshKeys.stepUpIncomplete"));
      return;
    }

    // 2. Second real challenge: HTTP 403 STEP_UP_REQUIRED. A 2xx failure envelope is not a determinate refusal.
    if (isStepUpRequiredError(error) && error.httpStatus === 403) {
      setDeterminateError(t("sshKeys.stepUpExpired"));
      return;
    }

    // 3. Determinate HTTP400/403/404/409/413 keep draft and safe error, allow new explicit submission
    if (error instanceof ApiError) {
      const status = error.httpStatus ?? error.status;
      if (status === 400 || status === 403 || status === 404 || status === 409 || status === 413) {
        if (status === 404) {
          setDeterminateError(t("sshKeys.editKeyMissing"));
        } else if (status === 403) {
          setDeterminateError(t("sshKeys.editForbidden"));
        } else if (status === 413) {
          setDeterminateError(t("sshKeys.editPayloadTooLarge"));
        } else if (status === 409) {
          setDeterminateError(t("sshKeys.editConflict"));
        } else {
          setDeterminateError(t("sshKeys.editInvalid"));
        }
        if (hasCandidatePrivateKey && (status === 400 || status === 413)) {
          focusFieldRef.current = "privateKey";
          setFieldErrors({ privateKey: t("sshKeys.validation.privateKeyRefused") });
        }
        return;
      }
    }

    // 4. Network/408/429/5xx/decode/unknown submission failure => UNKNOWN:
    // clear private input, visible localized uncertain-result warning, permanently disable save for that form
    invalidatePendingFileRead();
    setDraft((prev) => ({ ...prev, privateKey: "" }));
    setEditorSaveDisabled(true);
    setUnknownWarning(t("sshKeys.rotationSaveUnknown"));
  };

  const historicalPurposes = retiredSSHPurposesIn(draft.allowedPurposes);
  const selectedPurposes = splitSSHPurposes(draft.allowedPurposes);
  // Taken from the saved key as well, so an unchecked one stays available until the form closes.
  const unofferedPurposes = unofferedSSHPurposesIn(`${baseline.allowedPurposes},${draft.allowedPurposes}`);
  const fieldsDisabled = saving || editorSaveDisabled;
  const targetId = /^key-([1-9]\d*)$/.exec(draft.id ?? "")?.[1];

  const purposeCheckbox = (purpose: string, label: string) => (
    <label key={purpose} className="flex min-w-0 items-start gap-2 text-sm">
      <input
        type="checkbox"
        className="mt-0.5 size-4 shrink-0 accent-primary"
        checked={selectedPurposes.includes(purpose)}
        disabled={fieldsDisabled}
        onChange={(event) => editField(
          "allowedPurposes",
          (event.target.checked
            ? [...selectedPurposes, purpose]
            : selectedPurposes.filter((item) => item !== purpose)).join(","),
        )}
      />
      <span className="min-w-0 [overflow-wrap:anywhere]">{label}</span>
    </label>
  );

  return (
    <>
    <FormDialog
      open={open}
      onOpenChange={handleOpenChange}
      onCloseAutoFocus={onCloseAutoFocus}
      size="md"
      icon={<KeyRound className="size-5 text-primary" aria-hidden />}
      title={
        isEditing
          ? t("sshKeys.editKeyTitle", { name: draft.name })
          : t("sshKeys.addKey")
      }
      description={
        isEditing ? t("sshKeys.editKeyDesc") : t("sshKeys.addKeyDesc")
      }
      saving={fieldsDisabled}
      lockWhileSaving={confirming}
      savingLabel={editorSaveDisabled ? (isEditing ? t("sshKeys.updateKey") : t("sshKeys.saveKey")) : undefined}
      onSubmit={handleSave}
      submitLabel={isEditing ? t("sshKeys.updateKey") : t("sshKeys.saveKey")}
    >
      <p className="text-xs text-muted-foreground">{t(isEditing ? "sshKeys.requiredHintEdit" : "sshKeys.requiredHint")}</p>
      <div>
        <label
          htmlFor="ssh-key-edit-name"
          className="mb-1 block text-sm font-medium"
        >
          {t("sshKeys.keyName")}
        </label>
        <Input
          id="ssh-key-edit-name"
          placeholder="prod-deploy-key"
          required
          value={draft.name}
          disabled={fieldsDisabled}
          aria-invalid={Boolean(fieldErrors.name)}
          aria-describedby={fieldErrors.name ? "ssh-key-edit-name-error" : undefined}
          onChange={(event) => editField("name", event.target.value)}
        />
        <FieldError id="ssh-key-edit-name-error" message={fieldErrors.name} />
      </div>

      <div>
        <label
          htmlFor="ssh-key-edit-username"
          className="mb-1 block text-sm font-medium"
        >
          {t("sshKeys.defaultUsername")}
        </label>
        <Input
          id="ssh-key-edit-username"
          placeholder={t("sshKeys.usernamePlaceholder")}
          required
          value={draft.username}
          disabled={fieldsDisabled}
          aria-invalid={Boolean(fieldErrors.username)}
          aria-describedby={fieldErrors.username ? "ssh-key-edit-username-error" : undefined}
          onChange={(event) => editField("username", event.target.value)}
        />
        <FieldError id="ssh-key-edit-username-error" message={fieldErrors.username} />
      </div>

      <div>
        <label
          htmlFor="ssh-key-edit-type"
          className="mb-1 block text-sm font-medium"
        >
          {t("sshKeys.keyTypeLabel")}
        </label>
        <Select
          id="ssh-key-edit-type"
          containerClassName="w-full"
          value={draft.keyType}
          disabled={fieldsDisabled}
          onChange={(event) => editField("keyType", parseSSHKeyType(event.target.value))}
        >
          <option value="auto">{t("sshKeys.keyTypeAuto")}</option>
          <option value="rsa">RSA</option>
          <option value="ed25519">ED25519</option>
          <option value="ecdsa">ECDSA</option>
        </Select>
        <p className="mt-1 text-xs text-muted-foreground">
          {t("sshKeys.keyTypeHint")}
        </p>
      </div>

      <div className="rounded-lg border border-border bg-secondary/40 p-3">
        <div className="flex items-start justify-between gap-3">
          <div>
            <label htmlFor="ssh-key-edit-disabled" className="text-sm font-medium">
              {t("sshKeys.scopeDisabled")}
            </label>
            <p className="mt-1 text-xs text-muted-foreground">
              {t("sshKeys.scopeDisabledHint")}
            </p>
          </div>
          <Switch
            id="ssh-key-edit-disabled"
            checked={draft.disabled}
            onCheckedChange={(checked) => editField("disabled", checked)}
            disabled={fieldsDisabled}
            aria-label={t("sshKeys.scopeDisabled")}
          />
        </div>

        <fieldset className="mt-3 min-w-0">
          <legend className="text-sm font-medium">{t("sshKeys.scopeAllowedPurposes")}</legend>
          <div className="mt-1 flex flex-wrap gap-x-4 gap-y-1 text-sm">
            <label className="flex items-center gap-2">
              <input
                type="radio"
                name="ssh-key-edit-purposes"
                className="size-4 accent-primary"
                checked={!purposesRestricted}
                disabled={fieldsDisabled}
                onChange={() => {
                  setPurposesRestricted(false);
                  editField("allowedPurposes", draft.allowedPurposes);
                }}
              />
              {t("sshKeys.purposesAny")}
            </label>
            <label className="flex items-center gap-2">
              <input
                id="ssh-key-edit-purposes-restricted"
                type="radio"
                name="ssh-key-edit-purposes"
                className="size-4 accent-primary"
                checked={purposesRestricted}
                disabled={fieldsDisabled}
                aria-describedby={fieldErrors.allowedPurposes ? "ssh-key-edit-purposes-error" : undefined}
                onChange={() => {
                  setPurposesRestricted(true);
                  editField("allowedPurposes", draft.allowedPurposes);
                }}
              />
              {t("sshKeys.purposesSelected")}
            </label>
          </div>
          <FieldError id="ssh-key-edit-purposes-error" message={fieldErrors.allowedPurposes} />
          {purposesRestricted ? (
            <div className="mt-2 grid gap-3 rounded-md border border-border bg-card p-3 sm:grid-cols-2">
              {SSH_PURPOSE_GROUPS.map((group) => (
                <fieldset key={group.id} className="min-w-0 space-y-1.5">
                  <legend className="mb-1 text-xs font-semibold text-muted-foreground">{t(`sshKeys.purposeGroups.${group.id}`)}</legend>
                  {group.purposes.map((purpose) => purposeCheckbox(purpose, t(`sshKeys.purposes.${purpose}`)))}
                </fieldset>
              ))}
              {unofferedPurposes.length > 0 ? (
                <fieldset className="min-w-0 space-y-1.5 sm:col-span-2">
                  <legend className="mb-1 text-xs font-semibold text-muted-foreground">{t("sshKeys.purposeGroups.stored")}</legend>
                  {unofferedPurposes.map((purpose) => purposeCheckbox(purpose, purpose))}
                  <p className="text-xs text-muted-foreground">{t("sshKeys.purposesStoredHint")}</p>
                </fieldset>
              ) : null}
            </div>
          ) : null}
          {purposesRestricted && historicalPurposes.length > 0 ? (
            <p className="mt-1 text-xs text-muted-foreground">
              {t("sshKeys.scopeHistoricalNote", { purposes: historicalPurposes.join(", ") })}
            </p>
          ) : null}
        </fieldset>

        <div className="mt-3 grid gap-3 sm:grid-cols-2">
          <div>
            <label htmlFor="ssh-key-edit-expires-at" className="mb-1 block text-sm font-medium">
              {t("sshKeys.scopeExpiresAt")}
            </label>
            <Input
              id="ssh-key-edit-expires-at"
              type="datetime-local"
              value={draft.expiresAt}
              disabled={fieldsDisabled}
              onChange={(event) => editField("expiresAt", event.target.value)}
            />
          </div>
          <div>
            <label htmlFor="ssh-key-edit-node-ids" className="mb-1 block text-sm font-medium">
              {t("sshKeys.scopeAllowedNodeIds")}
            </label>
            <Input
              id="ssh-key-edit-node-ids"
              placeholder="1,2,3"
              value={draft.allowedNodeIds}
              disabled={fieldsDisabled}
              aria-invalid={Boolean(fieldErrors.allowedNodeIds)}
              aria-describedby={fieldErrors.allowedNodeIds ? "ssh-key-edit-node-ids-error ssh-key-edit-scope-hint" : "ssh-key-edit-scope-hint"}
              onChange={(event) => editField("allowedNodeIds", event.target.value)}
            />
            <FieldError id="ssh-key-edit-node-ids-error" message={fieldErrors.allowedNodeIds} />
          </div>
          <div>
            <label htmlFor="ssh-key-edit-node-tags" className="mb-1 block text-sm font-medium">
              {t("sshKeys.scopeAllowedNodeTags")}
            </label>
            <Input
              id="ssh-key-edit-node-tags"
              placeholder="prod,db"
              value={draft.allowedNodeTags}
              disabled={fieldsDisabled}
              aria-describedby="ssh-key-edit-scope-hint"
              onChange={(event) => editField("allowedNodeTags", event.target.value)}
            />
          </div>
        </div>
        <p id="ssh-key-edit-scope-hint" className="mt-2 text-xs text-muted-foreground">
          {t("sshKeys.scopeHint")}
        </p>
      </div>

      <div>
        <div className="mb-1 flex items-center justify-between">
          <label
            htmlFor="ssh-key-edit-private-key"
            className="block text-sm font-medium"
          >
            {isEditing
              ? t("sshKeys.privateKeyLabelEdit")
              : t("sshKeys.privateKeyLabel")}
          </label>
          <button
            type="button"
            className="inline-flex items-center gap-1 rounded-md px-2 py-1 text-xs text-muted-foreground transition-colors duration-200 ease-out hover:bg-accent hover:text-foreground disabled:pointer-events-none disabled:opacity-50"
            onClick={() => fileInputRef.current?.click()}
            disabled={fieldsDisabled}
          >
            <Upload className="size-3.5" aria-hidden />
            {t("sshKeys.uploadKeyFile")}
          </button>
          <input
            ref={fileInputRef}
            type="file"
            className="hidden"
            onChange={handleFileUpload}
          />
        </div>
        <details className="mb-2 rounded-md border border-border bg-secondary/40 px-3 py-2 text-xs text-muted-foreground">
          <summary className="cursor-pointer font-medium text-foreground">{t("sshKeys.keySource.title")}</summary>
          <ol className="mt-1.5 list-decimal space-y-1 pl-4 leading-relaxed">
            <li>{t("sshKeys.keySource.generate")} <code className="font-mono text-foreground [overflow-wrap:anywhere]">ssh-keygen -t ed25519 -f xirang_key -N &quot;&quot;</code></li>
            <li>{t("sshKeys.keySource.privateFile")}</li>
            <li>{t("sshKeys.keySource.deploy")}</li>
          </ol>
        </details>
        {isEditing ? (
          <p
            data-testid="ssh-key-replacement-policy"
            className="mb-1 text-xs text-muted-foreground"
          >
            {t("sshKeys.privateKeyEditPolicyHint")}
          </p>
        ) : null}
        <Textarea
          id="ssh-key-edit-private-key"
          className="min-h-36 text-xs"
          placeholder={
            isEditing
              ? t("sshKeys.privateKeyPlaceholderEdit")
              : t("sshKeys.privateKeyPlaceholder")
          }
          value={draft.privateKey}
          required={!isEditing}
          disabled={fieldsDisabled}
          autoComplete="off"
          spellCheck={false}
          aria-invalid={Boolean(fieldErrors.privateKey)}
          aria-describedby={fieldErrors.privateKey ? "ssh-key-edit-private-key-error" : undefined}
          onChange={(event) => editField("privateKey", event.target.value)}
        />
        <FieldError id="ssh-key-edit-private-key-error" message={fieldErrors.privateKey} />
        <div ref={feedbackRef}>
          {(showEarlyPrerequisite || prerequisiteError) ? (
            <StepUpPrerequisiteNotice
              className="mt-2"
              returnTarget={targetId ? { kind: "key", id: Number(targetId) } : undefined}
            />
          ) : null}
          {determinateError ? (
            <InlineAlert tone="critical" className="mt-2">
              {determinateError}
            </InlineAlert>
          ) : null}
          {unknownWarning ? (
            <InlineAlert tone="warning" className="mt-2">
              {unknownWarning}
            </InlineAlert>
          ) : null}
        </div>
      </div>
    </FormDialog>
    {discardDialog}
    </>
  );
}

function FieldError({ id, message }: { id: string; message?: string }) {
  if (!message) return null;
  return <p id={id} role="alert" className="mt-1 text-xs text-destructive">{message}</p>;
}

export type { SSHKeyDraft };
