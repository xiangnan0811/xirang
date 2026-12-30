import { describe, it, expect } from "vitest";
import { render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { formatTime } from "@/lib/date-utils";
import AnomalyEventRow from "./anomaly-event-row";
import type { AnomalyEvent } from "@/types/domain";

const baseEvent: AnomalyEvent = {
  id: 1,
  nodeId: 10,
  detector: "snapshot_diff",
  metric: "snapshot_churn",
  severity: "warning",
  observedValue: 40,
  baselineValue: 8,
  sigma: 3.14,
  alertId: null,
  raisedAlert: true,
  firedAt: "2026-04-21T10:00:00Z",
};

function renderRow(event: AnomalyEvent) {
  return render(
    <MemoryRouter>
      <ul><AnomalyEventRow event={event} /></ul>
    </MemoryRouter>,
  );
}

describe("AnomalyEventRow", () => {
  it("states the observed and baseline values and calls sigma the historical standard deviation", () => {
    renderRow(baseEvent);

    const row = screen.getByTestId("anomaly-event-row-1");
    expect(screen.getByText(formatTime(baseEvent.firedAt))).toBeInTheDocument();
    expect(screen.getByText("snapshot_churn")).toBeInTheDocument();
    expect(row).toHaveTextContent("40");
    expect(row).toHaveTextContent("8");
    expect(row).toHaveTextContent(/标准差.*3\.14/);
  });

  it("omits sigma when the snapshot event has no deviation", () => {
    renderRow({
      ...baseEvent,
      id: 2,
      metric: "ransomware_pattern",
      severity: "critical",
      sigma: null,
    });

    expect(screen.getByRole("heading")).toHaveTextContent(/疑似/);
    expect(screen.getByText("ransomware_pattern")).toBeInTheDocument();
    expect(screen.queryByText(/标准差/)).not.toBeInTheDocument();
  });

  it("renders alert link when alertId is set", () => {
    const event: AnomalyEvent = { ...baseEvent, id: 3, alertId: 42 };
    renderRow(event);

    const link = screen.getByTestId("anomaly-alert-link-3");
    expect(link).toBeInTheDocument();
    expect(link).toHaveAttribute("href", "/app/notifications?alert=42");
  });

  it("does not render alert link when alertId is null", () => {
    renderRow({ ...baseEvent, id: 4, alertId: null });

    expect(screen.queryByTestId("anomaly-alert-link-4")).not.toBeInTheDocument();
    expect(screen.getByTestId("anomaly-event-row-4")).not.toHaveTextContent(/已发送|已通知|未发送/);
  });
});
