import { useState } from "react";
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setLanguage } from "@/i18n";
import { CronGenerator } from "./cron-generator";

const onChange = vi.fn();
const onValidity = vi.fn();

function Editor({ initial = "*/15 * * * *", busy, disabled }: { initial?: string; busy?: boolean; disabled?: boolean }) {
  const [value, setValue] = useState(initial);
  return (
    <CronGenerator
      id="cron-test"
      consumer="task"
      value={value}
      onChange={(next) => { onChange(next); setValue(next); }}
      busy={busy}
      disabled={disabled}
      onBuilderValidityChange={onValidity}
    />
  );
}

function mockBrowserZone(timeZone: string) {
  const options = new Intl.DateTimeFormat().resolvedOptions();
  vi.spyOn(Intl.DateTimeFormat.prototype, "resolvedOptions").mockReturnValue({ ...options, timeZone });
}

const frequency = () => screen.getByRole("combobox", { name: "Execution Frequency" });
const zone = () => screen.getByRole("combobox", { name: "Time zone" });
const expression = () => screen.getByLabelText("Cron expression");
const change = (element: HTMLElement, value: string) => fireEvent.change(element, { target: { value } });

beforeEach(async () => {
  await setLanguage("en");
  onChange.mockReset();
  onValidity.mockReset();
  // Fake timers wrap Intl, so the zone has to be replaced on the real one first.
  mockBrowserZone("Asia/Shanghai");
  vi.useFakeTimers();
  vi.setSystemTime(new Date("2026-10-15T10:07:42Z"));
});
afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.restoreAllMocks();
});

function expectEstimate(time: string) {
  expect(screen.getByText(`Next run (estimate): ${time}`)).toBeVisible();
}

