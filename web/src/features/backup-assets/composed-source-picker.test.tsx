import "@testing-library/jest-dom/vitest";
import { render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { ComposedSourcePicker } from "./composed-source-picker";
import type { ComposedRecoveryPointSource } from "@/types/domain";

const baseSource: ComposedRecoveryPointSource = {
  id: "files-1",
  kind: "files",
  output: "files/app",
  capturedAt: "2026-07-19T08:05:00.000Z",
  verified: true,
  outputRef: { recoveryPointId: "1".repeat(32), entryId: "2".repeat(64) },
  outputType: "directory",
  parentRef: { recoveryPointId: "1".repeat(32), entryId: "3".repeat(64) },
};

describe("ComposedSourcePicker capture time display", () => {
  it("shows the capture window when startedAt is present", () => {
    const source: ComposedRecoveryPointSource = {
      ...baseSource,
      startedAt: "2026-07-19T08:00:00.000Z",
    };
    const { container } = render(
      <ComposedSourcePicker
        filter={{ status: "ready", sources: [source], selectedSource: source, select: vi.fn() }}
        canRecover
      />,
    );

    expect(screen.getByText("采集时间范围")).toBeInTheDocument();
    const times = container.querySelectorAll("time");
    expect(times).toHaveLength(2);
    expect(times[0]).toHaveAttribute("dateTime", "2026-07-19T08:00:00.000Z");
    expect(times[1]).toHaveAttribute("dateTime", "2026-07-19T08:05:00.000Z");
  });

  it("keeps the single capturedAt timestamp for legacy v1 points", () => {
    const { container } = render(
      <ComposedSourcePicker
        filter={{ status: "ready", sources: [baseSource], selectedSource: baseSource, select: vi.fn() }}
        canRecover={false}
      />,
    );

    expect(screen.getByText("采集时间")).toBeInTheDocument();
    const times = container.querySelectorAll("time");
    expect(times).toHaveLength(1);
    expect(times[0]).toHaveAttribute("dateTime", "2026-07-19T08:05:00.000Z");
  });
});
