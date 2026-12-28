import "@testing-library/jest-dom/vitest";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";

import { bumpAuthSessionGeneration } from "@/lib/api/core";
import type { BackupAsset } from "@/types/domain";
import { recoveryPoint, buildAssetRows } from "./__tests__/test-utils";
import { AssetVersions } from "./asset-versions";

const listAssetVersionsMock = vi.fn();
const getBackupAssetMock = vi.fn();

vi.mock("@/lib/api/client", () => ({
  apiClient: {
    listAssetVersions: (...args: unknown[]) => listAssetVersionsMock(...args),
    getBackupAsset: (...args: unknown[]) => getBackupAssetMock(...args),
  },
}));

describe("AssetVersions", () => {
  it("lists retained versions and opens an opaque deep link", async () => {
    const user = userEvent.setup();
    const asset = buildAssetRows(1)[0]?.asset;
    if (!asset) throw new Error("missing synthetic asset");
    const older = {
      ref: { recoveryPointId: "c".repeat(32), entryId: "d".repeat(64) },
      capturedAt: "2026-07-18T00:00:00Z",
      size: 10,
      entryType: "file" as const,
    };
    listAssetVersionsMock.mockResolvedValue({
      status: "available",
      value: {
        items: [
          { ref: asset.ref, capturedAt: recoveryPoint.capturedAt, size: asset.size, entryType: asset.entryType },
          older,
        ],
      },
    });
    const target = { ...asset, ref: older.ref, parentRef: { recoveryPointId: older.ref.recoveryPointId, entryId: "e".repeat(64) } };
    getBackupAssetMock.mockResolvedValueOnce({ status: "available", value: target });
    const onOpenVersion = vi.fn();
    render(
      <AssetVersions
        token="test-token"
        asset={asset}
        recoveryPoint={recoveryPoint}
        onOpenVersion={onOpenVersion}
      />
    );

    expect(screen.getByText(recoveryPoint.producingTaskName)).toBeInTheDocument();
    expect(await screen.findByRole("list", { name: /Retained versions|保留版本/ })).toBeInTheDocument();
    expect(screen.queryByText(/not deployed|未部署/)).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: new RegExp(older.ref.recoveryPointId) }));
    await waitFor(() => expect(onOpenVersion).toHaveBeenCalledWith(target));
    await waitFor(() => expect(listAssetVersionsMock).toHaveBeenCalledWith("test-token", asset.ref, expect.any(AbortSignal)));
  });

  it("reports a failed location lookup and lets the user retry", async () => {
    const asset = buildAssetRows(1)[0].asset;
    const ref = { recoveryPointId: "c".repeat(32), entryId: "d".repeat(64) };
    const target = { ...asset, ref };
    listAssetVersionsMock.mockResolvedValue({ status: "available", value: { items: [
      { ref, capturedAt: recoveryPoint.capturedAt, size: 1, entryType: "file" },
    ] } });
    getBackupAssetMock.mockRejectedValueOnce(new Error("private storage details"))
      .mockResolvedValueOnce({ status: "available", value: target });
    const onOpenVersion = vi.fn();
    render(<AssetVersions token="test-token" asset={asset} recoveryPoint={recoveryPoint} onOpenVersion={onOpenVersion} />);
    const button = await screen.findByRole("button", { name: new RegExp(ref.recoveryPointId) });
    await userEvent.click(button);
    expect(await screen.findByRole("alert")).not.toHaveTextContent("private storage details");
    expect(onOpenVersion).not.toHaveBeenCalled();
    await waitFor(() => expect(button).toBeEnabled());
    await userEvent.click(button);
    await waitFor(() => expect(onOpenVersion).toHaveBeenCalledWith(target));
  });

  it.each(["selection", "session"] as const)("discards a late location after %s changes", async (change) => {
    const asset = buildAssetRows(1)[0].asset;
    const olderRef = { recoveryPointId: "c".repeat(32), entryId: "d".repeat(64) };
    listAssetVersionsMock.mockResolvedValue({ status: "available", value: { items: [
      { ref: olderRef, capturedAt: recoveryPoint.capturedAt, size: 1, entryType: "file" },
    ] } });
    // The web target's ES2022 library does not provide Promise.withResolvers.
    let resolveAsset!: (value: { status: "available"; value: BackupAsset }) => void;
    getBackupAssetMock.mockReturnValueOnce(new Promise((resolve) => { resolveAsset = resolve; }));
    const onOpenVersion = vi.fn();
    const props = { token: "test-token", asset, recoveryPoint, onOpenVersion };
    const { rerender } = render(<AssetVersions {...props} ownerKey="first" />);
    await userEvent.click(await screen.findByRole("button", { name: new RegExp(olderRef.recoveryPointId) }));
    if (change === "selection") rerender(<AssetVersions {...props} ownerKey="second" />);
    else bumpAuthSessionGeneration();
    await act(async () => resolveAsset({ status: "available", value: { ...asset, ref: olderRef } }));
    expect(onOpenVersion).not.toHaveBeenCalled();
  });
});