describe("CronGenerator preview", () => {
  it("shows the schedule zone and the same instant in the user's zone, in either language", async () => {
    render(<Editor />);
    expect(screen.getByText("Every 15 minutes (UTC)")).toBeVisible();
    expectEstimate("2026-10-15 10:15 (UTC)");
    expect(screen.getByText("Your time: 2026-10-15 18:15 (UTC+08:00)")).toBeVisible();
    await act(async () => { await setLanguage("zh"); });
    expect(screen.getByText("预计下次：2026-10-15 10:15 (UTC)")).toBeVisible();
    expect(screen.getByText("你的时间：2026-10-15 18:15 (UTC+08:00)")).toBeVisible();
    await act(async () => { await setLanguage("en"); });
  });

  it("omits the second line when the schedule already uses the user's wall time", () => {
    render(<Editor initial="CRON_TZ=Asia/Shanghai 0 2 * * *" />);
    expect(screen.getByText("Daily at 02:00 (Asia/Shanghai)")).toBeVisible();
    expectEstimate("2026-10-16 02:00 (UTC+08:00)");
    expect(screen.queryByText(/Your time/)).not.toBeInTheDocument();
  });

  it("refreshes within one second across month boundaries and clock jumps", () => {
    vi.setSystemTime(new Date("2026-10-31T23:59:59Z"));
    render(<Editor initial="* * * * *" />);
    expectEstimate("2026-11-01 00:00 (UTC)");
    act(() => { vi.advanceTimersByTime(1000); });
    expectEstimate("2026-11-01 00:01 (UTC)");
    act(() => {
      vi.setSystemTime(new Date("2026-10-01T02:03:30Z"));
      vi.advanceTimersByTime(1000);
    });
    expectEstimate("2026-10-01 02:04 (UTC)");
  });

  it("skips hidden sampling and refreshes on visibility and focus", () => {
    const hidden = vi.spyOn(document, "hidden", "get").mockReturnValue(false);
    render(<Editor />);
    hidden.mockReturnValue(true);
    act(() => {
      document.dispatchEvent(new Event("visibilitychange"));
      vi.setSystemTime(new Date("2026-10-15T12:00:00Z"));
      vi.advanceTimersByTime(1000);
    });
    expectEstimate("2026-10-15 10:15 (UTC)");
    hidden.mockReturnValue(false);
    act(() => { document.dispatchEvent(new Event("visibilitychange")); });
    expectEstimate("2026-10-15 12:15 (UTC)");
    act(() => {
      vi.setSystemTime(new Date("2026-10-15T09:00:00Z"));
      window.dispatchEvent(new Event("focus"));
    });
    expectEstimate("2026-10-15 09:15 (UTC)");
  });

  it.each(["visibilitychange", "focus"])("restores a hidden rerender in the same minute on %s", (event) => {
    const hidden = vi.spyOn(document, "hidden", "get").mockReturnValue(false);
    const { rerender } = render(<Editor />);
    hidden.mockReturnValue(true);
    act(() => { document.dispatchEvent(new Event("visibilitychange")); });
    // A background parent update must not leave the estimate blank after return.
    rerender(<Editor />);
    hidden.mockReturnValue(false);
    act(() => {
      (event === "focus" ? window : document).dispatchEvent(new Event(event));
    });
    expectEstimate("2026-10-15 10:15 (UTC)");
  });

  it("distinguishes unsupported, no-match and empty expressions", () => {
    render(<Editor initial="0 2 * * 1-5" />);
    expect(screen.getByText(/can't be estimated here/)).toBeVisible();
    change(expression(), "0 2 30 2 *");
    expect(screen.getByText("No matching time within the next five years.")).toBeVisible();
    change(expression(), "  ");
    expect(screen.queryByText(/For reference while editing/)).not.toBeInTheDocument();
    expect(vi.getTimerCount()).toBe(0);
  });

  it("cleans up sampling when unmounted", () => {
    const { unmount } = render(<Editor />);
    expect(vi.getTimerCount()).toBe(1);
    unmount();
    expect(vi.getTimerCount()).toBe(0);
  });
});

describe("CronGenerator schedule editing", () => {
  it.each([
    ["*/15 * * * *", "minutes"],
    ["0 */2 * * *", "hours"],
    ["0 2 * * *", "daily"],
    ["0 2 * * 1,3", "weekly"],
    ["0 2 31 * *", "monthly"],
    ["TZ=America/New_York 30 2 * * *", "daily"],
    ["0 2 29 2 *", "custom"],
    ["0 2 * * 1-5", "custom"],
    ["@daily", "custom"],
    ["CRON_TZ=Asia/Shanghai @daily", "custom"],
    ["CRON_TZ=Mars/Olympus 0 2 * * *", "custom"],
    ["", "custom"],
  ])("opens %j as %s without rewriting it", (initial, mode) => {
    render(<Editor initial={initial} />);
    expect(frequency()).toHaveValue(mode);
    if (mode === "custom") expect(expression()).toHaveValue(initial);
    expect(onChange).not.toHaveBeenCalled();
    expect(onValidity).toHaveBeenLastCalledWith(true);
  });

  it("uses the browser zone when an interval first becomes a time of day, and undoes that on the way back", () => {
    render(<Editor initial="0 */2 * * *" />);
    expect(zone()).toHaveValue("UTC");
    change(frequency(), "daily");
    expect(zone()).toHaveValue("Asia/Shanghai");
    expect(onChange).toHaveBeenLastCalledWith("CRON_TZ=Asia/Shanghai 0 2 * * *");
    change(frequency(), "hours");
    expect(zone()).toHaveValue("UTC");
    expect(onChange).toHaveBeenLastCalledWith("0 */2 * * *");
  });

  it("keeps an existing UTC time of day in UTC until the zone is changed explicitly", () => {
    render(<Editor initial="0 2 * * *" />);
    change(screen.getByLabelText("Execution time"), "03:30");
    expect(onChange).toHaveBeenLastCalledWith("30 3 * * *");
    change(frequency(), "weekly");
    expect(onChange).toHaveBeenLastCalledWith("30 3 * * 0");
    change(zone(), "Asia/Shanghai");
    expect(onChange).toHaveBeenLastCalledWith("CRON_TZ=Asia/Shanghai 30 3 * * 0");
    expectEstimate("2026-10-18 03:30 (UTC+08:00)");
    change(zone(), "UTC");
    expect(onChange).toHaveBeenLastCalledWith("30 3 * * 0");
  });

  it("offers only the user's, UTC and original zones and preserves the original prefix", () => {
    render(<Editor initial="TZ=America/New_York 30 2 * * *" />);
    expect([...zone().querySelectorAll("option")].map((option) => option.textContent)).toEqual([
      "Asia/Shanghai (your time zone)", "UTC", "America/New_York (current schedule)",
    ]);
    change(screen.getByLabelText("Execution time"), "04:00");
    expect(onChange).toHaveBeenLastCalledWith("TZ=America/New_York 0 4 * * *");
    change(zone(), "Asia/Shanghai");
    change(zone(), "America/New_York");
    expect(onChange).toHaveBeenLastCalledWith("TZ=America/New_York 0 4 * * *");
  });

  it("restores the custom expression after visiting another frequency", () => {
    render(<Editor initial="0 2 * * 1-5" />);
    change(frequency(), "daily");
    expect(onChange).toHaveBeenLastCalledWith("0 2 * * *");
    change(frequency(), "custom");
    expect(expression()).toHaveValue("0 2 * * 1-5");
    expect(onChange).toHaveBeenLastCalledWith("0 2 * * 1-5");
  });

  it("carries a typed expression and its zone into the matching frequency", () => {
    render(<Editor initial="0 2 * * *" />);
    change(frequency(), "custom");
    change(expression(), "CRON_TZ=Europe/Paris 15 6 * * 1,3");
    change(frequency(), "weekly");
    expect(screen.getByLabelText("Execution time")).toHaveValue("06:15");
    expect(zone()).toHaveValue("Europe/Paris");
    expect(screen.getByRole("button", { name: "Wed" })).toHaveAttribute("aria-pressed", "true");
  });

  it("blocks a zone without schedule fields", () => {
    render(<Editor initial="@daily" />);
    change(expression(), "CRON_TZ=Asia/Shanghai");
    expect(expression()).toHaveAccessibleDescription(/Add the five schedule fields/);
    expect(onValidity).toHaveBeenLastCalledWith(false);
    change(expression(), "CRON_TZ=Asia/Shanghai 0 2 * * *");
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(onValidity).toHaveBeenLastCalledWith(true);
  });

  it("blocks incomplete fields and restores the last valid ones when the frequency changes", () => {
    render(<Editor initial="30 4 * * *" />);
    change(screen.getByLabelText("Execution time"), "");
    expect(screen.getByLabelText("Execution time")).toHaveAccessibleDescription(/settings are invalid/);
    expect(screen.queryByText(/Next run/)).not.toBeInTheDocument();
    expect(onValidity).toHaveBeenLastCalledWith(false);
    expect(onChange).not.toHaveBeenCalled();
    change(frequency(), "monthly");
    change(frequency(), "daily");
    expect(screen.getByLabelText("Execution time")).toHaveValue("04:30");
    expect(onValidity).toHaveBeenLastCalledWith(true);
  });

  it("freezes every control while busy without losing the invalid draft", () => {
    const { rerender } = render(<Editor />);
    change(screen.getByLabelText("Minute interval"), "60");
    rerender(<Editor busy />);
    expect(frequency()).toBeDisabled();
    expect(zone()).toBeDisabled();
    expect(screen.getByLabelText("Minute interval")).toBeDisabled();
    expect(screen.getByLabelText("Minute interval")).toHaveValue(60);
    expect(onValidity).toHaveBeenLastCalledWith(false);
  });

  it("drops an invalid draft when disabled, so re-enabling starts from the saved schedule", () => {
    const { rerender } = render(<Editor initial="30 4 * * *" />);
    change(screen.getByLabelText("Execution time"), "");
    rerender(<Editor initial="30 4 * * *" disabled />);
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    rerender(<Editor initial="30 4 * * *" />);
    expect(screen.getByLabelText("Execution time")).toHaveValue("04:30");
    expect(onValidity).toHaveBeenLastCalledWith(true);
  });

  it("reopens the fields when the value is replaced from outside", () => {
    const { rerender } = render(<CronGenerator id="cron-test" consumer="task" value="*/15 * * * *" onChange={onChange} />);
    rerender(<CronGenerator id="cron-test" consumer="task" value="CRON_TZ=Asia/Shanghai 0 3 * * 1,3" onChange={onChange} />);
    expect(frequency()).toHaveValue("weekly");
    expect(zone()).toHaveValue("Asia/Shanghai");
    expect(screen.getByRole("button", { name: "Mon" })).toHaveAttribute("aria-pressed", "true");
    expect(onChange).not.toHaveBeenCalled();
  });

  it("keeps the last selected weekday", () => {
    render(<Editor initial="0 2 * * 1" />);
    expect(screen.getByRole("button", { name: "Mon" })).toBeDisabled();
  });

  it.each(["zh", "en"] as const)("never shows an unfilled placeholder in %s", async (language) => {
    await act(async () => { await setLanguage(language); });
    const { container } = render(<Editor initial="*/7 * * * *" />);
    const select = container.querySelector<HTMLSelectElement>("#cron-test")!;
    for (const mode of ["minutes", "hours", "daily", "weekly", "monthly", "custom"]) {
      change(select, mode);
      expect(container.textContent).not.toContain("{{");
    }
    await act(async () => { await setLanguage("en"); });
  });
});

describe("CronGenerator for reports", () => {
  it("uses only the report slot and raw expression, without a browser estimate", () => {
    const { rerender } = render(<CronGenerator consumer="report" value="*/15 * * * *" onChange={vi.fn()} preview={<p>Server preview controls</p>} />);
    expect(screen.getByText("By expression */15 * * * *")).toBeVisible();
    expect(screen.getByText("Server preview controls")).toBeVisible();
    expect(screen.queryByText("Every 15 minutes")).not.toBeInTheDocument();
    expect(screen.queryByText(/Next run \(estimate\)/)).not.toBeInTheDocument();
    expect(vi.getTimerCount()).toBe(0);
    rerender(<CronGenerator consumer="report" value=" " onChange={vi.fn()} preview={<p>Server preview controls</p>} />);
    expect(screen.queryByText("Server preview controls")).not.toBeInTheDocument();
  });

  it("never offers or writes a time zone", () => {
    const { rerender } = render(<CronGenerator id="cron-test" consumer="report" value="0 8 * * 1" onChange={onChange} preview={null} />);
    fireEvent.click(screen.getByRole("button", { name: "Visual builder" }));
    expect(screen.queryByRole("combobox", { name: "Time zone" })).not.toBeInTheDocument();
    change(frequency(), "daily");
    expect(onChange).toHaveBeenLastCalledWith("0 8 * * *");
    rerender(<CronGenerator id="cron-test" consumer="report" value="0 8 * * *" onChange={onChange} preview={null} />);
    change(screen.getByLabelText("Execution time"), "");
    expect(screen.getByRole("alert")).toBeVisible();
    // Collapsing keeps the unfinished builder blocked until it is fixed or replaced.
    fireEvent.click(screen.getByRole("button", { name: "Collapse builder" }));
    expect(screen.getByRole("alert")).toBeVisible();
    fireEvent.click(screen.getByRole("button", { name: "Daily at 2 AM" }));
    expect(onChange).toHaveBeenLastCalledWith("0 2 * * *");
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });
});
