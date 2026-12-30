import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "./core";
import {
  createTasksApi,
  deriveTaskProgress,
  isMultiPageTaskSnapshot,
  isSavedScheduleSyncUnavailableError,
  mapTaskResponse,
} from "./tasks-api";
import { getRsyncVersioningErrorCode, mapRclonePreflightResult } from "./task-response-mappers";
import { createTaskVersioningApi } from "./task-versioning-api";
import { createTaskBatchTriggerApi } from "./task-batch-trigger-api";
import { queryTaskStatistics } from "./task-statistics-api";
import { getTaskFailureSummary } from "./task-failure-summary-api";

describe("repair evidence in the tasks response", () => {
  const task = { id: 2, name: "pg", status: "failed", policy: { id: 5, enabled: false }, last_finished_run_id: 24,
    last_finished_status: "failed", last_finished_at: "2026-12-24T12:33:56Z", last_duration_ms: 0 };

  it("keeps the previous failed attempt separate from a repaired target", () => {
    expect(mapTaskResponse({ ...task, database_repair: { state: "ready", last_finished_relation: "before_repair", ready_at: "2026-12-26T00:27:00Z" } })).toMatchObject({
      policyEnabled: false, lastFinishedRunId: 24, lastFinishedStatus: "failed", lastDurationMs: 0,
      databaseRepair: { state: "ready", lastFinishedRelation: "before_repair" },
    });
  });
  it("distinguishes the active reservation from the failed task aggregate", () => {
    expect(mapTaskResponse({ ...task, has_active_run: true, active_run_status: "pending" })).toMatchObject({
      activeRunStatus: "pending", activeStartedAt: undefined, lastFinishedStatus: "failed",
    });
    const start = "2026-12-26T00:27:19Z";
    expect(mapTaskResponse({ ...task, has_active_run: true, active_run_status: "running", active_started_at: start }).activeStartedAtIso).toBe(start);
    expect(mapTaskResponse({ ...task, has_active_run: false, active_run_status: "running", active_started_at: start }).activeStartedAt).toBeUndefined();
  });

  it("does not infer a repaired failure from incomplete or future fields", () => {
    expect(mapTaskResponse({ ...task, database_repair: { state: "ready", last_finished_relation: "later" } }).databaseRepair?.lastFinishedRelation).toBe("unknown");
    expect(mapTaskResponse({ ...task, database_repair: { state: "done" } }).databaseRepair).toBeUndefined();
  });
});

function createMockResponse(status = 200, body = "") {
  return {
    status,
    ok: status >= 200 && status < 300,
    headers: { get: vi.fn().mockReturnValue(null) },
    text: vi.fn().mockResolvedValue(body),
  } as unknown as Response;
}

describe("deriveTaskProgress", () => {
  it("apiProgress 为 0 时返回 0（有活跃 run 但尚无进度样本）", () => {
    // restore 刚启动：Task.status=success，后端返回 progress=0
    expect(deriveTaskProgress("success", 0, 0, 0)).toBe(0);
  });

  it("apiProgress 为正整数时直接返回（restore 进行中）", () => {
    expect(deriveTaskProgress("success", 0, 0, 45)).toBe(45);
  });

  it("apiProgress 为 undefined 时 success 返回 100（无活跃 run）", () => {
    expect(deriveTaskProgress("success", 0, 0, undefined)).toBe(100);
  });

  it("apiProgress 为 undefined 时 warning 返回 100", () => {
    expect(deriveTaskProgress("warning", 0, 0, undefined)).toBe(100);
  });

  it("apiProgress 为 undefined 时 running 返回 0（不使用虚假值）", () => {
    expect(deriveTaskProgress("running", 0, 0, undefined)).toBe(0);
  });

  it("apiProgress 为 undefined 时 canceled/pending/skipped 返回 0", () => {
    expect(deriveTaskProgress("canceled", 0, 0, undefined)).toBe(0);
    expect(deriveTaskProgress("pending", 0, 0, undefined)).toBe(0);
    expect(deriveTaskProgress("skipped", 0, 0, undefined)).toBe(0);
  });

  it("apiProgress=100 覆盖任何 status（活跃 run 完成）", () => {
    expect(deriveTaskProgress("success", 0, 0, 100)).toBe(100);
    expect(deriveTaskProgress("running", 0, 0, 100)).toBe(100);
  });
});

