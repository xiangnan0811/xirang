import { act, renderHook, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { ApiError, bumpAuthSessionGeneration } from "@/lib/api/core";
import type {
  AssetRef,
  BackupArchiveIndex,
  BackupArchiveMemberCreateResult,
  BackupArchiveMemberStatus,
  BackupExportDownloadTicket,
} from "@/types/domain";

import { useBackupArchive, type BackupArchiveApi, type BackupArchiveReceipt } from "./use-backup-archive";

const ref: AssetRef = { recoveryPointId: "a".repeat(32), entryId: "b".repeat(64) };
const replacementRef: AssetRef = { recoveryPointId: "1".repeat(32), entryId: "2".repeat(64) };
const memberId = "c".repeat(32);
const parentMemberId = "f".repeat(32);
const requestId = "d".repeat(32);
const revision = "e".repeat(64);

const index: BackupArchiveIndex = {
  schemaVersion: 1,
  indexRevision: revision,
  expiresAt: new Date(Date.now() + 60_000).toISOString(),
  entries: [{ id: memberId, parentId: null, displayName: "member.txt", type: "file", size: 12, mediaType: "text/plain", warning: "none" }],
};

function status(overrides: Partial<BackupArchiveMemberStatus> = {}): BackupArchiveMemberStatus {
  return {
    schemaVersion: 1,
    requestId,
    state: "failed",
    failureProduct: "limit",
    fallback: { action: "download_original", reason: null },
    retryable: false,
    terminal: true,
    ...overrides,
  };
}

function api(): BackupArchiveApi {
  return {
    listIndex: vi.fn().mockResolvedValue(index),
    create: vi.fn().mockResolvedValue({ schemaVersion: 1, requestId, state: "queued" }),
    status: vi.fn().mockResolvedValue(status()),
    cancel: vi.fn(),
    issueTicket: vi.fn(),
  };
}

function downloadTicket(): BackupExportDownloadTicket {
  return {
    schemaVersion: 1,
    contentUrl: `/api/v1/asset-content/${"f".repeat(32)}`,
    contentType: "text/plain",
    contentLength: 12,
    etag: '"member-etag"',
    range: "none",
    expiresAt: new Date(Date.now() + 60_000).toISOString(),
    idleExpiresAt: new Date(Date.now() + 30_000).toISOString(),
  };
}

describe("useBackupArchive", () => {
  afterEach(() => vi.useRealTimers());

  it("keeps the exact secure-transport member ticket denial distinct", async () => {
    const archiveApi = api();
    vi.mocked(archiveApi.status).mockResolvedValue(status({
      state: "ready",
      failureProduct: null,
      fallback: { action: null, reason: null },
    }));
    vi.mocked(archiveApi.issueTicket).mockRejectedValue(new ApiError(503, "localized", {
      data: { reason: { code: "secure_transport_required", params: {} } },
    }));
    const { result } = renderHook(() => useBackupArchive({
      token: "token",
      role: "operator",
      totpEnabled: true,
      authTransitioning: false,
      ref,
      ensureStepUpProof: vi.fn().mockResolvedValue("fresh-proof"),
      api: archiveApi,
      onPrepareDownload: vi.fn(),
    }));

    await act(async () => result.current.open());
    await act(async () => result.current.create(memberId));
    await act(async () => result.current.download());

    expect(result.current.state.error).toBe("secure_transport_required");
    expect(JSON.stringify(result.current.state)).not.toContain("localized");
  });

  it("does not request a member download proof when step-up is disabled", async () => {
    const archiveApi = api();
    const ensureStepUpProof = vi.fn().mockResolvedValue("fresh-proof");
    vi.mocked(archiveApi.status).mockResolvedValue(status({
      state: "ready",
      failureProduct: null,
      fallback: { action: null, reason: null },
    }));
    const { result } = renderHook(() => useBackupArchive({
      token: "token",
      role: "operator",
      totpEnabled: false,
      authTransitioning: false,
      ref,
      ensureStepUpProof,
      api: archiveApi,
      onPrepareDownload: vi.fn(),
    }));
    await act(async () => result.current.open());
    await act(async () => result.current.create(memberId));
    await act(async () => result.current.download());
    expect(ensureStepUpProof).not.toHaveBeenCalled();
    expect(archiveApi.issueTicket).not.toHaveBeenCalled();
    expect(result.current.state.error).toBe("totp_required");
  });

  it("does not issue a member ticket after the auth generation changes", async () => {
    const archiveApi = api();
    const ensureStepUpProof = vi.fn(async () => {
      bumpAuthSessionGeneration();
      return "stale-proof";
    });
    vi.mocked(archiveApi.status).mockResolvedValue(status({
      state: "ready",
      failureProduct: null,
      fallback: { action: null, reason: null },
    }));
    const { result } = renderHook(() => useBackupArchive({
      token: "token",
      role: "operator",
      totpEnabled: true,
      authTransitioning: false,
      ref,
      ensureStepUpProof,
      api: archiveApi,
      onPrepareDownload: vi.fn(),
    }));
    await act(async () => result.current.open());
    await act(async () => result.current.create(memberId));
    await act(async () => result.current.download());
    expect(archiveApi.issueTicket).not.toHaveBeenCalled();
  });

  it("binds a member job to the returned index revision and one-hop member id", async () => {
    const archiveApi = api();
    const { result } = renderHook(() => useBackupArchive({
      token: "token",
      role: "admin",
      ref,
      api: archiveApi,
      onPrepareDownload: vi.fn(),
    }));

    await act(async () => result.current.open());
    await act(async () => result.current.create(memberId));

    expect(archiveApi.create).toHaveBeenCalledWith(
      "token",
      ref,
      revision,
      memberId,
      expect.any(String),
      expect.any(AbortSignal),
    );
    expect(archiveApi.status).toHaveBeenCalledWith(
      "token",
      ref,
      revision,
      requestId,
      expect.any(AbortSignal),
    );
    expect(result.current.state.status?.failureProduct).toBe("limit");
  });

  it("replaces an active poll timer on reload and stops after a terminal status", async () => {
    vi.useFakeTimers();
    const archiveApi = api();
    const active = status({
      state: "queued",
      failureProduct: null,
      fallback: { action: null, reason: null },
      terminal: false,
    });
    const terminal = status({
      state: "canceled",
      failureProduct: null,
      fallback: { action: null, reason: null },
      terminal: true,
    });
    vi.mocked(archiveApi.status)
      .mockResolvedValueOnce(active)
      .mockResolvedValueOnce(active)
      .mockResolvedValue(terminal);
    const { result } = renderHook(() => useBackupArchive({
      token: "token",
      role: "admin",
      ref,
      api: archiveApi,
      onPrepareDownload: vi.fn(),
    }));

    await act(async () => result.current.open());
    await act(async () => result.current.create(memberId));
    expect(archiveApi.status).toHaveBeenCalledTimes(1);

    await act(async () => result.current.reload());
    expect(archiveApi.status).toHaveBeenCalledTimes(2);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(1_000);
    });
    expect(archiveApi.status).toHaveBeenCalledTimes(3);
    expect(result.current.state.phase).toBe("terminal");

    await act(async () => {
      await vi.advanceTimersByTimeAsync(1_000);
    });
    expect(archiveApi.status).toHaveBeenCalledTimes(3);
  });

  it("keeps archive API calls bound to the selected identity after an equivalent caller ref is replaced", async () => {
    const archiveApi = api();
    const initialRef = { ...ref };
    const replacementRef = { ...ref };
    const { result, rerender } = renderHook(
      ({ refValue }) => useBackupArchive({
        token: "token",
        role: "admin",
        ref: refValue,
        api: archiveApi,
        onPrepareDownload: vi.fn(),
      }),
      { initialProps: { refValue: initialRef } },
    );

    rerender({ refValue: replacementRef });
    initialRef.entryId = "f".repeat(64);

    await act(async () => result.current.open());

    expect(archiveApi.listIndex).toHaveBeenCalledWith("token", ref, expect.any(AbortSignal));
  });

  it("keeps the member download action stable when an equivalent selection ref is replaced", () => {
    const archiveApi = api();
    const ensureStepUpProof = vi.fn();
    const onPrepareDownload = vi.fn();
    const { result, rerender } = renderHook(
      ({ refValue }) => useBackupArchive({
        token: "token",
        role: "operator",
      totpEnabled: true,
      authTransitioning: false,
        ref: refValue,
        ensureStepUpProof,
        api: archiveApi,
        onPrepareDownload,
      }),
      { initialProps: { refValue: { ...ref } } },
    );
    const initialDownload = result.current.download;

    rerender({ refValue: { ...ref } });

    expect(result.current.download).toBe(initialDownload);
  });

  it("drops a pending archive index response when the semantic asset changes", async () => {
    const archiveApi = api();
    let resolveIndex: (value: BackupArchiveIndex) => void = () => {
      throw new Error("archive index request did not begin");
    };
    const pendingIndex = new Promise<BackupArchiveIndex>((resolve) => {
      resolveIndex = resolve;
    });
    let indexSignal: AbortSignal | undefined;
    vi.mocked(archiveApi.listIndex).mockImplementation((_token, _ref, signal) => {
      indexSignal = signal;
      return pendingIndex;
    });
    const { result, rerender } = renderHook(
      ({ refValue }) => useBackupArchive({
        token: "token",
        role: "admin",
        ref: refValue,
        api: archiveApi,
        onPrepareDownload: vi.fn(),
      }),
      { initialProps: { refValue: { ...ref } } },
    );

    let opening: Promise<void> | undefined;
    act(() => {
      opening = result.current.open();
    });
    await waitFor(() => expect(archiveApi.listIndex).toHaveBeenCalledTimes(1));

    rerender({ refValue: replacementRef });
    resolveIndex(index);
    await act(async () => {
      await opening;
    });

    expect(result.current.state).toMatchObject({ phase: "closed", index: null, requestId: null, status: null });
    expect(indexSignal?.aborted).toBe(true);
  });

  it("does not cancel a late create when the selected asset changes", async () => {
    const archiveApi = api();
    let resolveCreate!: (value: BackupArchiveMemberCreateResult) => void;
    vi.mocked(archiveApi.create).mockReturnValue(new Promise((resolve) => { resolveCreate = resolve; }));
    const { result, rerender } = renderHook(({ refValue }) => useBackupArchive({
      token: "token", role: "admin", ref: refValue, api: archiveApi, onPrepareDownload: vi.fn(),
    }), { initialProps: { refValue: ref } });
    await act(async () => result.current.open());
    let creating!: Promise<void>;
    act(() => { creating = result.current.create(memberId); });
    await waitFor(() => expect(archiveApi.create).toHaveBeenCalledTimes(1));
    rerender({ refValue: replacementRef });
    await act(async () => { resolveCreate({ schemaVersion: 1, requestId, state: "queued" }); await creating; });
    expect(archiveApi.cancel).not.toHaveBeenCalled();
    expect(archiveApi.status).not.toHaveBeenCalled();
    expect(result.current.state.phase).toBe("closed");
  });

  it("drops a pending member status response when the semantic asset changes", async () => {
    const archiveApi = api();
    let resolveStatus: (value: BackupArchiveMemberStatus) => void = () => {
      throw new Error("archive status request did not begin");
    };
    const pendingStatus = new Promise<BackupArchiveMemberStatus>((resolve) => {
      resolveStatus = resolve;
    });
    let statusSignal: AbortSignal | undefined;
    vi.mocked(archiveApi.status).mockImplementation((_token, _ref, _revision, _requestId, signal) => {
      statusSignal = signal;
      return pendingStatus;
    });
    const oldRef = { ...ref };
    const { result, rerender } = renderHook(
      ({ refValue, tokenValue }) => useBackupArchive({
        token: tokenValue,
        role: "admin",
        ref: refValue,
        api: archiveApi,
        onPrepareDownload: vi.fn(),
      }),
      { initialProps: { refValue: oldRef, tokenValue: "old-token" } },
    );

    await act(async () => result.current.open());
    let creating: Promise<void> | undefined;
    act(() => {
      creating = result.current.create(memberId);
    });
    await waitFor(() => expect(archiveApi.status).toHaveBeenCalledTimes(1));

    rerender({ refValue: replacementRef, tokenValue: "new-token" });
    resolveStatus(status());
    await act(async () => {
      await creating;
    });

    expect(statusSignal?.aborted).toBe(true);
    expect(archiveApi.cancel).not.toHaveBeenCalled();
    expect(result.current.state).toMatchObject({ phase: "closed", index: null, requestId: null, status: null });
  });

  it("preserves an in-flight index request when a new ref object has the same semantic ids", async () => {
    const archiveApi = api();
    let resolveIndex: (value: BackupArchiveIndex) => void = () => {
      throw new Error("archive index request did not begin");
    };
    const pendingIndex = new Promise<BackupArchiveIndex>((resolve) => {
      resolveIndex = resolve;
    });
    let indexSignal: AbortSignal | undefined;
    vi.mocked(archiveApi.listIndex).mockImplementation((_token, _ref, signal) => {
      indexSignal = signal;
      return pendingIndex;
    });
    const { result, rerender } = renderHook(
      ({ refValue }) => useBackupArchive({
        token: "token",
        role: "admin",
        ref: refValue,
        api: archiveApi,
        onPrepareDownload: vi.fn(),
      }),
      { initialProps: { refValue: { ...ref } } },
    );

    let opening: Promise<void> | undefined;
    act(() => {
      opening = result.current.open();
    });
    await waitFor(() => expect(archiveApi.listIndex).toHaveBeenCalledTimes(1));

    rerender({ refValue: { ...ref } });
    expect(indexSignal?.aborted).toBe(false);
    expect(result.current.state.phase).toBe("indexing");

    resolveIndex(index);
    await act(async () => {
      await opening;
    });

    expect(result.current.state).toMatchObject({ phase: "review", index });
  });

  it("coalesces concurrent member creates into one durable request and idempotency key", async () => {
    const archiveApi = api();
    let resolveCreate: (value: Awaited<ReturnType<BackupArchiveApi["create"]>>) => void = () => {
      throw new Error("archive create did not begin");
    };
    let resolveCreateStarted: () => void = () => {
      throw new Error("archive create did not begin");
    };
    const pendingCreate = new Promise<Awaited<ReturnType<BackupArchiveApi["create"]>>>((resolve) => {
      resolveCreate = resolve;
    });
    const createStarted = new Promise<void>((resolve) => {
      resolveCreateStarted = resolve;
    });
    const idempotencyKeys: string[] = [];
    let createSignal: AbortSignal | undefined;
    vi.mocked(archiveApi.create).mockImplementation((_token, _ref, _revision, _memberId, idempotencyKey, signal) => {
      idempotencyKeys.push(idempotencyKey);
      createSignal = signal;
      resolveCreateStarted();
      return pendingCreate;
    });
    const { result } = renderHook(() => useBackupArchive({
      token: "token",
      role: "admin",
      ref,
      api: archiveApi,
      onPrepareDownload: vi.fn(),
    }));

    await act(async () => result.current.open());

    let firstCreate: Promise<void> | undefined;
    let secondCreate: Promise<void> | undefined;
    act(() => {
      firstCreate = result.current.create(memberId);
    });
    await act(async () => {
      await createStarted;
    });
    act(() => {
      secondCreate = result.current.create(memberId);
    });

    try {
      expect(archiveApi.create).toHaveBeenCalledTimes(1);
      expect(idempotencyKeys).toHaveLength(1);
      expect(createSignal?.aborted).toBe(false);
      expect(result.current.state.phase).toBe("creating");
      expect(result.current.state.error).toBeNull();
    } finally {
      resolveCreate({ schemaVersion: 1, requestId, state: "queued" });
      await act(async () => {
        await Promise.all([firstCreate, secondCreate]);
      });
    }
    expect(result.current.state.status?.requestId).toBe(requestId);
  });

  it.each(["callback", "browser anchor"] as const)("clears the in-memory ticket after %s handoff", async (handoff) => {
    const archiveApi = api();
    const ticket = downloadTicket();
    const onDownloadTicket = vi.fn();
    const click = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => undefined);
    vi.mocked(archiveApi.status).mockResolvedValue(status({
      state: "ready",
      failureProduct: null,
      fallback: { action: null, reason: null },
    }));
    vi.mocked(archiveApi.issueTicket).mockResolvedValue(ticket);
    try {
      const { result } = renderHook(() => useBackupArchive({
        token: "token",
        role: "operator",
      totpEnabled: true,
      authTransitioning: false,
        ref,
        ensureStepUpProof: vi.fn().mockResolvedValue("fresh-member-proof"),
        api: archiveApi,
        onPrepareDownload: vi.fn(),
        onDownloadTicket: handoff === "callback" ? onDownloadTicket : undefined,
      }));

      await act(async () => result.current.open());
      await act(async () => result.current.create(memberId));
      await act(async () => result.current.download());

      expect(result.current.state.ticket).toBeNull();
      if (handoff === "callback") {
        expect(onDownloadTicket).toHaveBeenCalledWith(ticket);
        expect(click).not.toHaveBeenCalled();
        return;
      }

      const clickedAnchor = click.mock.instances[click.mock.instances.length - 1];
      expect(clickedAnchor).toBeInstanceOf(HTMLAnchorElement);
      if (!(clickedAnchor instanceof HTMLAnchorElement)) throw new Error("member download anchor was not clicked");
      expect(clickedAnchor.href).toBe(new URL(ticket.contentUrl, window.location.href).href);
    } finally {
      click.mockRestore();
    }
  });

  it.each([
    ["a network failure", () => new TypeError("network unavailable")],
    ["an ambiguous 500 response", () => new ApiError(500, "archive member create outcome unavailable")],
  ])("retains the selected member without replay after %s", async (_description, failure) => {
    const archiveApi = api();
    vi.mocked(archiveApi.create).mockRejectedValue(failure());
    const { result } = renderHook(() => useBackupArchive({
      token: "token", role: "admin", ref, api: archiveApi, onPrepareDownload: vi.fn(),
    }));
    await act(async () => result.current.open());
    await act(async () => result.current.create(memberId));
    expect(result.current.state).toMatchObject({ phase: "error", error: "create_unknown", selectedMemberId: memberId, index, requestId: null });
    await act(async () => result.current.reload());
    expect(archiveApi.create).toHaveBeenCalledTimes(1);
    expect(archiveApi.listIndex).toHaveBeenCalledTimes(1);
    expect(archiveApi.cancel).not.toHaveBeenCalled();
  });

  it("does not request a member proof or ticket when download permission is known false", async () => {
    const archiveApi = api();
    const ensureStepUpProof = vi.fn().mockResolvedValue("fresh-member-proof");
    vi.mocked(archiveApi.status).mockResolvedValue(status({
      state: "ready",
      failureProduct: null,
      fallback: { action: null, reason: null },
    }));
    const { result } = renderHook(() => useBackupArchive({
      token: "token",
      role: "operator",
      totpEnabled: true,
      authTransitioning: false,
      ref,
      ensureStepUpProof,
      api: archiveApi,
      downloadAllowed: false,
      onPrepareDownload: vi.fn(),
    }));

    await act(async () => result.current.open());
    await act(async () => result.current.create(memberId));
    await act(async () => result.current.download());

    expect(ensureStepUpProof).not.toHaveBeenCalled();
    expect(archiveApi.issueTicket).not.toHaveBeenCalled();
  });

  it("does not issue a member ticket when download permission becomes known false during proof", async () => {
    const archiveApi = api();
    vi.mocked(archiveApi.status).mockResolvedValue(status({
      state: "ready",
      failureProduct: null,
      fallback: { action: null, reason: null },
    }));
    vi.mocked(archiveApi.issueTicket).mockResolvedValue(downloadTicket());
    let resolveProof: (proof: string) => void = () => {
      throw new Error("member proof did not begin");
    };
    const proof = new Promise<string>((resolve) => {
      resolveProof = resolve;
    });
    const ensureStepUpProof = vi.fn().mockReturnValue(proof);
    const { result, rerender } = renderHook(
      ({ downloadAllowed }) => useBackupArchive({
        token: "token",
        role: "operator",
      totpEnabled: true,
      authTransitioning: false,
        ref,
        ensureStepUpProof,
        api: archiveApi,
        downloadAllowed,
        onPrepareDownload: vi.fn(),
      }),
      { initialProps: { downloadAllowed: true } },
    );

    await act(async () => result.current.open());
    await act(async () => result.current.create(memberId));
    let downloading: Promise<void> | undefined;
    act(() => {
      downloading = result.current.download();
    });
    rerender({ downloadAllowed: false });
    resolveProof("fresh-member-proof");
    await act(async () => {
      await downloading;
    });

    expect(archiveApi.issueTicket).not.toHaveBeenCalled();
  });

  it("does not hand off a member ticket when download permission becomes known false during issuance", async () => {
    const archiveApi = api();
    const onDownloadTicket = vi.fn();
    vi.mocked(archiveApi.status).mockResolvedValue(status({
      state: "ready",
      failureProduct: null,
      fallback: { action: null, reason: null },
    }));
    let resolveTicket: (value: BackupExportDownloadTicket) => void = () => {
      throw new Error("member ticket did not begin");
    };
    const pendingTicket = new Promise<BackupExportDownloadTicket>((resolve) => {
      resolveTicket = resolve;
    });
    vi.mocked(archiveApi.issueTicket).mockReturnValue(pendingTicket);
    const { result, rerender } = renderHook(
      ({ downloadAllowed }) => useBackupArchive({
        token: "token",
        role: "operator",
      totpEnabled: true,
      authTransitioning: false,
        ref,
        ensureStepUpProof: vi.fn().mockResolvedValue("fresh-member-proof"),
        api: archiveApi,
        downloadAllowed,
        onPrepareDownload: vi.fn(),
        onDownloadTicket,
      }),
      { initialProps: { downloadAllowed: true } },
    );

    await act(async () => result.current.open());
    await act(async () => result.current.create(memberId));
    let downloading: Promise<void> | undefined;
    act(() => {
      downloading = result.current.download();
    });
    await waitFor(() => expect(archiveApi.issueTicket).toHaveBeenCalledTimes(1));

    rerender({ downloadAllowed: false });
    resolveTicket(downloadTicket());
    await act(async () => {
      await downloading;
    });

    expect(onDownloadTicket).not.toHaveBeenCalled();
    expect(result.current.state.ticket).toBeNull();
  });

  it("clears a previous ticket error after a later member download succeeds", async () => {
    const archiveApi = api();
    const onDownloadTicket = vi.fn();
    vi.mocked(archiveApi.status).mockResolvedValue(status({
      state: "ready",
      failureProduct: null,
      fallback: { action: null, reason: null },
    }));
    const expectedTicket = downloadTicket();
    vi.mocked(archiveApi.issueTicket)
      .mockRejectedValueOnce(new Error("member ticket unavailable"))
      .mockResolvedValueOnce(expectedTicket);
    const { result } = renderHook(() => useBackupArchive({
      token: "token",
      role: "operator",
      totpEnabled: true,
      authTransitioning: false,
      ref,
      ensureStepUpProof: vi.fn().mockResolvedValue("fresh-member-proof"),
      api: archiveApi,
      onPrepareDownload: vi.fn(),
      onDownloadTicket,
    }));

    await act(async () => result.current.open());
    await act(async () => result.current.create(memberId));
    await act(async () => result.current.download());
    expect(result.current.state.error).toBe("unavailable");

    await act(async () => result.current.download());

    expect(onDownloadTicket).toHaveBeenCalledWith(expectedTicket);
    expect(result.current.state.error).toBeNull();
    expect(result.current.state.ticket).toBeNull();
  });

  it.each(["dismiss", "unmount", "reopen"] as const)("does not cancel an active request on %s", async (action) => {
    const archiveApi = api();
    vi.mocked(archiveApi.status).mockResolvedValue(status({ state: "queued", terminal: false }));
    const hook = renderHook(() => useBackupArchive({
      token: "token", role: "admin", ref, api: archiveApi, onPrepareDownload: vi.fn(),
    }));
    await act(async () => hook.result.current.open());
    await act(async () => hook.result.current.create(memberId));
    if (action === "dismiss") act(() => hook.result.current.dismiss());
    if (action === "unmount") hook.unmount();
    if (action === "reopen") await act(async () => hook.result.current.open());
    expect(archiveApi.cancel).not.toHaveBeenCalled();
    expect(archiveApi.create).toHaveBeenCalledTimes(1);
  });

  it.each(["before", "after"] as const)("recovers a receipt resolved %s reopening without another create", async (timing) => {
    const archiveApi = api();
    const receiptRef: { current: BackupArchiveReceipt | null } = { current: null };
    let resolveCreate!: (value: BackupArchiveMemberCreateResult) => void;
    vi.mocked(archiveApi.create).mockReturnValue(new Promise((resolve) => { resolveCreate = resolve; }));
    const options = { token: "token", role: "admin" as const, ref, api: archiveApi, receiptRef, onPrepareDownload: vi.fn() };
    const first = renderHook(() => useBackupArchive(options));
    await act(async () => first.result.current.open());
    let creating!: Promise<void>;
    act(() => { creating = first.result.current.create(memberId); });
    await waitFor(() => expect(archiveApi.create).toHaveBeenCalledTimes(1));
    first.unmount();
    if (timing === "before") {
      await act(async () => { resolveCreate({ schemaVersion: 1, requestId, state: "queued" }); await creating; });
    }
    const reopened = renderHook(() => useBackupArchive(options));
    let opening!: Promise<void>;
    act(() => { opening = reopened.result.current.open(); });
    if (timing === "after") {
      expect(reopened.result.current.state).toMatchObject({ phase: "creating", selectedMemberId: memberId });
      await act(async () => { resolveCreate({ schemaVersion: 1, requestId, state: "queued" }); await creating; });
    }
    await act(async () => { await opening; });
    expect(archiveApi.create).toHaveBeenCalledTimes(1);
    expect(archiveApi.cancel).not.toHaveBeenCalled();
    expect(archiveApi.status).toHaveBeenCalledWith("token", ref, revision, requestId, expect.any(AbortSignal));
    expect(reopened.result.current.state).toMatchObject({ phase: "terminal", selectedMemberId: memberId, requestId });
  });

  it("reloads the current index when an old request no longer exists", async () => {
    const archiveApi = api();
    vi.mocked(archiveApi.status).mockRejectedValueOnce(new ApiError(404, "not found"));
    vi.mocked(archiveApi.listIndex).mockResolvedValueOnce(index).mockResolvedValue({ ...index, indexRevision: "f".repeat(64) });
    const { result } = renderHook(() => useBackupArchive({ token: "token", role: "admin", ref, api: archiveApi, onPrepareDownload: vi.fn() }));
    await act(async () => result.current.open());
    await act(async () => result.current.create(memberId));
    expect(result.current.state).toMatchObject({ phase: "error", error: "not_found", requestId: null, index: null });
    await act(async () => result.current.reload());
    expect(result.current.state.index?.indexRevision).toBe("f".repeat(64));
    expect(archiveApi.create).toHaveBeenCalledOnce();
    expect(archiveApi.status).toHaveBeenCalledOnce();
  });

  it("retains an unknown create outcome when reopened", async () => {
    const archiveApi = api();
    const receiptRef: { current: BackupArchiveReceipt | null } = { current: null };
    let rejectCreate!: (error: unknown) => void;
    vi.mocked(archiveApi.create).mockReturnValue(new Promise((_resolve, reject) => { rejectCreate = reject; }));
    const options = { token: "token", role: "admin" as const, ref, api: archiveApi, receiptRef, onPrepareDownload: vi.fn() };
    const first = renderHook(() => useBackupArchive(options));
    await act(async () => first.result.current.open());
    let creating!: Promise<void>;
    act(() => { creating = first.result.current.create(memberId); });
    await waitFor(() => expect(archiveApi.create).toHaveBeenCalledTimes(1));
    first.unmount();
    await act(async () => { rejectCreate(new TypeError("connection lost")); await creating; });
    const reopened = renderHook(() => useBackupArchive(options));
    await act(async () => reopened.result.current.open());
    expect(reopened.result.current.state).toMatchObject({ phase: "error", error: "create_unknown", selectedMemberId: memberId });
    expect(archiveApi.create).toHaveBeenCalledTimes(1);
    expect(archiveApi.cancel).not.toHaveBeenCalled();
  });

  it("waits for a pending cancel before checking the original request on reopen", async () => {
    const archiveApi = api();
    const receiptRef: { current: BackupArchiveReceipt | null } = { current: null };
    vi.mocked(archiveApi.status).mockResolvedValue(status({ state: "queued", terminal: false }));
    let rejectCancel!: (error: unknown) => void;
    vi.mocked(archiveApi.cancel).mockReturnValue(new Promise((_resolve, reject) => { rejectCancel = reject; }));
    const options = { token: "token", role: "admin" as const, ref, api: archiveApi, receiptRef, onPrepareDownload: vi.fn() };
    const first = renderHook(() => useBackupArchive(options));
    await act(async () => first.result.current.open());
    await act(async () => first.result.current.create(memberId));
    let canceling!: Promise<void>;
    act(() => { canceling = first.result.current.cancel(); });
    await waitFor(() => expect(archiveApi.cancel).toHaveBeenCalledTimes(1));
    first.unmount();
    vi.mocked(archiveApi.status).mockRejectedValueOnce(new TypeError("status unavailable"));
    const reopened = renderHook(() => useBackupArchive(options));
    let opening!: Promise<void>;
    act(() => { opening = reopened.result.current.open(); });
    await act(async () => { rejectCancel(new TypeError("connection lost")); await Promise.all([canceling, opening]); });
    expect(reopened.result.current.state).toMatchObject({ phase: "error", error: "cancel_unknown", requestId });
    await act(async () => reopened.result.current.cancel());
    expect(archiveApi.cancel).toHaveBeenCalledTimes(1);
  });

  it("does not recover a receipt across authentication generations", async () => {
    const archiveApi = api();
    const receiptRef: { current: BackupArchiveReceipt | null } = { current: null };
    const options = { token: "token", role: "admin" as const, ref, api: archiveApi, receiptRef, onPrepareDownload: vi.fn() };
    const first = renderHook(() => useBackupArchive(options));
    await act(async () => first.result.current.open());
    await act(async () => first.result.current.create(memberId));
    first.unmount();
    vi.mocked(archiveApi.status).mockClear();
    bumpAuthSessionGeneration();
    const reopened = renderHook(() => useBackupArchive(options));
    await act(async () => reopened.result.current.open());
    expect(reopened.result.current.state).toMatchObject({ phase: "review", requestId: null });
    expect(archiveApi.status).not.toHaveBeenCalled();
    expect(archiveApi.cancel).not.toHaveBeenCalled();
  });

  it("checks status after an ambiguous cancellation without resending it", async () => {
    const archiveApi = api();
    vi.mocked(archiveApi.status).mockResolvedValue(status({ state: "queued", terminal: false }));
    vi.mocked(archiveApi.cancel).mockRejectedValue(new TypeError("connection lost"));
    const { result } = renderHook(() => useBackupArchive({
      token: "token", role: "admin", ref, api: archiveApi, onPrepareDownload: vi.fn(),
    }));
    await act(async () => result.current.open());
    await act(async () => result.current.create(memberId));
    await act(async () => result.current.cancel());
    expect(result.current.state).toMatchObject({ phase: "error", error: "cancel_unknown", requestId, selectedMemberId: memberId });
    await act(async () => result.current.cancel());
    expect(archiveApi.cancel).toHaveBeenCalledTimes(1);
    vi.mocked(archiveApi.status).mockRejectedValueOnce(new TypeError("status unavailable"));
    await act(async () => result.current.reload());
    expect(result.current.state.error).toBe("cancel_unknown");
    await act(async () => result.current.cancel());
    expect(archiveApi.cancel).toHaveBeenCalledTimes(1);
    await act(async () => result.current.reload());
    expect(archiveApi.status).toHaveBeenLastCalledWith("token", ref, revision, requestId, expect.any(AbortSignal));
    expect(result.current.state).toMatchObject({ phase: "active", error: null, requestId });
  });

  it("accepts one opaque child member without turning its hierarchy into a nested chain", async () => {
    const archiveApi = api();
    vi.mocked(archiveApi.listIndex).mockResolvedValue({
      ...index,
      entries: [
        { id: parentMemberId, parentId: null, displayName: "folder", type: "file", size: 0, mediaType: "application/octet-stream", warning: "none" },
        { ...index.entries[0], parentId: parentMemberId },
      ],
    });
    const { result } = renderHook(() => useBackupArchive({
      token: "token",
      role: "admin",
      ref,
      api: archiveApi,
      onPrepareDownload: vi.fn(),
    }));

    await act(async () => result.current.open());
    await act(async () => result.current.create(memberId));

    expect(archiveApi.create).toHaveBeenCalledWith(
      "token",
      ref,
      revision,
      memberId,
      expect.any(String),
      expect.any(AbortSignal),
    );
  });

  it.each(["encrypted", "unsupported", "limit"] as const)(
    "delegates closed %s fallback only when the existing original download plane is available",
    async (failureProduct) => {
    const archiveApi = api();
    vi.mocked(archiveApi.status).mockResolvedValue(status({ failureProduct }));
    const onPrepareDownload = vi.fn();
    const { result } = renderHook(() => useBackupArchive({
      token: "token",
      role: "admin",
      ref,
      api: archiveApi,
      contentAvailable: true,
      downloadAllowed: true,
      online: true,
      onPrepareDownload,
    }));
    await act(async () => result.current.open());
    await act(async () => result.current.create(memberId));

    await act(async () => result.current.downloadOriginal());
    expect(onPrepareDownload).toHaveBeenCalledWith(ref);
    },
  );

  it("keeps the same closed reason when original download permission or availability is missing", async () => {
    const archiveApi = api();
    const onPrepareDownload = vi.fn();
    const { result } = renderHook(() => useBackupArchive({
      token: "token",
      role: "admin",
      ref,
      api: archiveApi,
      contentAvailable: false,
      downloadAllowed: false,
      online: false,
      onPrepareDownload,
    }));
    await act(async () => result.current.open());
    await act(async () => result.current.create(memberId));
    await act(async () => result.current.downloadOriginal());

    expect(onPrepareDownload).not.toHaveBeenCalled();
    expect(result.current.state.fallback.reason).toBe("original_download_unavailable");
  });

  it("normalizes an unavailable original fallback before rendering an action", async () => {
    const archiveApi = api();
    const { result } = renderHook(() => useBackupArchive({
      token: "token",
      role: "admin",
      ref,
      api: archiveApi,
      contentAvailable: false,
      downloadAllowed: false,
      online: false,
      onPrepareDownload: vi.fn(),
    }));

    await act(async () => result.current.open());
    await act(async () => result.current.create(memberId));

    expect(result.current.state.fallback).toEqual({ action: null, reason: "original_download_unavailable" });
  });

  it("recomputes a terminal original fallback from current capability props without polling again", async () => {
    const archiveApi = api();
    const initialPrepareDownload = vi.fn();
    const currentPrepareDownload = vi.fn();
    const { result, rerender } = renderHook(
      ({ contentAvailable, downloadAllowed, online, onPrepareDownload }) => useBackupArchive({
        token: "token",
        role: "admin",
        ref,
        api: archiveApi,
        contentAvailable,
        downloadAllowed,
        online,
        onPrepareDownload,
      }),
      {
        initialProps: {
          contentAvailable: true,
          downloadAllowed: true,
          online: true,
          onPrepareDownload: initialPrepareDownload,
        },
      },
    );

    await act(async () => result.current.open());
    await act(async () => result.current.create(memberId));
    expect(result.current.state.fallback).toEqual({ action: "download_original", reason: null });
    expect(archiveApi.status).toHaveBeenCalledTimes(1);

    for (const unavailableCapability of [
      { contentAvailable: false, downloadAllowed: true, online: true },
      { contentAvailable: true, downloadAllowed: false, online: true },
      { contentAvailable: true, downloadAllowed: true, online: false },
    ]) {
      rerender({ ...unavailableCapability, onPrepareDownload: initialPrepareDownload });
      expect(result.current.state.fallback).toEqual({ action: null, reason: "original_download_unavailable" });
      expect(archiveApi.status).toHaveBeenCalledTimes(1);

      rerender({
        contentAvailable: true,
        downloadAllowed: true,
        online: true,
        onPrepareDownload: currentPrepareDownload,
      });
      expect(result.current.state.fallback).toEqual({ action: "download_original", reason: null });
    }

    await act(async () => result.current.downloadOriginal());
    expect(initialPrepareDownload).not.toHaveBeenCalled();
    expect(currentPrepareDownload).toHaveBeenCalledWith(ref);
  });

  it("allows an operator to inspect and request an owned archive member", async () => {
    const archiveApi = api();
    const { result } = renderHook(() => useBackupArchive({
      token: "operator-token",
      role: "operator",
      totpEnabled: true,
      authTransitioning: false,
      ref,
      api: archiveApi,
      onPrepareDownload: vi.fn(),
    }));

    await act(async () => result.current.open());
    await act(async () => result.current.create(memberId));

    expect(archiveApi.listIndex).toHaveBeenCalledWith("operator-token", ref, expect.any(AbortSignal));
    expect(archiveApi.create).toHaveBeenCalled();
    expect(result.current.state.error).toBeNull();
  });

  it("aborts an in-flight index request and ignores its result after dismiss", async () => {
    let resolveIndex: ((value: BackupArchiveIndex) => void) | null = null;
    let requestSignal: AbortSignal | undefined;
    const pendingIndex = new Promise<BackupArchiveIndex>((resolve) => {
      resolveIndex = resolve;
    });
    const archiveApi = api();
    vi.mocked(archiveApi.listIndex).mockImplementation((_token, _ref, signal) => {
      requestSignal = signal;
      return pendingIndex;
    });
    const { result } = renderHook(() => useBackupArchive({
      token: "token",
      role: "admin",
      ref,
      api: archiveApi,
      onPrepareDownload: vi.fn(),
    }));

    let opening: Promise<void> | undefined;
    await act(async () => {
      opening = result.current.open();
      await Promise.resolve();
    });
    expect(requestSignal).toBeInstanceOf(AbortSignal);
    act(() => result.current.dismiss());
    expect(requestSignal?.aborted).toBe(true);

    await act(async () => {
      resolveIndex?.(index);
      await opening;
    });
    expect(result.current.state.phase).toBe("closed");
    expect(result.current.state.index).toBeNull();
  });
});
