import "@testing-library/jest-dom/vitest";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { http, HttpResponse } from "msw";
import { server } from "@/test/mocks/server";
import { announceGuidedRecoveryChange, useGuidedRecoveryNotifications } from "@/hooks/use-guided-recovery-notifications";
import { GuidedRecoveryNotificationsCard } from "./guided-recovery-notifications";

const { navigateMock } = vi.hoisted(() => ({ navigateMock: vi.fn() }));

vi.mock("react-router-dom", async () => {
  const actual = await vi.importActual<typeof import("react-router-dom")>("react-router-dom");
  return { ...actual, useNavigate: () => navigateMock };
});

const API = "/api/v1";
const PLAN_A = "1".repeat(32);
const JOB_A = "2".repeat(32);
const PLAN_B = "3".repeat(32);
const JOB_B = "4".repeat(32);
const ok = (data: unknown) => HttpResponse.json({ code: 0, message: "ok", data });
const unread = (items: unknown[]) => ok({ schema_version: 1, unread_count: items.length, items });
const created = new Date(Date.now() - 60 * 60_000).toISOString();
const failedNotice = { job_id: JOB_A, plan_id: PLAN_A, outcome: "failed", created_at: created };
const unknownNotice = { job_id: JOB_B, plan_id: PLAN_B, outcome: "unknown", created_at: created };

function Harness() {
  const state = useGuidedRecoveryNotifications("test-token", "admin");
  return <GuidedRecoveryNotificationsCard state={state} />;
}

function renderCard() {
  return render(<MemoryRouter><Harness /></MemoryRouter>);
}

describe("GuidedRecoveryNotificationsCard", () => {
  beforeEach(() => {
    navigateMock.mockReset();
  });

  it("列出每条恢复结果，查看打开对应作业并标记已读", async () => {
    const user = userEvent.setup();
    const reads: string[] = [];
    server.use(
      http.get(`${API}/recovery-jobs/notifications`, () =>
        unread([failedNotice, unknownNotice].filter((item) => !reads.includes(item.job_id)))),
      http.post(`${API}/recovery-jobs/:id/notification-read`, ({ params }) => {
        reads.push(String(params.id));
        return ok({ schema_version: 1 });
      }),
    );

    renderCard();

    const card = await screen.findByRole("region", { name: "恢复结果" });
    expect(await within(card).findByText("2 条恢复结果未读")).toBeInTheDocument();
    expect(within(card).getByText("恢复失败")).toBeInTheDocument();
    expect(within(card).getByText("结果待确认")).toBeInTheDocument();

    await user.click(within(card).getByRole("button", { name: "查看恢复结果：结果待确认，作业 44444444" }));
    expect(navigateMock).toHaveBeenCalledWith(`/app/backups/recovery?planId=${PLAN_B}&jobId=${JOB_B}&guided=1`);
    await waitFor(() => expect(within(card).queryByText("结果待确认")).not.toBeInTheDocument());
    expect(reads).toEqual([JOB_B]);
    expect(within(card).getByText("恢复失败")).toBeInTheDocument();
  });

  it("标为已读失败时保留该条并提示重试", async () => {
    const user = userEvent.setup();
    server.use(
      http.get(`${API}/recovery-jobs/notifications`, () => unread([failedNotice])),
      http.post(`${API}/recovery-jobs/:id/notification-read`, () =>
        HttpResponse.json({ code: 404, message: "通知不存在", data: null }, { status: 404 })),
    );

    renderCard();

    await user.click(await screen.findByRole("button", { name: "将恢复结果标为已读：恢复失败，作业 22222222" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("未能标为已读，请重试。");
    expect(screen.getByText("恢复失败")).toBeInTheDocument();
    expect(navigateMock).not.toHaveBeenCalled();
  });

  it("复查确认后立即重读，同一未读通知改为成功且保留原时间", async () => {
    let outcome = "partial";
    server.use(http.get(`${API}/recovery-jobs/notifications`, () =>
      unread([{ ...failedNotice, outcome }])));

    renderCard();

    const card = await screen.findByRole("region", { name: "恢复结果" });
    expect(await within(card).findByText("文件已恢复，启动未完成")).toBeInTheDocument();
    outcome = "success";
    act(() => announceGuidedRecoveryChange());
    expect(await within(card).findByText("文件已交付 · 应用就绪 · 业务数据待核实")).toBeInTheDocument();
    expect(within(card).queryByText("文件已恢复，启动未完成")).not.toBeInTheDocument();
    expect(within(card).getByText("1 条恢复结果未读")).toBeInTheDocument();
    expect(card.querySelector("time")).toHaveAttribute("dateTime", created);
  });

  it("网络漂移或未就绪复查后撤销原成功通知并保留原时间与详情入口", async () => {
    const user = userEvent.setup();
    let outcome = "success";
    server.use(
      http.get(`${API}/recovery-jobs/notifications`, () => unread([{ ...failedNotice, outcome }])),
      http.post(`${API}/recovery-jobs/:id/notification-read`, () => ok({ schema_version: 1 })),
    );

    renderCard();

    const card = await screen.findByRole("region", { name: "恢复结果" });
    expect(await within(card).findByText("文件已交付 · 应用就绪 · 业务数据待核实")).toBeInTheDocument();

    outcome = "unknown";
    act(() => announceGuidedRecoveryChange());
    expect(await within(card).findByText("结果待确认")).toBeInTheDocument();
    expect(within(card).queryByText("文件已交付 · 应用就绪 · 业务数据待核实")).not.toBeInTheDocument();
    expect(card.querySelector("time")).toHaveAttribute("dateTime", created);

    outcome = "partial";
    act(() => announceGuidedRecoveryChange());
    expect(await within(card).findByText("文件已恢复，启动未完成")).toBeInTheDocument();
    expect(within(card).queryByText("结果待确认")).not.toBeInTheDocument();

    await user.click(within(card).getByRole("button", { name: "查看恢复结果：文件已恢复，启动未完成，作业 22222222" }));
    expect(navigateMock).toHaveBeenCalledWith(`/app/backups/recovery?planId=${PLAN_A}&jobId=${JOB_A}&guided=1`);
  });

  it("无未读时显示空状态，读取失败时显示错误并可重试", async () => {
    const user = userEvent.setup();
    let fail = true;
    server.use(http.get(`${API}/recovery-jobs/notifications`, () =>
      fail ? HttpResponse.json({ code: 500, message: "boom", data: null }, { status: 500 }) : unread([])));

    renderCard();

    expect(await screen.findByText("恢复结果读取失败")).toBeInTheDocument();
    expect(screen.queryByText("暂无未读恢复结果")).not.toBeInTheDocument();
    fail = false;
    await user.click(screen.getByRole("button", { name: "重新读取恢复结果" }));
    expect(await screen.findByText("暂无未读恢复结果")).toBeInTheDocument();
    expect(screen.queryByText("恢复结果读取失败")).not.toBeInTheDocument();
  });
});