describe("Rsync versioning task API", () => {
  const fetchMock = vi.fn();
  const api = { ...createTasksApi(), ...createTaskVersioningApi() };

  beforeEach(() => {
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("dispatches versioning requests synchronously", async () => {
    fetchMock.mockResolvedValueOnce(createMockResponse(200, JSON.stringify({
      code: 0,
      message: "ok",
      data: {
        preflight_id: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
        mode: "versioned_full_copy",
        state: "ready",
        reason_code: "ready",
      },
    })));

    const result = api.createRsyncVersioningPreflight("token", 71, {
      expectedTaskRevision: "1",
      requestedMode: "versioned_full_copy",
    });
    expect(fetchMock).toHaveBeenCalledTimes(1);
    await expect(result).resolves.toMatchObject({ preflightId: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", state: "ready" });
  });

  it("maps the safe Rsync publication summary and drops provider fields", async () => {
    fetchMock.mockResolvedValueOnce(
      createMockResponse(200, JSON.stringify({
        code: 0,
        message: "ok",
        data: {
          id: 71,
          name: "nightly-rsync",
          status: "pending",
          node_id: 7,
          executor_type: "rsync",
          rsync_publication: {
            mode: "versioned_full_copy",
            state: "ready",
            reason_code: "ready",
            capability_revision: 11,
            task_revision: "9007199254740993",
            seed_full_copy_required: false,
            managed_root: "/private/managed-root",
            marker_digest: "private-marker",
          },
        },
      })),
    );

    const task = await api.getTask("token", 71);

    expect(task.rsyncPublication).toEqual({
      mode: "versioned_full_copy",
      state: "ready",
      reasonCode: "ready",
      capabilityRevision: 11,
      taskRevision: "9007199254740993",
      seedFullCopyRequired: false,
    });
    expect(JSON.stringify(task.rsyncPublication)).not.toContain("managed");
    expect(JSON.stringify(task.rsyncPublication)).not.toContain("digest");
  });

  it("fails closed for unknown Rsync publication fields", async () => {
    fetchMock.mockResolvedValueOnce(
      createMockResponse(200, JSON.stringify({
        code: 0,
        message: "ok",
        data: {
          id: 72,
          name: "unknown-rsync",
          status: "pending",
          node_id: 7,
          executor_type: "rsync",
          rsync_publication: {
            mode: "future_mode",
            state: "future_state",
            reason_code: "future_reason",
            capability_revision: 0,
            task_revision: "not-a-revision",
          },
        },
      })),
    );

    const task = await api.getTask("token", 72);

    expect(task.rsyncPublication).toEqual({
      mode: "legacy_mutable",
      state: "blocked",
      reasonCode: "unsupported",
      capabilityRevision: 1,
      taskRevision: "",
      seedFullCopyRequired: false,
    });
  });

  it("distinguishes an unknown nonempty executor from an absent historical executor", async () => {
    fetchMock
      .mockResolvedValueOnce(createMockResponse(200, JSON.stringify({
        code: 0,
        message: "ok",
        data: {
          id: 73,
          name: "future-executor",
          status: "pending",
          node_id: 7,
          executor_type: "future_copy_engine",
          rsync_publication: {
            mode: "legacy_mutable",
            state: "legacy",
            reason_code: "legacy",
          },
        },
      })))
      .mockResolvedValueOnce(createMockResponse(200, JSON.stringify({
        code: 0,
        message: "ok",
        data: {
          id: 74,
          name: "historical-rsync",
          status: "pending",
          node_id: 7,
        },
      })));

    const unknown = await api.getTask("token", 73);
    const historical = await api.getTask("token", 74);

    expect(unknown.executorType).toBeUndefined();
    expect(unknown.rsyncPublication).toBeUndefined();
    expect(historical.executorType).toBe("rsync");
    expect(historical.rsyncPublication).toMatchObject({
      mode: "legacy_mutable",
      state: "legacy",
      reasonCode: "legacy",
    });
  });

  it("serializes only typed Rsync versioning request fields", async () => {
    fetchMock
      .mockResolvedValueOnce(createMockResponse(200, JSON.stringify({
        code: 0,
        message: "ok",
        data: {
          preflight_id: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
          mode: "versioned_full_copy",
          state: "ready",
          reason_code: "ready",
          capability_revision: 11,
          expires_at: "2026-07-15T10:00:00Z",
          capacity_estimate: "available",
          inode_estimate: "constrained",
        },
      })))
      .mockResolvedValueOnce(createMockResponse(200, JSON.stringify({
        code: 0,
        message: "ok",
        data: {
          migration_choice: "first_new_point",
          summary: {
            mode: "versioned_full_copy",
            state: "ready",
            reason_code: "ready",
            capability_revision: 12,
            task_revision: "9007199254740994",
            seed_full_copy_required: false,
          },
        },
      })))
      .mockResolvedValueOnce(createMockResponse(200, JSON.stringify({
        code: 0,
        message: "ok",
        data: {
          summary: {
            mode: "versioned_full_copy",
            state: "rollback_prepared",
            reason_code: "rollback_prepared",
            capability_revision: 13,
            task_revision: "9007199254740995",
            seed_full_copy_required: false,
          },
        },
      })));

    await api.createRsyncVersioningPreflight("token", 7, {
      expectedTaskRevision: "9007199254740993",
      requestedMode: "versioned_full_copy",
    });
    const activation = await api.activateRsyncVersioning("token", 7, {
      expectedTaskRevision: "9007199254740993",
      preflightId: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
      migrationChoice: "first_new_point",
    });
    const rollback = await api.prepareRsyncVersioningRollback("token", 7, {
      expectedTaskRevision: "9007199254740993",
    });
    expect(activation.summary.taskRevision).toBe("9007199254740994");
    expect(rollback.summary.taskRevision).toBe("9007199254740995");

    expect(fetchMock.mock.calls.map(([url]) => url)).toEqual([
      "/api/v1/tasks/7/rsync-versioning/preflights",
      "/api/v1/tasks/7/rsync-versioning/activate",
      "/api/v1/tasks/7/rsync-versioning/rollback-preparations",
    ]);
    expect(JSON.parse(String(fetchMock.mock.calls[0][1].body))).toEqual({
      expected_task_revision: "9007199254740993",
      requested_mode: "versioned_full_copy",
    });
    expect(JSON.parse(String(fetchMock.mock.calls[1][1].body))).toEqual({
      expected_task_revision: "9007199254740993",
      preflight_id: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
      migration_choice: "first_new_point",
    });
    expect(JSON.parse(String(fetchMock.mock.calls[2][1].body))).toEqual({
      expected_task_revision: "9007199254740993",
    });
  });
});

describe("Rclone versioning task API", () => {
  const fetchMock = vi.fn();
  const api = { ...createTasksApi(), ...createTaskVersioningApi() };

  beforeEach(() => {
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  const rawReadySummary = {
    mode: "native_object_versions",
    state: "ready",
    reason_code: "ready",
    task_revision: "9007199254740993",
    binding_revision: "7",
    capability_revision: "11",
    consistency_class: "provider_strong",
    hash_fidelity: "download_verified_bytes",
    estimated_read_bytes: "1099511627776",
    api_cost_class: "moderate",
    storage_cost_class: "low",
    egress_cost_class: "high",
    credential_expires_at: "2026-07-17T10:00:00Z",
    encryption_profile: "sse_kms_cmk",
    kms_key_status: "ready",
    kms_read_key_count: 2,
    rollback_locator_present: true,
    rollback_capability: "clean_available",
  };

  it("maps the complete safe Rclone summary and drops provider-private fields", async () => {
    fetchMock.mockResolvedValueOnce(createMockResponse(200, JSON.stringify({
      code: 0,
      message: "ok",
      data: {
        id: 81,
        name: "nightly-rclone",
        status: "pending",
        node_id: 7,
        executor_type: "rclone",
        rclone_publication: {
          ...rawReadySummary,
          profile_code: "aws_s3_general_purpose_v1",
          internal_encryption_profile: "sse_kms_cmk_v1",
          bucket: "private-bucket",
          managed_prefix: "private-prefix/",
          role_arn: "arn:aws:iam::123456789012:role/private",
          version_id: "private-version",
          evidence_digest: "private-digest",
        },
      },
    })));

    const task = await api.getTask("token", 81);

    expect(task.rclonePublication).toEqual({
      mode: "native_object_versions",
      state: "ready",
      reasonCode: "ready",
      taskRevision: "9007199254740993",
      bindingRevision: "7",
      capabilityRevision: "11",
      consistencyClass: "provider_strong",
      hashFidelity: "download_verified_bytes",
      estimatedReadBytes: "1099511627776",
      apiCostClass: "moderate",
      storageCostClass: "low",
      egressCostClass: "high",
      credentialExpiresAt: "2026-07-17T10:00:00Z",
      encryptionProfile: "sse_kms_cmk",
      kmsKeyStatus: "ready",
      kmsReadKeyCount: 2,
      rollbackLocatorPresent: true,
      rollbackCapability: "clean_available",
    });
    const safe = JSON.stringify(task.rclonePublication);
    for (const privateValue of ["aws_s3_general_purpose_v1", "_v1", "private-bucket", "private-prefix", "role/private", "private-version", "private-digest"]) {
      expect(safe).not.toContain(privateValue);
    }
  });

  it("fails the enclosing Rclone summary closed for unknown values and never opens unknown rollback", async () => {
    fetchMock
      .mockResolvedValueOnce(createMockResponse(200, JSON.stringify({
        code: 0,
        message: "ok",
        data: {
          id: 82,
          name: "unknown-rclone",
          status: "pending",
          node_id: 7,
          executor_type: "rclone",
          rclone_publication: { ...rawReadySummary, state: "future_state" },
        },
      })))
      .mockResolvedValueOnce(createMockResponse(200, JSON.stringify({
        code: 0,
        message: "ok",
        data: {
          id: 83,
          name: "unknown-rollback",
          status: "pending",
          node_id: 7,
          executor_type: "rclone",
          rclone_publication: { ...rawReadySummary, rollback_capability: "future_clean" },
        },
      })));

    const blocked = await api.getTask("token", 82);
    expect(blocked.rclonePublication).toMatchObject({
      mode: "native_object_versions",
      state: "blocked",
      reasonCode: "unsupported_profile",
      rollbackCapability: "preparation_only",
      encryptionProfile: "sse_kms_cmk",
      kmsKeyStatus: "blocked",
    });
    const guarded = await api.getTask("token", 83);
    expect(guarded.rclonePublication).toMatchObject({
      state: "ready",
      reasonCode: "ready",
      rollbackCapability: "preparation_only",
    });
  });

  it("fails impossible Rclone encryption and KMS combinations closed", async () => {
    const impossible = [
      { ...rawReadySummary, mode: "versioned_prefix", encryption_profile: "sse_kms_cmk" },
      { ...rawReadySummary, encryption_profile: "sse_s3", kms_key_status: "ready", kms_read_key_count: 0 },
      { ...rawReadySummary, kms_key_status: "not_applicable" },
      {
        ...rawReadySummary,
        mode: "versioned_prefix",
        encryption_profile: "none",
        kms_key_status: "not_applicable",
        kms_read_key_count: 1,
      },
    ];

    for (const [index, summary] of impossible.entries()) {
      fetchMock.mockResolvedValueOnce(createMockResponse(200, JSON.stringify({
        code: 0,
        message: "ok",
        data: {
          id: 90 + index,
          name: `invalid-rclone-${index}`,
          status: "pending",
          node_id: 7,
          executor_type: "rclone",
          rclone_publication: summary,
        },
      })));
      const task = await api.getTask("token", 90 + index);
      expect(task.rclonePublication).toMatchObject({
        mode: "native_object_versions",
        state: "blocked",
        reasonCode: "unsupported_profile",
        encryptionProfile: "sse_kms_cmk",
        kmsKeyStatus: "blocked",
        kmsReadKeyCount: 0,
      });
    }
  });

  it("serializes all eight Rclone workflow requests and never synthesizes secrets into responses", async () => {
    const summaryEnvelope = (summary = rawReadySummary) => createMockResponse(200, JSON.stringify({ code: 0, message: "ok", data: summary }));
    fetchMock
      .mockResolvedValueOnce(createMockResponse(200, JSON.stringify({ code: 0, message: "ok", data: {
        setup_id: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", expires_at: "2026-07-17T10:00:00Z", base_binding_revision: "0",
      } })))
      .mockResolvedValueOnce(summaryEnvelope())
      .mockResolvedValueOnce(createMockResponse(200, JSON.stringify({ code: 0, message: "ok", data: {
        setup_id: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", expires_at: "2026-07-17T10:00:00Z",
        external_id: "xirang-cccccccccccccccccccccccccccccccc", base_binding_revision: "0",
      } })))
      .mockResolvedValueOnce(summaryEnvelope())
      .mockResolvedValueOnce(createMockResponse(200, JSON.stringify({ code: 0, message: "ok", data: {
        purpose: "activation",
        preflight_id: "dddddddddddddddddddddddddddddddd", expires_at: "2026-07-17T10:00:00Z", summary: rawReadySummary,
      } })))
      .mockResolvedValueOnce(createMockResponse(200, JSON.stringify({ code: 0, message: "ok", data: {
        migration_choice: "first_new_point", summary: rawReadySummary,
      } })))
      .mockResolvedValueOnce(createMockResponse(200, JSON.stringify({ code: 0, message: "ok", data: { summary: rawReadySummary } })))
      .mockResolvedValueOnce(createMockResponse(200, JSON.stringify({ code: 0, message: "ok", data: { summary: rawReadySummary } })));

    const portableConfig = "[archive]\ntype = s3\nsecret_access_key = FAKE_RCLONE_SECRET_FOR_TEST_ONLY\n";
    const accessKeyId = "FAKE_AWS_ACCESS_KEY_ID_FOR_TEST_ONLY";
    const secretAccessKey = "FAKE_AWS_SECRET_ACCESS_KEY_FOR_TEST_ONLY";
    const kmsKeyArn = "arn:aws:kms:us-east-1:123456789012:key/FAKE-KMS-KEY-FOR-TEST-ONLY";
    const setupPortable = await api.createRclonePortableBindingSetup("token", 7, { expectedTaskRevision: "9007199254740993" });
    expect(setupPortable).toEqual({
      setupId: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
      expiresAt: "2026-07-17T10:00:00Z",
      externalId: undefined,
      baseBindingRevision: "0",
    });
    const portable = await api.setRclonePortableBinding("token", 7, {
      expectedTaskRevision: "9007199254740993",
      expectedBindingRevision: setupPortable.baseBindingRevision ?? "",
      setupId: setupPortable.setupId,
      targetRemote: "archive",
      managedRootLocator: "archive:managed/v1",
      boundConfig: portableConfig,
    });
    const setupNative = await api.createRcloneNativeBindingSetup("token", 7, { expectedTaskRevision: "9007199254740993" });
    const native = await api.setRcloneNativeBinding("token", 7, {
      expectedTaskRevision: "9007199254740993",
      expectedBindingRevision: setupNative.baseBindingRevision ?? "",
      setupId: setupNative.setupId,
      region: "us-east-1",
      bucket: "private-bucket",
      managedPrefix: "managed/v1/",
      roleArn: "arn:aws:iam::123456789012:role/xirang-rclone",
      bootstrap: { mode: "static_sts_bootstrap", accessKeyId, secretAccessKey },
      encryptionProfile: "sse_kms_cmk",
      kmsKeyArn,
    });
    await api.createRcloneVersioningPreflight("token", 7, {
      expectedTaskRevision: "9007199254740993", requestedMode: "native_object_versions",
    });
    await api.activateRcloneVersioning("token", 7, {
      expectedTaskRevision: "9007199254740993", preflightId: "dddddddddddddddddddddddddddddddd", migrationChoice: "first_new_point",
    });
    await api.cleanRollbackRcloneVersioning("token", 7, {
      expectedTaskRevision: "9007199254740994", expectedBindingRevision: "7",
    });
    await api.prepareRcloneVersioningRollback("token", 7, {
      expectedTaskRevision: "9007199254740994", expectedBindingRevision: "7",
    });

    expect(fetchMock.mock.calls.map(([url]) => url)).toEqual([
      "/api/v1/tasks/7/rclone-versioning/portable-binding-setups",
      "/api/v1/tasks/7/rclone-versioning/portable-binding",
      "/api/v1/tasks/7/rclone-versioning/native-binding-setups",
      "/api/v1/tasks/7/rclone-versioning/native-binding",
      "/api/v1/tasks/7/rclone-versioning/preflights",
      "/api/v1/tasks/7/rclone-versioning/activate",
      "/api/v1/tasks/7/rclone-versioning/clean-rollbacks",
      "/api/v1/tasks/7/rclone-versioning/rollback-preparations",
    ]);
    expect(JSON.parse(String(fetchMock.mock.calls[1][1].body))).toEqual({
      expected_task_revision: "9007199254740993",
      expected_binding_revision: "0",
      setup_id: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
      target_remote: "archive",
      managed_root_locator: "archive:managed/v1",
      bound_config: portableConfig,
    });
    expect(JSON.parse(String(fetchMock.mock.calls[3][1].body))).toEqual({
      expected_task_revision: "9007199254740993",
      expected_binding_revision: "0",
      setup_id: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
      region: "us-east-1",
      bucket: "private-bucket",
      managed_prefix: "managed/v1/",
      role_arn: "arn:aws:iam::123456789012:role/xirang-rclone",
      bootstrap: { mode: "static_sts_bootstrap", access_key_id: accessKeyId, secret_access_key: secretAccessKey },
      encryption_profile: "sse_kms_cmk",
      kms_key_arn: kmsKeyArn,
    });
    const returned = JSON.stringify({ portable, native });
    for (const secret of [portableConfig, accessKeyId, secretAccessKey, kmsKeyArn, "private-bucket", "managed/v1/"]) {
      expect(returned).not.toContain(secret);
    }
  });

  function setupEnvelope(data: Record<string, unknown>) {
    return createMockResponse(200, JSON.stringify({ code: 0, message: "ok", data }));
  }

  it.each(["0", "9007199254740993", "18446744073709551615"])(
    "keeps the exact canonical setup base revision %s",
    async (base) => {
      fetchMock.mockResolvedValueOnce(setupEnvelope({
        setup_id: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
        expires_at: "2026-07-17T10:00:00Z",
        external_id: "xirang-cccccccccccccccccccccccccccccccc",
        base_binding_revision: base,
      }));
      await expect(api.createRcloneNativeBindingSetup("token", 7, { expectedTaskRevision: "9" })).resolves.toEqual({
        setupId: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
        expiresAt: "2026-07-17T10:00:00Z",
        externalId: "xirang-cccccccccccccccccccccccccccccccc",
        baseBindingRevision: base,
      });
    },
  );

  it.each<[string, Record<string, unknown>]>([
    ["missing", {}],
    ["null", { base_binding_revision: null }],
    ["empty", { base_binding_revision: "" }],
    ["a JSON number", { base_binding_revision: 0 }],
    ["negative", { base_binding_revision: "-1" }],
    ["leading zero", { base_binding_revision: "01" }],
    ["padded", { base_binding_revision: " 1" }],
    ["fractional", { base_binding_revision: "1.0" }],
    ["uint64 overflow", { base_binding_revision: "18446744073709551616" }],
    ["twenty nines", { base_binding_revision: "99999999999999999999" }],
    ["twenty-one digits", { base_binding_revision: "100000000000000000000" }],
  ])("clears every usable setup field when the base revision is %s", async (_label, base) => {
    fetchMock
      .mockResolvedValueOnce(setupEnvelope({
        setup_id: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
        expires_at: "2026-07-17T10:00:00Z",
        ...base,
      }))
      .mockResolvedValueOnce(setupEnvelope({
        setup_id: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
        expires_at: "2026-07-17T10:00:00Z",
        external_id: "xirang-cccccccccccccccccccccccccccccccc",
        ...base,
      }));
    const cleared = { setupId: "", expiresAt: "", externalId: undefined, baseBindingRevision: null };
    await expect(api.createRclonePortableBindingSetup("token", 7, { expectedTaskRevision: "9" })).resolves.toEqual(cleared);
    await expect(api.createRcloneNativeBindingSetup("token", 7, { expectedTaskRevision: "9" })).resolves.toEqual(cleared);
  });

  it("maps valid preflight purpose activation and renewal without type assertions", () => {
    const activation = mapRclonePreflightResult({
      purpose: "activation",
      preflight_id: "dddddddddddddddddddddddddddddddd",
      expires_at: "2026-07-17T10:00:00Z",
      summary: rawReadySummary,
    });
    expect(activation.purpose).toBe("activation");
    expect(activation.preflightId).toBe("dddddddddddddddddddddddddddddddd");
    expect(activation.summary.state).toBe("ready");

    const renewal = mapRclonePreflightResult({
      purpose: "renewal",
      preflight_id: "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",
      expires_at: "2026-07-17T10:00:00Z",
      summary: rawReadySummary,
    });
    expect(renewal.purpose).toBe("renewal");
    expect(renewal.preflightId).toBe("eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee");
    expect(renewal.summary.state).toBe("ready");
  });

  it("fails closed on missing, unknown, or non-object preflight purpose and clears token", () => {
    const missing = mapRclonePreflightResult({
      preflight_id: "dddddddddddddddddddddddddddddddd",
      expires_at: "2026-07-17T10:00:00Z",
      summary: rawReadySummary,
    });
    expect(missing.purpose).toBeNull();
    expect(missing.preflightId).toBe("");
    expect(missing.summary.state).toBe("blocked");

    const unknown = mapRclonePreflightResult({
      purpose: "unexpected_purpose",
      preflight_id: "dddddddddddddddddddddddddddddddd",
      expires_at: "2026-07-17T10:00:00Z",
      summary: rawReadySummary,
    });
    expect(unknown.purpose).toBeNull();
    expect(unknown.preflightId).toBe("");
    expect(unknown.summary.state).toBe("blocked");

    const invalidType = mapRclonePreflightResult({
      purpose: 12345,
      preflight_id: "dddddddddddddddddddddddddddddddd",
      expires_at: "2026-07-17T10:00:00Z",
      summary: rawReadySummary,
    });
    expect(invalidType.purpose).toBeNull();
    expect(invalidType.preflightId).toBe("");
    expect(invalidType.summary.state).toBe("blocked");

    const emptyRaw = mapRclonePreflightResult(null);
    expect(emptyRaw.purpose).toBeNull();
    expect(emptyRaw.preflightId).toBe("");
    expect(emptyRaw.summary.state).toBe("blocked");
  });

  it("maps renewal purpose correctly from createRcloneVersioningPreflight", async () => {
    fetchMock.mockResolvedValueOnce(createMockResponse(200, JSON.stringify({
      code: 0,
      message: "ok",
      data: {
        purpose: "renewal",
        preflight_id: "ffffffffffffffffffffffffffffffff",
        expires_at: "2026-07-17T10:00:00Z",
        summary: rawReadySummary,
      },
    })));

    const result = await api.createRcloneVersioningPreflight("token", 7, {
      expectedTaskRevision: "9007199254740993",
      requestedMode: "native_object_versions",
    });

    expect(result.purpose).toBe("renewal");
    expect(result.preflightId).toBe("ffffffffffffffffffffffffffffffff");
    expect(result.summary.state).toBe("ready");
    expect(fetchMock).toHaveBeenCalledWith("/api/v1/tasks/7/rclone-versioning/preflights", expect.objectContaining({
      method: "POST",
      body: JSON.stringify({
        expected_task_revision: "9007199254740993",
        requested_mode: "native_object_versions",
      }),
    }));
  });

  it("keeps a settling renewal ticket identity without projecting it as ready", () => {
    const settling = mapRclonePreflightResult({
      purpose: "renewal",
      preflight_id: "abababababababababababababababab",
      expires_at: "2026-07-17T10:00:00Z",
      summary: { ...rawReadySummary, state: "capability_settling", reason_code: "capability_settling" },
    });
    expect(settling.purpose).toBe("renewal");
    expect(settling.preflightId).toBe("abababababababababababababababab");
    expect(settling.expiresAt).toBe("2026-07-17T10:00:00Z");
    expect(settling.summary.state).toBe("capability_settling");
    expect(settling.summary.reasonCode).toBe("capability_settling");
  });
});

describe("task inventory pagination", () => {
  const fetchMock = vi.fn();
  const api = createTasksApi();

  function createMockResponse(status = 200, body: unknown = "") {
    return {
      status,
      ok: status >= 200 && status < 300,
      text: vi.fn().mockResolvedValue(typeof body === "string" ? body : JSON.stringify(body)),
      headers: { get: () => null },
    } as unknown as Response;
  }

  function taskRow(id: number) {
    return {
      id,
      name: `task-${id}`,
      status: "success",
      node_id: 1,
      node: { id: 1, name: "node-1" },
    };
  }

  function pageEnvelope(
    items: Record<string, unknown>[],
    total: number,
    page: number,
    pageSize = 100,
  ) {
    return {
      code: 0,
      message: "ok",
      data: items,
      total,
      page,
      page_size: pageSize,
    };
  }

  beforeEach(() => {
    vi.stubGlobal("fetch", fetchMock);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    fetchMock.mockReset();
  });

  it("consumes every backend page above the default 100-item page and de-duplicates IDs", async () => {
    const page1 = Array.from({ length: 100 }, (_, i) => taskRow(i + 1));
    const page2 = [taskRow(100), ...Array.from({ length: 99 }, (_, i) => taskRow(i + 101))];
    const page3 = Array.from({ length: 51 }, (_, i) => taskRow(i + 200));

    fetchMock
      .mockResolvedValueOnce(createMockResponse(200, pageEnvelope(page1, 250, 1)))
      .mockResolvedValueOnce(createMockResponse(200, pageEnvelope(page2, 250, 2)))
      .mockResolvedValueOnce(createMockResponse(200, pageEnvelope(page3, 250, 3)));

    const tasks = await api.getTasks("token-tasks");

    expect(fetchMock).toHaveBeenCalledTimes(3);
    expect(String(fetchMock.mock.calls[0][0])).toContain("page=1");
    expect(String(fetchMock.mock.calls[0][0])).toContain("page_size=100");
    expect(String(fetchMock.mock.calls[1][0])).toContain("page=2");
    expect(String(fetchMock.mock.calls[2][0])).toContain("page=3");
    expect(tasks).toHaveLength(250);
    expect(new Set(tasks.map((task) => task.id)).size).toBe(250);
    expect(tasks[0]?.id).toBe(1);
    expect(tasks[249]?.id).toBe(250);
  });

  it("stops on an empty page and forwards AbortSignal", async () => {
    const controller = new AbortController();
    fetchMock.mockResolvedValueOnce(createMockResponse(200, pageEnvelope([], 0, 1)));

    const tasks = await api.getTasks("token-tasks", { signal: controller.signal });

    expect(tasks).toEqual([]);
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect((fetchMock.mock.calls[0][1] as RequestInit).signal).toBe(controller.signal);
  });

  it("maps last_finished_at, last_run_at, and last_duration_ms safely and supports recent activity sorting", async () => {
    fetchMock
      .mockResolvedValueOnce(createMockResponse(200, pageEnvelope([
        {
          id: 11,
          name: "finished-task",
          status: "success",
          node_id: 1,
          node: { id: 1, name: "node-1" },
          last_run_at: "2026-05-17T01:00:00Z",
          last_finished_at: "2026-05-17T01:05:00Z",
          last_duration_ms: 300000,
        },
        {
          id: 12,
          name: "never-run-task",
          status: "pending",
          node_id: 1,
          node: { id: 1, name: "node-1" },
          last_duration_ms: -5,
        },
      ], 2, 1)));

    const sortedTasks = await api.getTasks("token-tasks", { sort: "-recent_activity" });
    expect(String(fetchMock.mock.calls[0][0])).toContain("sort=-recent_activity");
    expect(sortedTasks[0]?.lastFinishedAt).toBeTruthy();
    expect(sortedTasks[0]?.lastRunAt).toBeTruthy();
    expect(sortedTasks[0]?.lastDurationMs).toBe(300000);
    expect(sortedTasks[1]?.lastFinishedAt).toBeUndefined();
    expect(sortedTasks[1]?.lastRunAt).toBeUndefined();
    expect(sortedTasks[1]?.lastDurationMs).toBeUndefined();
  });
});

describe("task edit contract", () => {
  const fetchMock = vi.fn();
  const api = createTasksApi();

  beforeEach(() => {
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("maps revision as an exact string and loads only safe executor settings", async () => {
    fetchMock.mockResolvedValueOnce(createMockResponse(200, JSON.stringify({
      code: 0,
      message: "ok",
      data: {
        id: 91,
        name: "restic-nightly",
        status: "pending",
        node_id: 7,
        executor_type: "restic",
        revision: "9007199254740993",
        executor_config: JSON.stringify({
          repository_password: "FAKE_RESTIC_PASSWORD_FOR_TEST_ONLY",
          exclude_patterns: ["*.log"],
          append_only: true,
        }),
        executor_settings: {
          exclude_patterns: ["*.log", "/tmp"],
          repository_version: 2,
        },
        executor_secrets_configured: { repository_password: true },
      },
    })));

    const task = await api.getTask("token", 91);

    expect(task.revision).toBe("9007199254740993");
    expect(task.executorSettings).toEqual({
      excludePatterns: ["*.log", "/tmp"],
      repositoryVersion: 2,
    });
    expect(task.executorSecretsConfigured).toEqual({ repositoryPassword: true });
    expect(JSON.stringify(task)).not.toContain("FAKE_RESTIC_PASSWORD_FOR_TEST_ONLY");
    expect(JSON.stringify(task)).not.toContain("append_only");
    expect(JSON.stringify(task)).not.toContain("executor_config");
  });

  it("rejects numeric revision tokens instead of coercing them", async () => {
    fetchMock.mockResolvedValueOnce(createMockResponse(200, JSON.stringify({
      code: 0,
      message: "ok",
      data: {
        id: 92,
        name: "lossy-revision",
        status: "pending",
        node_id: 7,
        executor_type: "rsync",
        revision: 42,
      },
    })));

    const task = await api.getTask("token", 92);
    expect(task.revision).toBe("");
  });

  it("serializes only present update fields including empty cron and null unlinks", async () => {
    fetchMock.mockResolvedValueOnce(createMockResponse(200, JSON.stringify({
      code: 0,
      message: "ok",
      data: {
        id: 93,
        name: "renamed",
        status: "pending",
        node_id: 7,
        executor_type: "restic",
        revision: "9007199254740994",
        executor_settings: { exclude_patterns: [], repository_version: null },
        executor_secrets_configured: { repository_password: true },
      },
    })));

    await api.updateTask("token", 93, {
      expectedRevision: "9007199254740993",
      name: "renamed",
      cronSpec: "",
      policyId: null,
      dependsOnTaskId: null,
      executorSettings: { excludePatterns: [], repositoryVersion: null },
      executorSecrets: { repositoryPassword: "new-bytes" },
    });

    const init = fetchMock.mock.calls[0]?.[1] as RequestInit;
    expect(JSON.parse(String(init.body))).toEqual({
      expected_revision: "9007199254740993",
      name: "renamed",
      cron_spec: "",
      policy_id: null,
      depends_on_task_id: null,
      executor_settings: {
        exclude_patterns: [],
        repository_version: null,
      },
      executor_secrets: {
        repository_password: "new-bytes",
      },
    });
  });
});

describe("task statistics query", () => {
  const fetchMock = vi.fn();
  const api = { queryTaskStatistics };

  beforeEach(() => {
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  function envelope(data: unknown) {
    return createMockResponse(200, JSON.stringify({ code: 200, message: "ok", data }));
  }

  it("posts the all-visible query without task or node filters", async () => {
    fetchMock.mockResolvedValueOnce(envelope({
      series: [{ name: "全部任务", points: [{ ts: "2026-04-21T10:00:00Z", value: 0.75 }] }],
      step_seconds: 900,
    }));

    const result = await api.queryTaskStatistics("token", {
      metric: "task.success_rate",
      aggregation: "avg",
      start: "2026-04-20T10:00:00.000Z",
      end: "2026-04-21T10:00:00.000Z",
    });

    expect(fetchMock.mock.calls[0]?.[0]).toBe("/api/v1/tasks/statistics/query");
    const init = fetchMock.mock.calls[0]?.[1] as RequestInit;
    expect(init.method).toBe("POST");
    expect(JSON.parse(String(init.body))).toEqual({
      metric: "task.success_rate",
      aggregation: "avg",
      start: "2026-04-20T10:00:00.000Z",
      end: "2026-04-21T10:00:00.000Z",
    });
    expect(String(init.body)).not.toContain("node_ids");
    expect(String(init.body)).not.toContain("task_ids");
    expect(result).toEqual({
      series: [{ name: "全部任务", points: [{ ts: "2026-04-21T10:00:00Z", value: 0.75 }] }],
      stepSeconds: 900,
      truncated: false,
    });
  });

  it("sends only explicit task ids and preserves truncated", async () => {
    fetchMock.mockResolvedValueOnce(envelope({
      series: [{ name: "alpha", points: [{ ts: "2026-04-21T10:00:00Z", value: 20 }] }],
      step_seconds: 3600,
      truncated: true,
    }));
    const controller = new AbortController();

    const result = await api.queryTaskStatistics("token", {
      metric: "task.throughput",
      aggregation: "avg",
      start: "2026-04-20T10:00:00.000Z",
      end: "2026-04-21T10:00:00.000Z",
      taskIds: [4, 0, 4, 9],
    }, { signal: controller.signal });

    const init = fetchMock.mock.calls[0]?.[1] as RequestInit;
    expect(JSON.parse(String(init.body))).toEqual({
      metric: "task.throughput",
      aggregation: "avg",
      start: "2026-04-20T10:00:00.000Z",
      end: "2026-04-21T10:00:00.000Z",
      filters: { task_ids: [4, 9] },
    });
    expect(init.signal).toBe(controller.signal);
    expect(result.truncated).toBe(true);
    expect(result.stepSeconds).toBe(3600);
  });

  it("rejects a statistics payload that is not a series", async () => {
    fetchMock.mockResolvedValueOnce(envelope({ step_seconds: 900 }));
    await expect(api.queryTaskStatistics("token", {
      metric: "task.duration",
      aggregation: "p95",
      start: "2026-04-20T10:00:00.000Z",
      end: "2026-04-21T10:00:00.000Z",
    })).rejects.toMatchObject({ name: "TaskStatisticPayloadError" });
  });
});

describe("task failure summary", () => {
  const fetchMock = vi.fn();
  const api = { getTaskFailureSummary };

  beforeEach(() => {
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  function envelope(data: unknown) {
    return createMockResponse(200, JSON.stringify({ code: 200, message: "ok", data }));
  }

  it("maps a valid zero and nonzero safe-integer summary", async () => {
    fetchMock.mockResolvedValueOnce(envelope({ failed_tasks: 0, window_hours: 24 }));
    await expect(api.getTaskFailureSummary("token")).resolves.toEqual({
      failedTasks: 0,
      windowHours: 24,
    });

    fetchMock.mockResolvedValueOnce(envelope({ failed_tasks: 3, window_hours: 24 }));
    await expect(api.getTaskFailureSummary("token")).resolves.toEqual({
      failedTasks: 3,
      windowHours: 24,
    });

    fetchMock.mockResolvedValueOnce(envelope({ failed_tasks: Number.MAX_SAFE_INTEGER, window_hours: 24 }));
    await expect(api.getTaskFailureSummary("token")).resolves.toEqual({
      failedTasks: Number.MAX_SAFE_INTEGER,
      windowHours: 24,
    });
  });

  it.each([
    ["null", null],
    ["array", []],
    ["missing failed_tasks", { window_hours: 24 }],
    ["negative failed_tasks", { failed_tasks: -1, window_hours: 24 }],
    ["fractional failed_tasks", { failed_tasks: 1.5, window_hours: 24 }],
    ["string failed_tasks", { failed_tasks: "2", window_hours: 24 }],
    ["string zero failed_tasks", { failed_tasks: "0", window_hours: 24 }],
    ["unsafe integer failed_tasks", { failed_tasks: Number.MAX_SAFE_INTEGER + 1, window_hours: 24 }],
    ["missing window_hours", { failed_tasks: 1 }],
    ["window_hours not 24", { failed_tasks: 1, window_hours: 23 }],
    ["fractional window_hours", { failed_tasks: 1, window_hours: 24.5 }],
    ["string window_hours", { failed_tasks: 0, window_hours: "24" }],
    ["camelCase aliases", { failedTasks: 1, windowHours: 24 }],
  ])("rejects %s without coercing it to zero", async (_label, data) => {
    fetchMock.mockResolvedValueOnce(envelope(data));
    await expect(api.getTaskFailureSummary("token")).rejects.toMatchObject({
      name: "TaskFailureSummaryPayloadError",
      message: "invalid task failure summary payload",
    });
  });
});

describe("getRsyncVersioningErrorCode", () => {
  function reasonError(status: number, code: string, params: unknown = {}) {
    return new ApiError(status, "raw /private/secret", { code: status, data: { reason: { code, params } } });
  }

  it("accepts allowlisted preflight reasons only with their exact status and empty params", () => {
    expect(getRsyncVersioningErrorCode(reasonError(501, "local_source_required"))).toBe("local_source_required");
    expect(getRsyncVersioningErrorCode(reasonError(501, "local_target_required"))).toBe("local_target_required");
    expect(getRsyncVersioningErrorCode(reasonError(404, "repository_connection_required"))).toBe("repository_connection_required");
    expect(getRsyncVersioningErrorCode(reasonError(409, "hardlink_unavailable"))).toBe("hardlink_unavailable");
    expect(getRsyncVersioningErrorCode(reasonError(409, "filesystem_preflight_failed"))).toBe("filesystem_preflight_failed");
  });

  it("falls back to the status mapping for mismatched, parameterized, or unknown reasons", () => {
    expect(getRsyncVersioningErrorCode(reasonError(409, "local_source_required"))).toBe("conflict");
    expect(getRsyncVersioningErrorCode(reasonError(404, "hardlink_unavailable"))).toBe("not_found");
    expect(getRsyncVersioningErrorCode(reasonError(501, "repository_connection_required"))).toBe("unsupported");
    expect(getRsyncVersioningErrorCode(reasonError(409, "filesystem_preflight_failed", { path: "/private" }))).toBe("conflict");
    expect(getRsyncVersioningErrorCode(reasonError(409, "hardlink_unavailable", null))).toBe("conflict");
    expect(getRsyncVersioningErrorCode(reasonError(409, "hardlink_unavailable", []))).toBe("conflict");
    expect(getRsyncVersioningErrorCode(reasonError(403, "provider_private_detail"))).toBe("forbidden");
    expect(getRsyncVersioningErrorCode(new ApiError(503, "raw"))).toBe("request_failed");
  });

  it("keeps capability codes independent of the preflight status pairing", () => {
    expect(getRsyncVersioningErrorCode(reasonError(503, "repository_offline"))).toBe("repository_offline");
  });
});

describe("task mapping and batch trigger contract", () => {
  const fetchMock = vi.fn();
  const api = createTasksApi();

  beforeEach(() => {
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("binds protected and linked admissions to the confirmed revision on their respective routes", async () => {
    fetchMock.mockImplementation(async () => createMockResponse(202, JSON.stringify({ code: 202, data: { run_id: 42 } })));
    await expect(api.triggerTask("token", 9, "proof", "123", "456")).resolves.toEqual({ runId: 42 });
    expect(fetchMock).toHaveBeenCalledWith("/api/v1/tasks/9/trigger?expected_revision=123&expected_policy_revision=456", expect.objectContaining({
      method: "POST", headers: expect.objectContaining({ "X-Xirang-Step-Up": "proof" }),
    }));
    await expect(api.triggerLinkedBackup("token", 9, "123")).resolves.toEqual({ runId: 42 });
    expect(fetchMock).toHaveBeenCalledWith("/api/v1/tasks/9/trigger?mode=backup&expected_linked_revision=123", expect.objectContaining({ method: "POST" }));
  });

  it("maps optional Rsync publication preview fields and degrades unknown browse_state", async () => {
    fetchMock
      .mockResolvedValueOnce(createMockResponse(200, JSON.stringify({
        code: 0,
        message: "ok",
        data: {
          id: 201,
          name: "rsync-preview",
          status: "success",
          node_id: 1,
          executor_type: "rsync",
          rsync_publication: {
            mode: "legacy_mutable",
            state: "legacy",
            reason_code: "legacy",
            capability_revision: 3,
            task_revision: "100",
            seed_full_copy_required: false,
            local_versioning_supported: true,
            remote_versioning_supported: false,
            preview_recovery_point_id: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
            preview_browse_state: "browsable",
          },
        },
      })))
      .mockResolvedValueOnce(createMockResponse(200, JSON.stringify({
        code: 0,
        message: "ok",
        data: {
          id: 202,
          name: "rsync-unknown-browse",
          status: "success",
          node_id: 1,
          node: { id: 1, host: "backup.example.com" },
          executor_type: "rsync",
          rsync_publication: {
            mode: "legacy_mutable",
            state: "legacy",
            reason_code: "legacy",
            capability_revision: 3,
            task_revision: "101",
            seed_full_copy_required: false,
            local_versioning_supported: false,
            remote_versioning_supported: true,
            preview_recovery_point_id: "not-a-valid-32-hex-id",
            preview_browse_state: "browsable",
          },
        },
      })))
      .mockResolvedValueOnce(createMockResponse(200, JSON.stringify({
        code: 0,
        message: "ok",
        data: {
          id: 205,
          name: "rsync-unknown-browse",
          status: "success",
          node_id: 1,
          executor_type: "rsync",
          rsync_publication: {
            mode: "legacy_mutable",
            state: "legacy",
            reason_code: "legacy",
            capability_revision: 3,
            task_revision: "102",
            seed_full_copy_required: false,
            local_versioning_supported: true,
            remote_versioning_supported: "true",
            preview_recovery_point_id: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
            preview_browse_state: "corrupted_unknown",
          },
        },
      })));

    const first = await api.getTask("token", 201);
    expect(first.rsyncPublication).toEqual({
      mode: "legacy_mutable",
      state: "legacy",
      reasonCode: "legacy",
      capabilityRevision: 3,
      taskRevision: "100",
      seedFullCopyRequired: false,
      localVersioningSupported: true,
      remoteVersioningSupported: false,
      previewRecoveryPointId: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
      previewBrowseState: "browsable",
    });

    const second = await api.getTask("token", 202);
    expect(second.rsyncPublication?.localVersioningSupported).toBe(false);
    expect(second.isRemoteNode).toBe(true);
    expect(second.rsyncPublication?.remoteVersioningSupported).toBe(true);
    expect(second.rsyncPublication?.previewRecoveryPointId).toBeUndefined();
    expect(second.rsyncPublication?.previewBrowseState).toBeUndefined();

    const third = await api.getTask("token", 205);
    expect(third.rsyncPublication?.remoteVersioningSupported).toBeUndefined();
    expect(third.rsyncPublication?.previewRecoveryPointId).toBeUndefined();
    expect(third.rsyncPublication?.previewBrowseState).toBeUndefined();
  });

  it("does not fabricate startedAt/nextRunAt/activeProgress and validates ISO dates and remote node", async () => {
    fetchMock.mockResolvedValueOnce(createMockResponse(200, JSON.stringify({
      code: 0,
      message: "ok",
      data: {
        id: 203,
        name: "never-run",
        status: "success",
        node_id: 5,
        node: { id: 5, name: "remote-1", host: "10.0.0.5" },
        created_at: "2026-06-01T00:00:00Z",
        last_run_at: "2026-02-30T00:00:00Z",
        last_finished_at: "2026-06-01",
        next_run_at: "0",
      },
    })));

    const task = await api.getTask("token", 203);
    expect(task.startedAt).toBe("—");
    expect(task.nextRunAt).toBeUndefined();
    expect(task.activeProgress).toBeUndefined();
    expect(task.hasActiveRun).toBeUndefined();
    expect(task.createdAtIso).toBe("2026-06-01T00:00:00Z");
    expect(task.lastRunAtIso).toBeUndefined();
    expect(task.lastFinishedAtIso).toBeUndefined();
    expect(task.nextRunAtIso).toBeUndefined();
    expect(task.isRemoteNode).toBe(true);

    fetchMock.mockResolvedValueOnce(createMockResponse(200, JSON.stringify({
      code: 0,
      message: "ok",
      data: {
        id: 204,
        name: "active-local",
        status: "running",
        has_active_run: true,
        progress: 42,
        node_id: 1,
        node: { id: 1, name: "local", host: "  " },
        last_run_at: "2026-06-02T01:00:00Z",
        next_run_at: "2026-06-03T01:00:00Z",
      },
    })));

    const active = await api.getTask("token", 204);
    expect(active.activeProgress).toBe(42);
    expect(active.hasActiveRun).toBe(true);
    expect(active.isRemoteNode).toBe(false);
    expect(active.lastRunAtIso).toBe("2026-06-02T01:00:00Z");
    expect(active.nextRunAtIso).toBe("2026-06-03T01:00:00Z");
    expect(active.startedAt).not.toBe("—");
    expect(active.nextRunAt).toBeTruthy();
  });

  it("keeps the authoritative node_id when a write returns an unloaded zero node relation", async () => {
    fetchMock.mockResolvedValueOnce(createMockResponse(201, JSON.stringify({
      code: 0,
      message: "ok",
      data: {
        id: 901,
        name: "app-composed",
        status: "pending",
        executor_type: "composed",
        revision: "1",
        enabled: false,
        node_id: 1,
        node: { id: 0, name: "", host: "" },
        rsync_publication: {
          mode: "legacy_mutable",
          state: "legacy",
          reason_code: "legacy",
          capability_revision: 1,
          task_revision: "1",
          seed_full_copy_required: false,
        },
      },
    })));

    const created = await api.createTask("token", { name: "app-composed", nodeId: 1, executorType: "composed" });
    expect(created.nodeId).toBe(1);
    expect(created.nodeName).toBe("节点-1");
    expect(created.isRemoteNode).toBe(false);
    expect(created.rsyncPublication).toMatchObject({ mode: "legacy_mutable", state: "legacy" });

    fetchMock.mockResolvedValueOnce(createMockResponse(200, JSON.stringify({
      code: 0,
      message: "ok",
      data: { id: 902, name: "mismatch", status: "pending", node_id: 4, node: { id: 9, name: "other", host: "10.0.0.9" } },
    })));
    const mismatched = await api.getTask("token", 902);
    expect(mismatched.nodeId).toBe(4);
    expect(mismatched.nodeName).toBe("节点-4");
    expect(mismatched.isRemoteNode).toBe(false);

    fetchMock.mockResolvedValueOnce(createMockResponse(200, JSON.stringify({
      code: 0,
      message: "ok",
      data: { id: 903, name: "nested-only", status: "pending", node: { id: 6, name: " db-6 ", host: "10.0.0.6" } },
    })));
    const nestedOnly = await api.getTask("token", 903);
    expect(nestedOnly.nodeId).toBe(6);
    expect(nestedOnly.nodeName).toBe("db-6");
    expect(nestedOnly.isRemoteNode).toBe(true);
  });

  it("maps active admission independently from samples and preserves archive omission", async () => {
    const rows = [
      { id: 1, status: "pending", has_active_run: true },
      { id: 2, status: "success", has_active_run: true, progress: 0, archived_at: null },
      { id: 3, status: "running", has_active_run: false, progress: 35, archived_at: "2026-06-01T00:00:00Z" },
      { id: 4, status: "pending" },
    ];
    for (const row of rows) {
      fetchMock.mockResolvedValueOnce(createMockResponse(200, JSON.stringify({ code: 0, message: "ok", data: row })));
    }
    const pending = await api.getTask("token", 1);
    const zero = await api.getTask("token", 2);
    const inactive = await api.getTask("token", 3);
    const omitted = await api.getTask("token", 4);
    expect(pending.hasActiveRun).toBe(true);
    expect(pending.activeProgress).toBeUndefined();
    expect(zero).toMatchObject({ hasActiveRun: true, activeProgress: 0, archived: false });
    expect(inactive).toMatchObject({ hasActiveRun: false, archived: true });
    expect(inactive.activeProgress).toBeUndefined();
    expect(omitted.hasActiveRun).toBeUndefined();
    expect(omitted.archived).toBeUndefined();
  });

  it("only infers legacy activity from a progress sample on reads", async () => {
    const row = { id: 8, name: "legacy", status: "running", node_id: 1, revision: "20", progress: 0 };
    fetchMock.mockResolvedValue(createMockResponse(200, JSON.stringify({ code: 0, message: "ok", data: row })));
    expect((await api.getTask("token", 8)).hasActiveRun).toBe(true);
    expect((await api.updateTask("token", 8, { expectedRevision: "19", name: "legacy" })).hasActiveRun).toBeUndefined();
  });

  it("maps has_queued_execution strictly from boolean values without faking active run fields", async () => {
    const rows = [
      { id: 10, name: "queued-failed", status: "failed", has_active_run: false, has_queued_execution: true, progress: 50, active_run_status: "running", active_started_at: "2026-12-26T00:00:00Z" },
      { id: 11, name: "queued-omitted-active", status: "success", has_queued_execution: true },
      { id: 12, name: "old-pending", status: "pending", has_active_run: false },
      { id: 13, name: "explicit-false", status: "pending", has_active_run: false, has_queued_execution: false },
      { id: 14, name: "string-true", status: "pending", has_queued_execution: "true" },
      { id: 15, name: "number-one", status: "pending", has_queued_execution: 1 },
      { id: 16, name: "null-value", status: "pending", has_queued_execution: null },
      { id: 17, name: "mixed-active", status: "failed", has_active_run: true, active_run_status: "running", has_queued_execution: true, progress: 42 },
    ];
    fetchMock.mockResolvedValueOnce(createMockResponse(200, JSON.stringify({
      code: 0,
      message: "ok",
      data: rows,
      total: rows.length,
      page: 1,
      page_size: 100,
    })));
    const list = await api.getTasks("token");
    const byId = new Map(list.map((item) => [item.id, item]));

    expect(byId.get(10)).toMatchObject({ status: "failed", hasActiveRun: false, hasQueuedExecution: true });
    expect(byId.get(10)?.activeRunStatus).toBeUndefined();
    expect(byId.get(10)?.activeStartedAt).toBeUndefined();
    expect(byId.get(10)?.activeProgress).toBeUndefined();

    expect(byId.get(11)).toMatchObject({ status: "success", hasQueuedExecution: true });
    expect(byId.get(11)?.hasActiveRun).toBeUndefined();
    expect(byId.get(11)?.activeRunStatus).toBeUndefined();
    expect(byId.get(11)?.activeStartedAt).toBeUndefined();
    expect(byId.get(11)?.activeProgress).toBeUndefined();

    expect(byId.get(12)?.hasQueuedExecution).toBeUndefined();
    expect(byId.get(13)?.hasQueuedExecution).toBe(false);
    expect(byId.get(14)?.hasQueuedExecution).toBeUndefined();
    expect(byId.get(15)?.hasQueuedExecution).toBeUndefined();
    expect(byId.get(16)?.hasQueuedExecution).toBeUndefined();
    expect(byId.get(17)).toMatchObject({ hasActiveRun: true, activeRunStatus: "running", hasQueuedExecution: true, activeProgress: 42 });

    fetchMock.mockResolvedValueOnce(createMockResponse(200, JSON.stringify({
      code: 0,
      message: "ok",
      data: { id: 18, name: "detail-queued", status: "pending", has_active_run: false, has_queued_execution: true },
    })));
    const detail = await api.getTask("token", 18);
    expect(detail).toMatchObject({ hasActiveRun: false, hasQueuedExecution: true });
    expect(detail.activeRunStatus).toBeUndefined();
    expect(detail.activeStartedAt).toBeUndefined();
    expect(detail.activeProgress).toBeUndefined();

    fetchMock.mockResolvedValueOnce(createMockResponse(200, JSON.stringify({ code: 0, message: "ok", data: null })));
    await api.cancelTask("token", 18);
    expect(fetchMock).toHaveBeenLastCalledWith(
      expect.stringContaining("/tasks/18/cancel"),
      expect.objectContaining({ method: "POST" }),
    );
  });

  it("returns strict succeededTaskIds and keeps total when results omit items or coerce types", async () => {
    fetchMock.mockResolvedValueOnce(createMockResponse(200, JSON.stringify({
      code: 200,
      message: "ok",
      data: {
        total: 4,
        success_count: 4,
        results: [
          { task_id: 10, run_id: 501, error: "" },
          { task_id: 11, error: "任务已暂停" },
          { task_id: 12, run_id: 0, error: "" },
          { task_id: 13, run_id: true, error: "" },
          { task_id: 14, run_id: "505", error: "" },
          { task_id: 999, run_id: 600, error: "" },
          { task_id: true, run_id: 601, error: "" },
        ],
      },
    })));

    const res = await createTaskBatchTriggerApi().batchTriggerTasks("token", [10, 11, 12, 13, 14, 15], "proof-1");
    expect(fetchMock).toHaveBeenCalledWith("/api/v1/tasks/batch-trigger", expect.objectContaining({
      method: "POST",
      headers: expect.objectContaining({ Authorization: "Bearer token", "X-Xirang-Step-Up": "proof-1" }),
      body: JSON.stringify({ task_ids: [10, 11, 12, 13, 14, 15] }),
    }));
    expect(res).toEqual({
      total: 6,
      successCount: 1,
      triggered: 1,
      failed: 1,
      unconfirmed: 4,
      succeededTaskIds: [10],
      results: [
        { taskId: 10, runId: 501 },
        { taskId: 11, error: "任务已暂停" },
        { taskId: 12 },
        { taskId: 13 },
        { taskId: 14 },
      ],
    });
  });

  it("sends the exact confirmed revisions with a conditional batch", async () => {
    fetchMock.mockResolvedValueOnce(createMockResponse(200, JSON.stringify({ code: 200, message: "ok", data: { results: [] } })));
    await createTaskBatchTriggerApi().batchTriggerTasks("token", [10, 11], "proof", [
      { taskId: 10, expectedRevision: "9007199254740993", expectedPolicyRevision: "9007199254740995" },
      { taskId: 11, expectedRevision: "17" },
    ]);
    expect(fetchMock).toHaveBeenCalledWith("/api/v1/tasks/batch-trigger", expect.objectContaining({
      body: JSON.stringify({ task_ids: [10, 11], revisions: [
        { task_id: 10, expected_revision: "9007199254740993", expected_policy_revision: "9007199254740995" },
        { task_id: 11, expected_revision: "17" },
      ] }),
    }));
  });

  it("classifies 503 saved-but-schedule-sync-unavailable errors and rejects negative saved phrasing", () => {
    expect(
      isSavedScheduleSyncUnavailableError(new ApiError(503, "任务配置已保存，但定时调度暂不可用")),
    ).toBe(true);
    expect(
      isSavedScheduleSyncUnavailableError(new ApiError(503, "Task saved, schedule sync unavailable")),
    ).toBe(true);
    expect(
      isSavedScheduleSyncUnavailableError(new ApiError(503, "unavailable", { data: { saved: true } })),
    ).toBe(true);
    expect(
      isSavedScheduleSyncUnavailableError(new ApiError(503, "unavailable", { data: { schedule_sync_unavailable: true } })),
    ).toBe(true);

    expect(
      isSavedScheduleSyncUnavailableError(new ApiError(503, "Task not saved")),
    ).toBe(false);
    expect(
      isSavedScheduleSyncUnavailableError(new ApiError(503, "Task could not be saved")),
    ).toBe(false);
    expect(
      isSavedScheduleSyncUnavailableError(new ApiError(503, "Task wasn't saved")),
    ).toBe(false);
    expect(
      isSavedScheduleSyncUnavailableError(new ApiError(503, "Task couldn't be saved")),
    ).toBe(false);
    expect(
      isSavedScheduleSyncUnavailableError(new ApiError(503, "Changes are unsaved")),
    ).toBe(false);
    expect(
      isSavedScheduleSyncUnavailableError(new ApiError(503, "任务未保存，请重试")),
    ).toBe(false);
    expect(
      isSavedScheduleSyncUnavailableError(new ApiError(503, "任务未能保存")),
    ).toBe(false);
    expect(
      isSavedScheduleSyncUnavailableError(new ApiError(503, "Task saved", { data: { saved: false } })),
    ).toBe(false);
    expect(
      isSavedScheduleSyncUnavailableError(new ApiError(500, "Task saved")),
    ).toBe(false);
  });
});

describe("getTasks multi-page snapshot detection", () => {
  const fetchMock = vi.fn();
  const api = createTasksApi();

  beforeEach(() => {
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  function rawTask(id: number) {
    return {
      id,
      name: `task-${id}`,
      status: "success",
      revision: "100",
      node_id: 1,
      policy_id: 1,
    };
  }

  it("marks multi-page offset pagination results without marking single-page results", async () => {
    fetchMock.mockResolvedValueOnce(createMockResponse(200, JSON.stringify({
      code: 0,
      message: "ok",
      data: [rawTask(1), rawTask(2)],
      total: 2,
      page: 1,
      page_size: 100,
    })));

    const singlePage = await api.getTasks("token");
    expect(singlePage).toHaveLength(2);
    expect(isMultiPageTaskSnapshot(singlePage)).toBe(false);

    const page1Items = Array.from({ length: 100 }, (_, index) => rawTask(index + 1));
    fetchMock
      .mockResolvedValueOnce(createMockResponse(200, JSON.stringify({
        code: 0,
        message: "ok",
        data: page1Items,
        total: 101,
        page: 1,
        page_size: 100,
      })))
      .mockResolvedValueOnce(createMockResponse(200, JSON.stringify({
        code: 0,
        message: "ok",
        data: [],
        total: 100,
        page: 2,
        page_size: 100,
      })));

    const multiPage = await api.getTasks("token");
    expect(multiPage).toHaveLength(100);
    expect(isMultiPageTaskSnapshot(multiPage)).toBe(true);
  });
});
