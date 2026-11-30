import "@testing-library/jest-dom/vitest";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, it, vi } from "vitest";
import i18n from "@/i18n";
import { ReportConfigDialog } from "@/components/report-config-dialog";

const createConfig = vi.hoisted(() => vi.fn().mockResolvedValue({ id: 1 }));
vi.mock("@/lib/api/reports-api", () => ({ createReportsApi: () => ({ createConfig }) }));
vi.mock("@/lib/api/integrations-api", () => ({ createIntegrationsApi: () => ({ getIntegrations: vi.fn().mockResolvedValue([]) }) }));
vi.mock("@/components/report-schedule-preview", () => ({ ReportSchedulePreview: () => null }));
vi.mock("@/components/ui/toast-sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

it("blocks invalid visual schedules but accepts raw server expressions", async () => {
  const user = userEvent.setup();
  createConfig.mockClear();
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
