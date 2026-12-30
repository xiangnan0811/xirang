import "@testing-library/jest-dom/vitest";
import { act, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";

import { setLanguage } from "@/i18n";
import { runAxe } from "@/test/a11y-helpers";
import type { BackupFileSourceNode, BackupFileSourceSet, BackupFileSourceVersion } from "@/types/domain";
import { BackupFileSourceControls } from "./backup-file-source-controls";

const node: BackupFileSourceNode = {
  nodeId: 7, displayName: "数据库节点", backupSetCount: 1, retainedVersionCount: 1,
  latestRetainedAt: null, catalogCoverage: "complete", browseState: "browsable", unavailableReason: null,
};
const set: BackupFileSourceSet = {
  backupSetId: "a".repeat(32), nodeId: 7, displayLabel: "每日备份", lineageKind: "task", versionCount: 1,
  latestRetainedAt: null, catalogCoverage: "complete", browseState: "browsable", unavailableReason: null,
};
const version: BackupFileSourceVersion = {
  recoveryPointId: "b".repeat(32), repositoryId: "c".repeat(32), producingTaskId: 9,
  capturedAt: "2026-08-27T00:00:00.000Z", committedAt: null, createdAt: "2026-08-27T00:00:00.000Z",
  lifecycleState: "committed", catalogCoverage: "complete", browseState: "browsable", unavailableReason: null, comparisonState: "eligible",
  contentAvailability: { available: false, reason: { code: "range_unavailable", params: {} } },
  entryCount: 1, logicalBytes: 1, permissions: { list: true, preview: false, download: false },
};
const pagingProps = {
  hasMoreNodes: false,
  hasMoreSets: false,
  hasMoreVersions: false,
  loadingMoreNodes: false,
  loadingMoreSets: false,
  loadingMoreVersions: false,
  onLoadMoreNodes: vi.fn(),
  onLoadMoreSets: vi.fn(),
  onLoadMoreVersions: vi.fn(),
};

afterEach(async () => {
  await act(async () => {
    await setLanguage("zh");
  });
});

describe("BackupFileSourceControls", () => {
  it("focuses on node selection until a node is chosen, then reveals set, version, and compare controls", () => {
    const { rerender } = render(<BackupFileSourceControls
      status="ready" nodes={[node]} sets={[]} versions={[]} selectedNodeId={undefined}
      selectedBackupSetId={undefined} selectedRecoveryPointId={undefined}
      onSelectNode={vi.fn()} onSelectSet={vi.fn()} onSelectVersion={vi.fn()}
      versionAction={<button type="button">Compare action</button>}
      {...pagingProps}
    />);
    expect(screen.getByLabelText(/^(Node|节点)$/)).toBeInTheDocument();
    expect(screen.queryByLabelText(/Backup set|备份集/)).not.toBeInTheDocument();
    expect(screen.queryByLabelText(/Version|版本/)).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Compare action" })).not.toBeInTheDocument();

    rerender(<BackupFileSourceControls
      status="ready" nodes={[node]} sets={[set]} versions={[version]} selectedNodeId={7}
      selectedBackupSetId={undefined} selectedRecoveryPointId={undefined}
      onSelectNode={vi.fn()} onSelectSet={vi.fn()} onSelectVersion={vi.fn()}
      versionAction={<button type="button">Compare action</button>}
      {...pagingProps}
    />);
    expect(screen.getByLabelText(/Version|版本/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Compare action" })).toBeInTheDocument();
  });

  it("keeps a sole set implicit and emits exact opaque version context", async () => {
    const onSelectVersion = vi.fn();
    render(<BackupFileSourceControls
      status="ready" nodes={[node]} sets={[set]} versions={[version]} selectedNodeId={7}
      selectedBackupSetId={undefined} selectedRecoveryPointId={undefined}
      onSelectNode={vi.fn()} onSelectSet={vi.fn()} onSelectVersion={onSelectVersion}
      {...pagingProps}
    />);
    expect(screen.queryByLabelText(/Backup set|备份集/)).not.toBeInTheDocument();
    expect(screen.queryByText(/Repository|Provider|仓库|提供商/i)).not.toBeInTheDocument();
    await userEvent.selectOptions(screen.getByLabelText(/Version|版本/), version.recoveryPointId);
    expect(onSelectVersion).toHaveBeenCalledWith(version, set.backupSetId);
  });

  it("names a linked version that is gone and leaves it only on request", async () => {
    const onLeaveRequestedPoint = vi.fn();
    const missingId = "e".repeat(32);
    const { container } = render(<BackupFileSourceControls
      status="ready" nodes={[node]} sets={[set]} versions={[version]} selectedNodeId={7}
      selectedBackupSetId={set.backupSetId} selectedRecoveryPointId={missingId}
      requestedPointUnavailable onLeaveRequestedPoint={onLeaveRequestedPoint}
      onSelectNode={vi.fn()} onSelectSet={vi.fn()} onSelectVersion={vi.fn()}
      {...pagingProps}
    />);
    expect(screen.getByRole("alert")).toHaveTextContent("eeeeeeee");
    expect(screen.getByLabelText("版本")).toHaveValue(missingId);
    expect(screen.getByLabelText("版本")).toBeEnabled();
    expect(await runAxe(container)).toHaveNoViolations();
    await userEvent.click(screen.getByRole("button", { name: "选择其他版本" }));
    expect(onLeaveRequestedPoint).toHaveBeenCalledTimes(1);
  });

  it("explains a selected version that cannot be browsed while its set can", () => {
    render(<BackupFileSourceControls
      status="ready" nodes={[node]} sets={[set]} versions={[{ ...version, browseState: "indexing" }]} selectedNodeId={7}
      selectedBackupSetId={set.backupSetId} selectedRecoveryPointId={version.recoveryPointId}
      onSelectNode={vi.fn()} onSelectSet={vi.fn()} onSelectVersion={vi.fn()}
      {...pagingProps}
    />);
    expect(screen.getByRole("alert")).toHaveTextContent("暂时不能浏览：索引中");
  });

  it("shows distinct partial and blocked source states", () => {
    const props = { nodes: [node], sets: [set], versions: [], selectedNodeId: 7, selectedBackupSetId: undefined,
      selectedRecoveryPointId: undefined, onSelectNode: vi.fn(), onSelectSet: vi.fn(), onSelectVersion: vi.fn(), ...pagingProps };
    const { rerender } = render(<BackupFileSourceControls {...props} status="partial" />);
    const partial = screen.getByRole("status");
    expect(partial).toHaveTextContent(/partial|不完整/i);
    expect(partial.className).toContain("warning-text");
    expect(partial.className).not.toContain("amber-");
    rerender(<BackupFileSourceControls {...props} status="blocked" />);
    expect(screen.getByRole("alert")).toHaveTextContent(/unavailable|不可用/i);
  });

  it("describes incomplete source results without internal Catalog or Provider vocabulary", async () => {
    await setLanguage("en");
    const rendered = render(
      <BackupFileSourceControls
        status="partial"
        nodes={[node]}
        sets={[set]}
        versions={[]}
        selectedNodeId={7}
        selectedBackupSetId={undefined}
        selectedRecoveryPointId={undefined}
        onSelectNode={vi.fn()}
        onSelectSet={vi.fn()}
        onSelectVersion={vi.fn()}
        {...pagingProps}
      />,
    );

    expect(screen.getByRole("status")).toHaveTextContent(/file index is incomplete/i);
    expect(screen.getByRole("status")).not.toHaveTextContent(/Catalog|Provider/i);
    rendered.unmount();
    await setLanguage("zh");
  });

  it("keeps retained indexing and unavailable lineages visible but prevents premature browsing", () => {
    const indexingNode = { ...node, browseState: "indexing" as const, retainedVersionCount: 1, unavailableReason: null };
    const indexingSet = { ...set, browseState: "indexing" as const, unavailableReason: null };
    const unavailableVersion = {
      ...version,
      lifecycleState: "verifying" as const,
      browseState: "unavailable" as const,
      unavailableReason: { code: "repository_offline" as const, params: {} },
    };
    render(<BackupFileSourceControls
      status="ready" nodes={[indexingNode]} sets={[indexingSet]} versions={[unavailableVersion]} selectedNodeId={7}
      selectedBackupSetId={undefined} selectedRecoveryPointId={undefined}
      onSelectNode={vi.fn()} onSelectSet={vi.fn()} onSelectVersion={vi.fn()}
      {...pagingProps}
    />);

    expect(screen.getByRole("option", { name: /数据库节点.*索引|数据库节点.*index/i })).toBeInTheDocument();
    expect(screen.getByRole("option", { name: /不可用 · 备份存储当前离线。/ })).toBeDisabled();
    expect(screen.queryByText(/Repository|Provider|仓库|提供商/i)).not.toBeInTheDocument();
  });

  it("explains each loaded non-browsable version outside the native picker and collapses on set change", async () => {
    const unavailable = (id: string, code: "repository_offline" | "repository_disconnected" | "sequential_read_unavailable" | "provider_unavailable") => ({
      ...version, recoveryPointId: id.repeat(32), browseState: "unavailable" as const, unavailableReason: { code, params: {} },
    });
    const versions = [
      version,
      unavailable("1", "repository_offline"),
      unavailable("2", "repository_disconnected"),
      unavailable("3", "sequential_read_unavailable"),
      unavailable("4", "provider_unavailable"),
      { ...version, recoveryPointId: "5".repeat(32), browseState: "indexing" as const },
    ];
    const props = {
      nodes: [node], selectedNodeId: 7, selectedRecoveryPointId: undefined,
      onSelectNode: vi.fn(), onSelectSet: vi.fn(), onSelectVersion: vi.fn(), ...pagingProps,
    };
    const { rerender } = render(<BackupFileSourceControls
      {...props} status="ready" sets={[set]} versions={versions} selectedBackupSetId={set.backupSetId}
    />);

    expect(screen.getByRole("option", { name: /备份存储当前未连接。/ })).toBeDisabled();
    expect(screen.getByRole("option", { name: /此备份存储无法读取文件以供浏览。/ })).toBeDisabled();
    expect(screen.getByRole("option", { name: /当前无法访问此版本的备份文件。/ })).toBeDisabled();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();

    const summary = screen.getByText("5 个版本无法选择的原因");
    const list = screen.getByRole("list", { hidden: true });
    expect(list).not.toBeVisible();
    await userEvent.click(summary);
    expect(list).toBeVisible();
    const rows = within(list).getAllByRole("listitem").map((row) => row.textContent);
    expect(rows).toEqual([
      expect.stringMatching(/ · 不可用 · 备份存储当前离线。$/),
      expect.stringMatching(/ · 不可用 · 备份存储当前未连接。$/),
      expect.stringMatching(/ · 不可用 · 此备份存储无法读取文件以供浏览。$/),
      expect.stringMatching(/ · 不可用 · 当前无法访问此版本的备份文件。$/),
      expect.stringMatching(/ · 索引中$/),
    ]);
    expect(list.querySelector("time")).toHaveAttribute("dateTime", version.capturedAt);

    const otherSet = { ...set, backupSetId: "e".repeat(32), browseState: "unavailable" as const, unavailableReason: { code: "repository_offline" as const, params: {} } };
    rerender(<BackupFileSourceControls
      {...props} status="ready" sets={[otherSet]} versions={[unavailable("6", "repository_offline")]} selectedBackupSetId={otherSet.backupSetId}
    />);
    expect(screen.getByRole("alert")).toHaveTextContent("当前无法浏览此备份集。备份存储当前离线。");
    const nextList = screen.getByRole("list", { hidden: true });
    expect(nextList).not.toBeVisible();
    expect(within(nextList).getAllByRole("listitem", { hidden: true })).toHaveLength(1);
  });

  it("uses a source-scope message for mixed causes and points to loaded version reasons", async () => {
    await setLanguage("en");
    const genericSet = { ...set, browseState: "unavailable" as const, unavailableReason: { code: "provider_unavailable" as const, params: {} } };
    const props = {
      status: "ready" as const, nodes: [node], sets: [genericSet], selectedNodeId: 7,
      ...pagingProps,
      onSelectNode: vi.fn(), onSelectSet: vi.fn(), onSelectVersion: vi.fn(),
    };
    const { rerender } = render(<BackupFileSourceControls {...props} versions={[]} />);

    expect(screen.getByRole("alert")).toHaveTextContent(/^Cannot browse this backup set right now\.$/);
    expect(screen.queryByText(/versions? can't be selected/)).not.toBeInTheDocument();

    const inaccessible = {
      ...version, browseState: "unavailable" as const,
      unavailableReason: { code: "provider_unavailable" as const, params: {} },
    };
    const offline = {
      ...inaccessible, recoveryPointId: "d".repeat(32),
      unavailableReason: { code: "repository_offline" as const, params: {} },
    };
    rerender(<BackupFileSourceControls {...props} versions={[inaccessible, offline]} />);

    expect(screen.getByRole("alert")).toHaveTextContent("Each version's reason is listed under Version.");
    expect(screen.getByRole("alert")).not.toHaveTextContent(/offline|inaccessible|try again/i);
    expect(screen.getByRole("option", { name: /The files in this backup version are currently inaccessible/ })).toBeDisabled();
  });

  it("keeps unbrowsable version details hidden while sources are loading, blocked, or denied", () => {
    const offlineVersion = { ...version, browseState: "unavailable" as const, unavailableReason: { code: "repository_offline" as const, params: {} } };
    const props = {
      nodes: [node], sets: [set], versions: [offlineVersion], selectedNodeId: 7, selectedBackupSetId: undefined,
      selectedRecoveryPointId: undefined, onSelectNode: vi.fn(), onSelectSet: vi.fn(), onSelectVersion: vi.fn(), ...pagingProps,
    };
    const { rerender } = render(<BackupFileSourceControls {...props} status="partial" />);
    expect(screen.getByText("1 个版本无法选择的原因")).toBeInTheDocument();
    for (const status of ["loading", "blocked", "permission_denied"] as const) {
      rerender(<BackupFileSourceControls {...props} status={status} />);
      expect(screen.queryByText("1 个版本无法选择的原因")).not.toBeInTheDocument();
    }
  });

  it("explains offline storage and rechecks without changing the selected source", async () => {
    const offline = { ...set, browseState: "unavailable" as const, unavailableReason: { code: "repository_offline" as const, params: {} } };
    const onRecheck = vi.fn();
    const onSelectSet = vi.fn();
    render(<BackupFileSourceControls status="ready" nodes={[node]} sets={[offline]} versions={[]} selectedNodeId={7}
      selectedBackupSetId={offline.backupSetId} onSelectNode={vi.fn()} onSelectSet={onSelectSet} onSelectVersion={vi.fn()}
      onRecheck={onRecheck} {...pagingProps} />);
    expect(screen.getByText(/检查备份存储连接|Check the backup storage connection/)).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: /重新检查|Check again/ }));
    expect(onRecheck).toHaveBeenCalledOnce();
    expect(onSelectSet).not.toHaveBeenCalled();
  });

  it("keeps every cursor chain reachable and does not infer a sole set from an incomplete page", async () => {
    const onLoadMoreNodes = vi.fn();
    const onLoadMoreSets = vi.fn();
    const onLoadMoreVersions = vi.fn();
    render(<BackupFileSourceControls
      status="ready" nodes={[node]} sets={[set]} versions={[version]} selectedNodeId={7}
      selectedBackupSetId={undefined} selectedRecoveryPointId={undefined}
      onSelectNode={vi.fn()} onSelectSet={vi.fn()} onSelectVersion={vi.fn()}
      hasMoreNodes hasMoreSets hasMoreVersions loadingMoreNodes={false} loadingMoreSets={false} loadingMoreVersions={false}
      onLoadMoreNodes={onLoadMoreNodes} onLoadMoreSets={onLoadMoreSets} onLoadMoreVersions={onLoadMoreVersions}
    />);

    expect(screen.getByLabelText(/Backup set|备份集/)).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: /more nodes|更多节点/i }));
    await userEvent.click(screen.getByRole("button", { name: /more backup sets|更多备份集/i }));
    await userEvent.click(screen.getByRole("button", { name: /more versions|更多版本/i }));
    expect(onLoadMoreNodes).toHaveBeenCalledOnce();
    expect(onLoadMoreSets).toHaveBeenCalledOnce();
    expect(onLoadMoreVersions).toHaveBeenCalledOnce();
  });

  it("announces loading, exhausted empty, and permission-denied states distinctly", () => {
    const props = {
      nodes: [] as BackupFileSourceNode[], sets: [] as BackupFileSourceSet[], versions: [] as BackupFileSourceVersion[],
      selectedNodeId: undefined, selectedBackupSetId: undefined, selectedRecoveryPointId: undefined,
      onSelectNode: vi.fn(), onSelectSet: vi.fn(), onSelectVersion: vi.fn(), ...pagingProps,
    };
    const { rerender } = render(<BackupFileSourceControls {...props} status="loading" />);
    expect(screen.getByRole("status")).toHaveTextContent(/loading|加载/i);
    rerender(<BackupFileSourceControls {...props} status="empty" />);
    expect(screen.getByRole("status")).toHaveTextContent(/no authorized nodes|没有可访问.*节点/i);
    rerender(<BackupFileSourceControls {...props} status="permission_denied" />);
    expect(screen.getByRole("alert")).toHaveTextContent(/permission|权限/i);
    expect(screen.queryByRole("button", { name: /^(Retry|重试)$/ })).not.toBeInTheDocument();
    rerender(<BackupFileSourceControls {...props} status="blocked" canRetry onRetry={vi.fn()} />);
    expect(screen.getByRole("button", { name: /^(Retry|重试)$/ })).toBeInTheDocument();
  });

  it("warns on pagination failure without blocking Load more", async () => {
    const onLoadMoreNodes = vi.fn();
    render(
      <BackupFileSourceControls
        status="ready"
        nodes={[node]}
        sets={[set]}
        versions={[version]}
        selectedNodeId={7}
        selectedBackupSetId={undefined}
        selectedRecoveryPointId={undefined}
        onSelectNode={vi.fn()}
        onSelectSet={vi.fn()}
        onSelectVersion={vi.fn()}
        hasMoreNodes
        hasMoreSets={false}
        hasMoreVersions={false}
        loadingMoreNodes={false}
        loadingMoreSets={false}
        loadingMoreVersions={false}
        onLoadMoreNodes={onLoadMoreNodes}
        onLoadMoreSets={vi.fn()}
        onLoadMoreVersions={vi.fn()}
        paginationError
      />,
    );

    expect(screen.getByRole("alert")).toHaveTextContent(/Could not load more file sources|未能加载更多文件来源/);
    await userEvent.click(screen.getByRole("button", { name: /more nodes|更多节点/i }));
    expect(onLoadMoreNodes).toHaveBeenCalledOnce();
  });

  it("announces page permission denial without exposing a cursor retry", () => {
    render(
      <BackupFileSourceControls
        status="ready"
        nodes={[node]}
        sets={[set]}
        versions={[version]}
        selectedNodeId={7}
        selectedBackupSetId={undefined}
        selectedRecoveryPointId={undefined}
        onSelectNode={vi.fn()}
        onSelectSet={vi.fn()}
        onSelectVersion={vi.fn()}
        {...pagingProps}
        paginationPermissionDenied
      />,
    );

    expect(screen.getByRole("alert")).toHaveTextContent(/permission|权限/i);
    expect(screen.queryByRole("button", { name: /more nodes|更多节点/i })).not.toBeInTheDocument();
  });

  it("prompts to select a version after choosing a node without auto-selecting one", () => {
    const onSelectVersion = vi.fn();
    render(
      <BackupFileSourceControls
        status="ready"
        nodes={[node]}
        sets={[set]}
        versions={[version]}
        selectedNodeId={7}
        selectedBackupSetId={undefined}
        selectedRecoveryPointId={undefined}
        onSelectNode={vi.fn()}
        onSelectSet={vi.fn()}
        onSelectVersion={onSelectVersion}
        {...pagingProps}
      />,
    );

    const versionSelect = screen.getByLabelText(/Version|版本/);
    expect(versionSelect).toHaveValue("");
    expect(screen.getByRole("status")).toHaveTextContent(/Select a version to browse files|请选择一个版本以浏览文件/);
    expect(onSelectVersion).not.toHaveBeenCalled();
  });

  it("collapses a healthy selected source into a mobile summary with Change and single compare action", async () => {
    const user = userEvent.setup();
    render(
      <BackupFileSourceControls
        status="ready"
        nodes={[node]}
        sets={[set]}
        versions={[version]}
        selectedNodeId={7}
        selectedBackupSetId={set.backupSetId}
        selectedRecoveryPointId={version.recoveryPointId}
        onSelectNode={vi.fn()}
        onSelectSet={vi.fn()}
        onSelectVersion={vi.fn()}
        versionAction={<button type="button">Compare action</button>}
        {...pagingProps}
      />,
    );

    const summary = screen.getByTestId("backup-source-summary");
    expect(summary).toHaveTextContent(node.displayName);
    expect(summary).toHaveTextContent(set.displayLabel);
    expect(summary.querySelector("time")).toHaveAttribute("dateTime", version.capturedAt);
    // On a phone the comparison waits behind Change, so the summary stays one row.
    const compare = screen.getByRole("button", { name: "Compare action" });
    expect(compare.parentElement).toHaveClass("max-sm:hidden");

    await user.click(within(summary).getByRole("button", { name: /Change|更改/ }));
    expect(compare.parentElement).not.toHaveClass("max-sm:hidden");
    expect(screen.queryByTestId("backup-source-summary")).not.toBeInTheDocument();
    expect(screen.getByLabelText(/Version|版本/)).toHaveFocus();

    await user.click(screen.getByRole("button", { name: /Done|收起/ }));
    expect(screen.getByTestId("backup-source-summary")).toBeInTheDocument();
    expect(within(screen.getByTestId("backup-source-summary")).getByRole("button", { name: /Change|更改/ })).toHaveFocus();
  });

  it("moves focus to Change after mobile auto-collapse when selecting a browsable version", async () => {
    const user = userEvent.setup();
    const originalWidth = window.innerWidth;
    Object.defineProperty(window, "innerWidth", { configurable: true, value: 390 });
    try {
      const baseProps = {
        status: "ready" as const,
        nodes: [node],
        sets: [set],
        versions: [version],
        selectedNodeId: 7,
        selectedBackupSetId: set.backupSetId,
        onSelectNode: vi.fn(),
        onSelectSet: vi.fn(),
        ...pagingProps,
      };
      const onSelectVersion = vi.fn();
      const { rerender } = render(
        <BackupFileSourceControls
          {...baseProps}
          selectedRecoveryPointId={undefined}
          onSelectVersion={onSelectVersion}
        />,
      );

      await user.selectOptions(screen.getByLabelText(/Version|版本/), version.recoveryPointId);
      expect(onSelectVersion).toHaveBeenCalledWith(version, set.backupSetId);

      rerender(
        <BackupFileSourceControls
          {...baseProps}
          selectedRecoveryPointId={version.recoveryPointId}
          onSelectVersion={onSelectVersion}
        />,
      );

      const summary = screen.getByTestId("backup-source-summary");
      expect(summary).toHaveTextContent(set.displayLabel);
      expect(within(summary).getByRole("button", { name: /Change|更改/ })).toHaveFocus();
    } finally {
      Object.defineProperty(window, "innerWidth", { configurable: true, value: originalWidth });
    }
  });

  it.each([
    ["partial status", { status: "partial" as const, selectedRecoveryPointId: version.recoveryPointId }],
    ["unavailable version", { status: "ready" as const, selectedRecoveryPointId: version.recoveryPointId, versions: [{ ...version, browseState: "unavailable" as const, unavailableReason: { code: "repository_offline" as const, params: {} } }] }],
    ["requested missing version", { status: "ready" as const, selectedRecoveryPointId: "e".repeat(32), requestedPointUnavailable: true }],
    ["pagination error", { status: "ready" as const, selectedRecoveryPointId: version.recoveryPointId, paginationError: true }],
  ] as const)("keeps source controls visible when %s is present", (_, overrides) => {
    render(
      <BackupFileSourceControls
        nodes={[node]}
        sets={[set]}
        versions={"versions" in overrides ? overrides.versions : [version]}
        status={overrides.status}
        selectedNodeId={7}
        selectedBackupSetId={set.backupSetId}
        selectedRecoveryPointId={overrides.selectedRecoveryPointId}
        requestedPointUnavailable={"requestedPointUnavailable" in overrides ? overrides.requestedPointUnavailable : false}
        paginationError={"paginationError" in overrides ? overrides.paginationError : false}
        onSelectNode={vi.fn()}
        onSelectSet={vi.fn()}
        onSelectVersion={vi.fn()}
        {...pagingProps}
      />,
    );

    expect(screen.queryByTestId("backup-source-summary")).not.toBeInTheDocument();
  });

  it("keeps long Chinese and English labels, deterministic control order, mobile touch targets, and axe semantics", async () => {
    const longChineseName = "上海归档数据库节点（跨区域只读副本与季度保留策略）";
    const longEnglishName = "Long English disaster recovery node with quarterly retained snapshots";
    const secondSet = { ...set, backupSetId: "d".repeat(32), displayLabel: longEnglishName };
    const { container } = render(
      <BackupFileSourceControls
        status="ready"
        nodes={[{ ...node, displayName: longChineseName }]}
        sets={[set, secondSet]}
        versions={[version]}
        selectedNodeId={7}
        selectedBackupSetId={secondSet.backupSetId}
        selectedRecoveryPointId={version.recoveryPointId}
        onSelectNode={vi.fn()}
        onSelectSet={vi.fn()}
        onSelectVersion={vi.fn()}
        {...pagingProps}
      />,
    );

    const controls = screen.getAllByRole("combobox");
    expect(controls.map((control) => control.getAttribute("aria-label"))).toEqual(["节点", "备份集", "版本"]);
    expect(controls.every((control) => control.classList.contains("h-11"))).toBe(true);
    expect(controls.every((control) => control.classList.contains("lg:h-9"))).toBe(true);
    expect(controls.every((control) => control.classList.contains("touch-target"))).toBe(true);
    expect(screen.getByRole("option", { name: new RegExp(longChineseName) })).toBeInTheDocument();
    expect(screen.getByRole("option", { name: new RegExp(longEnglishName) })).toBeInTheDocument();
    expect(await runAxe(container)).toHaveNoViolations();
  });
});
