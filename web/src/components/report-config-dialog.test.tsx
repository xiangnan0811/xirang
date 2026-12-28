import "@testing-library/jest-dom/vitest";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, it, vi } from "vitest";
import i18n from "@/i18n";
import { ReportConfigDialog } from "@/components/report-config-dialog";

const createConfig = vi.hoisted(() => vi.fn().mockResolvedValue({ id: 1 }));
const listConfigs = vi.hoisted(() => vi.fn().mockResolvedValue([]));
vi.mock("@/lib/api/reports-api", () => ({ createReportsApi: () => ({ createConfig, listConfigs }) }));
const getIntegrations = vi.hoisted(() => vi.fn().mockResolvedValue([]));
vi.mock("@/lib/api/integrations-api", () => ({ createIntegrationsApi: () => ({ getIntegrations }) }));
vi.mock("@/components/report-schedule-preview", () => ({ ReportSchedulePreview: () => null }));
vi.mock("@/components/ui/toast-sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

it("retains the draft and retries a failed channel read before saving", async () => {
  getIntegrations.mockRejectedValueOnce(new Error("private channel detail")).mockResolvedValueOnce([]);
  createConfig.mockClear();
  const user = userEvent.setup();
  render(<ReportConfigDialog open onOpenChange={vi.fn()} onSaved={vi.fn()} token="test-token" />);
  await user.type(screen.getByLabelText(i18n.t("reportConfig.configName")), "Draft report");
  expect(await screen.findByRole("alert")).toHaveTextContent(i18n.t("reportConfig.channelsLoadError"));
  expect(screen.queryByText("private channel detail")).not.toBeInTheDocument();
  expect(screen.getByRole("button", { name: i18n.t("reportConfig.submitLabel") })).toBeDisabled();
  await user.click(screen.getByRole("button", { name: i18n.t("common.retry") }));
  expect(await screen.findByText(i18n.t("reportConfig.channelsEmpty"))).toBeInTheDocument();
  expect(screen.getByLabelText(i18n.t("reportConfig.configName"))).toHaveValue("Draft report");
  expect(createConfig).not.toHaveBeenCalled();
});

it("retains the draft and prevents resubmission when a save result is unknown", async () => {
  createConfig.mockReset().mockRejectedValueOnce(new Error("private save detail"));
  const user = userEvent.setup();
  const refresh = vi.fn();
  render(<ReportConfigDialog open onOpenChange={vi.fn()} onUncertainClose={refresh} onSaved={vi.fn()} token="test-token" />);
  await user.type(screen.getByLabelText(i18n.t("reportConfig.configName")), "Draft report");
  await screen.findByText(i18n.t("reportConfig.channelsEmpty"));
  await user.click(screen.getByRole("button", { name: i18n.t("reportConfig.submitLabel") }));
  expect(await screen.findByRole("alert")).toHaveTextContent(i18n.t("reports.saveUnknown"));
  expect(screen.getByLabelText(i18n.t("reportConfig.configName"))).toHaveValue("Draft report");
  expect(screen.getByRole("button", { name: i18n.t("reportConfig.submitLabel") })).toBeDisabled();
  expect(screen.queryByText("private save detail")).not.toBeInTheDocument();
  listConfigs.mockRejectedValueOnce(new Error("private")).mockResolvedValueOnce([{ id: 7, name: "Draft report", enabled: true }]);
  await user.click(screen.getByText(i18n.t("reports.checkSave")));
  await screen.findByText(i18n.t("reports.loadFailed"));
  await user.click(screen.getByText(i18n.t("reports.checkSave")));
  expect(await screen.findByText(/#7 · Draft report/)).toBeVisible();
  await user.click(screen.getByText(i18n.t("reports.continueEditing")));
  expect(screen.getByLabelText(i18n.t("reportConfig.configName"))).toHaveValue("Draft report");
  expect(screen.getByRole("button", { name: i18n.t("reportConfig.submitLabel") })).toBeEnabled();
  expect(createConfig).toHaveBeenCalledTimes(1);
  await user.keyboard("{Escape}");
  expect(refresh).toHaveBeenCalledOnce();
});

it("blocks invalid visual schedules but accepts raw server expressions", async () => {
  const user = userEvent.setup();
  createConfig.mockReset().mockResolvedValue({ id: 1 });
  render(<ReportConfigDialog open onOpenChange={vi.fn()} onSaved={vi.fn()} token="test-token" />);
  await user.type(screen.getByLabelText(i18n.t("reportConfig.configName")), "Report");
  await user.click(screen.getByRole("button", { name: i18n.t("cron.toggleBuilder") }));
  await user.selectOptions(screen.getByLabelText(i18n.t("cron.executionFrequency")), "minutes");
  const interval = screen.getByLabelText(i18n.t("cron.minuteInterval"));
  await user.clear(interval);
  await user.type(interval, "60");
  await user.click(screen.getByRole("button", { name: i18n.t("reportConfig.submitLabel") }));
  expect(createConfig).not.toHaveBeenCalled();
  const expression = screen.getByLabelText(i18n.t("reportConfig.cronLabel"));
  await user.clear(expression);
  await user.type(expression, "@daily");
  await user.click(screen.getByRole("button", { name: i18n.t("reportConfig.submitLabel") }));
  expect(createConfig).toHaveBeenCalledWith("test-token", expect.objectContaining({ cron: "@daily" }));
});
