import "@testing-library/jest-dom/vitest";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";

import { AssetBulkBar } from "./asset-bulk-bar";

describe("AssetBulkBar", () => {
  it("exposes only real local selection commands", async () => {
    const user = userEvent.setup();
    const onClear = vi.fn();
    const onInspect = vi.fn();
    const { rerender } = render(
      <AssetBulkBar count={2} onClear={onClear} onInspect={onInspect} />
    );

    expect(screen.getByRole("status")).toHaveTextContent(/2.*selected|已选择.*2/);
    expect(screen.queryByRole("button", { name: /Inspect selected|检查所选/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Export|导出|Recover|恢复/ })).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: /Clear selection|清除选择/ }));
    expect(onClear).toHaveBeenCalledTimes(1);

    rerender(<AssetBulkBar count={1} onClear={onClear} onInspect={onInspect} />);
    await user.click(screen.getByRole("button", { name: /Inspect selected|检查所选/ }));
    expect(onInspect).toHaveBeenCalledTimes(1);
  });

  it("shows the export command only for an authorized explicit selection", async () => {
    const onExport = vi.fn();
    const user = userEvent.setup();
    render(
      <AssetBulkBar
        count={2}
        canExport
        onExport={onExport}
        onClear={vi.fn()}
        onInspect={vi.fn()}
      />,
    );

    const exportButton = screen.getByRole("button", { name: /导出所选|Export selected/ });
    expect(exportButton).toHaveTextContent(/导出所选|Export selected/);
    expect(exportButton).toHaveClass("min-h-11", "min-w-11", "touch-target");
    expect(screen.getByTestId("asset-bulk-bar")).toHaveClass("flex-wrap", "min-w-0");
    await user.click(exportButton);
    expect(onExport).toHaveBeenCalledOnce();
  });

  it("hands an explicitly authorized recovery selection to its owner", async () => {
    const onRecover = vi.fn();
    const user = userEvent.setup();
    render(
      <AssetBulkBar
        count={2}
        canRecover
        onRecover={onRecover}
        onClear={vi.fn()}
        onInspect={vi.fn()}
      />,
    );

    const recoverButton = screen.getByRole("button", { name: /Recover selected|恢复所选/ });
    expect(recoverButton).toHaveTextContent(/Recover selected|恢复所选/);
    await user.click(recoverButton);
    expect(onRecover).toHaveBeenCalledOnce();
  });
});
