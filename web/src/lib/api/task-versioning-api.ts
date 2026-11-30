import type {
  RcloneBindingSetupResult,
  RcloneNativeBindingInput,
  RclonePortableBindingInput,
  RclonePublicationSummary,
  RcloneVersionedPublicationMode,
  RcloneVersioningActivationResult,
  RcloneVersioningMigrationChoice,
  RcloneVersioningPreflightResult,
  RcloneVersioningRollbackResult,
  RsyncVersionedPublicationMode,
  RsyncVersioningActivationResult,
  RsyncVersioningMigrationChoice,
  RsyncVersioningPreflightResult,
  RsyncVersioningRollbackPreparationResult,
} from "@/types/domain";
import { request } from "./core";
import { mapRclonePublicationSummary, type RawRclonePublicationSummary } from "./tasks-api";
import {
  mapRsyncVersioningPreflightResult,
  mapRsyncVersioningActivationResult,
  mapRsyncVersioningRollbackPreparationResult,
  mapRcloneBindingSetupResult,
  mapRclonePreflightResult,
  mapRcloneActivationResult,
  mapRcloneRollbackResult,
  type RawRsyncVersioningPreflightResult,
  type RawRsyncVersioningActivationResult,
  type RawRsyncVersioningRollbackPreparationResult,
  type RawRcloneBindingSetupResult,
  type RawRcloneVersioningPreflightResult,
  type RawRcloneVersioningActivationResult,
  type RawRcloneVersioningRollbackResult,
} from "./task-response-mappers";

