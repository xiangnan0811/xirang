import { screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";

import i18n from "@/i18n";
import { renderBackupSurface as render } from "./__tests__/test-utils";
import {
  DatabaseTargetFields,
  DatabaseTargetSummary,
} from "./database-target-fields";
import { databaseTargetValid } from "./database-target-validation";
import type { RecoveryTargetNode } from "./use-recovery-target-options";

const nodes: RecoveryTargetNode[] = [
  { id: 9, name: "app-01", host: "10.0.0.9" },
  { id: 12, name: "db-01", host: "10.0.0.12" },
];

describe("databaseTargetValid", () => {
  it("accepts single-machine undefined and distinct valid absolute paths", () => {
    expect(databaseTargetValid(undefined, null, nodes)).toBe(true);
    expect(databaseTargetValid(undefined, 9, nodes)).toBe(true);
    expect(databaseTargetValid({ targetNodeId: 12, absoluteDestination: "/srv/app-db" }, 9, nodes)).toBe(true);
    expect(databaseTargetValid({ targetNodeId: 12, absoluteDestination: "/srv/app-db" }, 9)).toBe(true);
  });

  it("rejects missing, same-node, unknown-node, or invalid absolute paths", () => {
    expect(databaseTargetValid({ targetNodeId: 0, absoluteDestination: "/srv/app-db" }, 9, nodes)).toBe(false);
    expect(databaseTargetValid({ targetNodeId: 9, absoluteDestination: "/srv/app-db" }, 9, nodes)).toBe(false);
    expect(databaseTargetValid({ targetNodeId: 12, absoluteDestination: "/srv/app-db" }, null, nodes)).toBe(false);
    expect(databaseTargetValid({ targetNodeId: 99, absoluteDestination: "/srv/app-db" }, 9, nodes)).toBe(false);
    expect(databaseTargetValid({ targetNodeId: 12, absoluteDestination: "relative/db" }, 9, nodes)).toBe(false);
    expect(databaseTargetValid({ targetNodeId: 12, absoluteDestination: "/db" }, 9, nodes)).toBe(false);
    expect(databaseTargetValid({ targetNodeId: 12, absoluteDestination: "" }, 9, nodes)).toBe(false);
  });
});

describe("DatabaseTargetFields", () => {
  it("emits empty draft on enable and undefined on disable without listing the app node", async () => {
    const user = userEvent.setup();
    const onChange = vi.fn();

    const { rerender } = render(
      <DatabaseTargetFields
        value={undefined}
        onChange={onChange}
        applicationNodeId={9}
        nodes={nodes}
        disabled={false}
        name="split"
      />,
    );

    const toggle = screen.getByRole("checkbox", { name: i18n.t("backupAssets.guided.split.toggle") });
    expect(toggle).not.toBeChecked();
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    await user.click(toggle);
    expect(onChange).toHaveBeenCalledWith({ targetNodeId: 0, absoluteDestination: "" });

    rerender(
      <DatabaseTargetFields
        value={{ targetNodeId: 0, absoluteDestination: "" }}
        onChange={onChange}
        applicationNodeId={9}
        nodes={nodes}
        disabled={false}
        name="split"
      />,
    );

    expect(toggle).toBeChecked();
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    const select = screen.getByLabelText(i18n.t("backupAssets.guided.split.databaseNode"));
    expect(Array.from(select.querySelectorAll("option")).map((o) => o.textContent)).not.toContain("app-01");
    expect(Array.from(select.querySelectorAll("option")).map((o) => o.textContent)).toContain("db-01");
    expect(screen.getByText(i18n.t("backupAssets.guided.split.networkHint"))).toBeInTheDocument();

    await user.selectOptions(select, "db-01");
    expect(onChange).toHaveBeenLastCalledWith({ targetNodeId: 12, absoluteDestination: "" });

    await user.click(toggle);
    expect(onChange).toHaveBeenLastCalledWith(undefined);
  });

  it("clears the displayed selection and keeps the path when app node changes to match db node", () => {
    render(
      <DatabaseTargetFields
        value={{ targetNodeId: 9, absoluteDestination: "/srv/app-db" }}
        onChange={vi.fn()}
        applicationNodeId={9}
        nodes={nodes}
        disabled={false}
        name="split"
      />,
    );

    const select = screen.getByLabelText(i18n.t("backupAssets.guided.split.databaseNode"));
    expect(select).toHaveValue("");
    expect(select).toHaveAttribute("aria-invalid", "true");
    expect(screen.getByText(i18n.t("backupAssets.guided.split.sameNodeError"))).toBeInTheDocument();
    expect(screen.getByLabelText(i18n.t("backupAssets.guided.split.databasePath"))).toHaveValue("/srv/app-db");
  });

  it("reuses absolute path validation messages", () => {
    render(
      <DatabaseTargetFields
        value={{ targetNodeId: 12, absoluteDestination: "/db-root-only" }}
        onChange={vi.fn()}
        applicationNodeId={9}
        nodes={nodes}
        disabled={false}
        name="split"
      />,
    );

    const input = screen.getByLabelText(i18n.t("backupAssets.guided.split.databasePath"));
    expect(input).toHaveAttribute("aria-invalid", "true");
    expect(screen.getByText(i18n.t("backupAssets.guided.form.pathIssue.top_level"))).toBeInTheDocument();
  });
});

describe("DatabaseTargetSummary", () => {
  it("renders machine name, path, check state, and fixed sequence", () => {
    const { rerender } = render(
      <DatabaseTargetSummary
        target={{ targetNodeId: 12, absoluteDestination: "/srv/app-db" }}
        nodes={nodes}
        checked={false}
      />,
    );

    expect(screen.getByText("db-01 · /srv/app-db")).toBeInTheDocument();
    expect(screen.getByText(i18n.t("backupAssets.guided.split.summaryCheckPending"))).toBeInTheDocument();
    expect(screen.getByText(i18n.t("backupAssets.guided.split.summaryOrderValue"))).toBeInTheDocument();

    rerender(
      <DatabaseTargetSummary
        target={{ targetNodeId: 12, absoluteDestination: "/srv/app-db" }}
        nodes={nodes}
        checked
      />,
    );
    expect(screen.getByText(i18n.t("backupAssets.guided.split.summaryCheckPassed"))).toBeInTheDocument();
  });
});