export function createTaskVersioningApi() {
  return {
    async createRsyncVersioningPreflight(
      token: string,
      taskId: number,
      input: { expectedTaskRevision: string; requestedMode: RsyncVersionedPublicationMode },
    ): Promise<RsyncVersioningPreflightResult> {
      const raw = await request<RawRsyncVersioningPreflightResult>(`/tasks/${taskId}/rsync-versioning/preflights`, {
        method: "POST",
        token,
        body: {
          expected_task_revision: input.expectedTaskRevision,
          requested_mode: input.requestedMode,
        },
      });
      return mapRsyncVersioningPreflightResult(raw);
    },

    async activateRsyncVersioning(
      token: string,
      taskId: number,
      input: { expectedTaskRevision: string; preflightId: string; migrationChoice: RsyncVersioningMigrationChoice },
    ): Promise<RsyncVersioningActivationResult> {
      const raw = await request<RawRsyncVersioningActivationResult>(`/tasks/${taskId}/rsync-versioning/activate`, {
        method: "POST",
        token,
        body: {
          expected_task_revision: input.expectedTaskRevision,
          preflight_id: input.preflightId,
          migration_choice: input.migrationChoice,
        },
      });
      return mapRsyncVersioningActivationResult(raw);
    },

    async prepareRsyncVersioningRollback(
      token: string,
      taskId: number,
      input: { expectedTaskRevision: string },
    ): Promise<RsyncVersioningRollbackPreparationResult> {
      const raw = await request<RawRsyncVersioningRollbackPreparationResult>(`/tasks/${taskId}/rsync-versioning/rollback-preparations`, {
        method: "POST",
        token,
        body: { expected_task_revision: input.expectedTaskRevision },
      });
      return mapRsyncVersioningRollbackPreparationResult(raw);
    },

    async createRclonePortableBindingSetup(
      token: string,
      taskId: number,
      input: { expectedTaskRevision: string },
    ): Promise<RcloneBindingSetupResult> {
      const raw = await request<RawRcloneBindingSetupResult>(`/tasks/${taskId}/rclone-versioning/portable-binding-setups`, {
        method: "POST",
        token,
        body: { expected_task_revision: input.expectedTaskRevision },
      });
      return mapRcloneBindingSetupResult(raw);
    },

    async setRclonePortableBinding(
      token: string,
      taskId: number,
      input: RclonePortableBindingInput,
    ): Promise<RclonePublicationSummary> {
      const raw = await request<RawRclonePublicationSummary>(`/tasks/${taskId}/rclone-versioning/portable-binding`, {
        method: "PUT",
        token,
        body: {
          expected_task_revision: input.expectedTaskRevision,
          expected_binding_revision: input.expectedBindingRevision,
          setup_id: input.setupId,
          target_remote: input.targetRemote,
          managed_root_locator: input.managedRootLocator,
          bound_config: input.boundConfig,
        },
      });
      return mapRclonePublicationSummary(raw);
    },

    async createRcloneNativeBindingSetup(
      token: string,
      taskId: number,
      input: { expectedTaskRevision: string },
    ): Promise<RcloneBindingSetupResult> {
      const raw = await request<RawRcloneBindingSetupResult>(`/tasks/${taskId}/rclone-versioning/native-binding-setups`, {
        method: "POST",
        token,
        body: { expected_task_revision: input.expectedTaskRevision },
      });
      return mapRcloneBindingSetupResult(raw);
    },

    async setRcloneNativeBinding(
      token: string,
      taskId: number,
      input: RcloneNativeBindingInput,
    ): Promise<RclonePublicationSummary> {
      const bootstrap = input.bootstrap.mode === "workload_chain"
        ? { mode: input.bootstrap.mode }
        : {
            mode: input.bootstrap.mode,
            access_key_id: input.bootstrap.accessKeyId,
            secret_access_key: input.bootstrap.secretAccessKey,
          };
      const raw = await request<RawRclonePublicationSummary>(`/tasks/${taskId}/rclone-versioning/native-binding`, {
        method: "PUT",
        token,
        body: {
          expected_task_revision: input.expectedTaskRevision,
          expected_binding_revision: input.expectedBindingRevision,
          setup_id: input.setupId,
          region: input.region,
          bucket: input.bucket,
          managed_prefix: input.managedPrefix,
          role_arn: input.roleArn,
          bootstrap,
          encryption_profile: input.encryptionProfile,
          kms_key_arn: input.kmsKeyArn,
        },
      });
      return mapRclonePublicationSummary(raw);
    },

    async createRcloneVersioningPreflight(
      token: string,
      taskId: number,
      input: { expectedTaskRevision: string; requestedMode: RcloneVersionedPublicationMode },
    ): Promise<RcloneVersioningPreflightResult> {
      const raw = await request<RawRcloneVersioningPreflightResult>(`/tasks/${taskId}/rclone-versioning/preflights`, {
        method: "POST",
        token,
        body: { expected_task_revision: input.expectedTaskRevision, requested_mode: input.requestedMode },
      });
      return mapRclonePreflightResult(raw);
    },

    async activateRcloneVersioning(
      token: string,
      taskId: number,
      input: { expectedTaskRevision: string; preflightId: string; migrationChoice: RcloneVersioningMigrationChoice },
    ): Promise<RcloneVersioningActivationResult> {
      const raw = await request<RawRcloneVersioningActivationResult>(`/tasks/${taskId}/rclone-versioning/activate`, {
        method: "POST",
        token,
        body: {
          expected_task_revision: input.expectedTaskRevision,
          preflight_id: input.preflightId,
          migration_choice: input.migrationChoice,
        },
      });
      return mapRcloneActivationResult(raw);
    },

    async cleanRollbackRcloneVersioning(
      token: string,
      taskId: number,
      input: { expectedTaskRevision: string; expectedBindingRevision: string },
    ): Promise<RcloneVersioningRollbackResult> {
      const raw = await request<RawRcloneVersioningRollbackResult>(`/tasks/${taskId}/rclone-versioning/clean-rollbacks`, {
        method: "POST",
        token,
        body: {
          expected_task_revision: input.expectedTaskRevision,
          expected_binding_revision: input.expectedBindingRevision,
        },
      });
      return mapRcloneRollbackResult(raw);
    },

    async prepareRcloneVersioningRollback(
      token: string,
      taskId: number,
      input: { expectedTaskRevision: string; expectedBindingRevision: string },
    ): Promise<RcloneVersioningRollbackResult> {
      const raw = await request<RawRcloneVersioningRollbackResult>(`/tasks/${taskId}/rclone-versioning/rollback-preparations`, {
        method: "POST",
        token,
        body: {
          expected_task_revision: input.expectedTaskRevision,
          expected_binding_revision: input.expectedBindingRevision,
        },
      });
      return mapRcloneRollbackResult(raw);
    },
  };
}
