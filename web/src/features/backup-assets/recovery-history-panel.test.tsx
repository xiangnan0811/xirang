import { fireEvent, render as renderPlain, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { MemoryRouter } from "react-router-dom";
import { describe, expect, it, vi } from "vitest";

import { formatTime } from "@/lib/date-utils";
import { server } from "@/test/mocks/server";

import { renderBackupSurface as render } from "./__tests__/test-utils";
import { RecoveryHistoryPanel } from "./recovery-history-panel";

const API = "/api/v1";
const pointId = "3".repeat(32);

const ok = (data: unknown) => HttpResponse.json({ code: 0, message: "ok", data });

function rawItem(n: number, overrides: Record<string, unknown> = {}) {
  return {
    job_id: n.toString(16).padStart(32, "0"), plan_id: (n + 100).toString(16).padStart(32, "0"),
    recovery_point_id: pointId, target_node_id: 9, state: "succeeded", phase: "succeeded",
    created_at: "2026-12-12T15:20:52Z", updated_at: "2026-12-12T15:21:30Z", estimated_bytes: 4096,
    total_items: 7, completed_items: 7, bytes_written: 4096, files_published: true, start_requested: false,
    destination: `restore-${n}`, task_name: `Task ${n}`, node_name: "nas-east", ...overrides,
  };
}

/** Serves `/recovery-jobs` from `respond` and records every query it was asked. */
function serveHistory(respond: (params: URLSearchParams, call: number) => Response | Promise<Response>) {
  const queries: URLSearchParams[] = [];
  server.use(
    http.get(`${API}/nodes`, () => ok([
      { id: 9, name: "nas-east", host: "10.0.0.9" },
      { id: 12, name: "edge-west", host: "10.0.0.12" },
    ])),
    http.get(`${API}/recovery-jobs`, ({ request }) => {
      const params = new URL(request.url).searchParams;
      queries.push(params);
      return respond(params, queries.length);
    }),
  );
  return queries;
}

function page(items: unknown[], extra: Record<string, unknown> = {}) {
  return ok({ schema_version: 1, active_count: 0, items, ...extra });
}

describe("RecoveryHistoryPanel", () => {
  it("lists every restore with an honest status, its target and a link back to the job detail", async () => {
    const queries = serveHistory(() => page([
      rawItem(1, {
        state: "needs_attention", phase: "checking", start_requested: true, failure_code: "execution_timeout",
        absolute_destination: "/srv/apps/restore-1", updated_at: "2026-12-12T15:46:00Z",
      }),
      rawItem(2, { state: "running", phase: "awaiting_files", files_published: false, completed_items: 3 }),
    ], { active_count: 1 }));

    render(<RecoveryHistoryPanel token="token" refreshMs={0} />);

    const list = await screen.findByRole("list", { name: /Restores|恢复列表/ });
    expect(Object.fromEntries(queries[0])).toEqual({ status: "all", limit: "25" });
    const rows = within(list).getAllByRole("listitem");
    expect(rows).toHaveLength(2);
    expect(within(rows[0]).getByText(/Files delivered · app status unconfirmed|文件已交付 · 应用状态未确认/)).toBeInTheDocument();
    expect(within(rows[0]).queryByText(/Restore failed|恢复失败/)).not.toBeInTheDocument();
    expect(within(rows[0]).getByText("/srv/apps/restore-1")).toBeInTheDocument();
    expect(within(rows[0]).getByRole("link", { name: /Open details|查看详情/ })).toHaveAttribute(
      "href",
      `/app/backups/recovery?planId=${(101).toString(16).padStart(32, "0")}&jobId=${"1".padStart(32, "0")}&guided=1`,
    );
    expect(within(rows[1]).getByRole("progressbar")).toHaveAttribute("aria-valuenow", "3");
    expect(within(rows[1]).getByText(/^(3 \/ 7 items|3 \/ 7 项)$/)).toBeInTheDocument();
    // Only confirmed items are known here; bytes of a file still in transit would read as a stall.
    expect(rows[1]).not.toHaveTextContent(/\d\s?(B|KB|MB|GB)\b/);
    expect(screen.getByRole("tab", { name: /In progress|进行中/ })).toHaveTextContent("1");
  });

  it("opens on the in-progress tab with its heading focused when entered from an in-progress link", async () => {
    const queries = serveHistory(() => page([rawItem(2, { state: "running", phase: "awaiting_files", files_published: false })], { active_count: 2 }));

    renderPlain(
      <MemoryRouter initialEntries={["/app/backups/recovery#recovery-active"]}>
        <RecoveryHistoryPanel token="token" refreshMs={0} />
      </MemoryRouter>,
    );

    expect(screen.getByRole("tab", { name: /In progress|进行中/ })).toHaveAttribute("aria-selected", "true");
    expect(document.activeElement?.id).toBe("recovery-history-title");
    await screen.findByRole("list", { name: /Restores|恢复列表/ });
    expect(queries[0].get("status")).toBe("active");
  });

  it("labels a readiness timeout after delivery as delivered, never as a failed restore", async () => {
    serveHistory(() => page([rawItem(1, {
      state: "succeeded", phase: "failed", start_requested: true, failure_code: "readiness_timeout",
    })]));

    render(<RecoveryHistoryPanel token="token" refreshMs={0} />);

    const row = within(await screen.findByRole("list", { name: /Restores|恢复列表/ })).getByRole("listitem");
    expect(within(row).getByText(/app readiness check timed out|应用就绪检查超时/)).toBeInTheDocument();
    expect(within(row).getByText(/readiness check timed out|就绪检查超时。/)).toBeInTheDocument();
    expect(within(row).queryByText(/Restore failed|恢复失败/)).not.toBeInTheDocument();
  });

  it("shows a timed-out restore as successful with its recheck time once a later check found the app ready", async () => {
    serveHistory(() => page([rawItem(1, {
      state: "needs_attention", phase: "failed", start_requested: true, failure_code: "readiness_timeout",
      updated_at: "2026-12-12T15:23:12Z", guided_readiness: { status: "ready", checked_at: "2026-12-12T15:50:50Z" },
    })]));

    render(<RecoveryHistoryPanel token="token" refreshMs={0} />);

    const row = within(await screen.findByRole("list", { name: /Restores|恢复列表/ })).getByRole("listitem");
    expect(within(row).getByText(/^(Files delivered · App ready · Verify your data|文件已交付 · 应用就绪 · 业务数据待核实)$/)).toBeInTheDocument();
    expect(row).toHaveTextContent(new RegExp(`(Rechecked|复查于) ${formatTime("2026-12-12T15:50:50Z")}`));
    expect(row).not.toHaveTextContent(/Last update|最后更新/);
    expect(within(row).queryByText(/timed out|超时|Restore failed|恢复失败|unconfirmed|未确认/)).not.toBeInTheDocument();
  });

  it("asks the server for in-progress restores only and explains an empty result", async () => {
    const user = userEvent.setup();
    const queries = serveHistory((params) => page(params.get("status") === "all" ? [rawItem(1)] : []));

    render(<RecoveryHistoryPanel token="token" refreshMs={0} />);
    await screen.findByRole("list", { name: /Restores|恢复列表/ });
    await user.click(screen.getByRole("tab", { name: /In progress|进行中/ }));

    expect(await screen.findByText(/Nothing is restoring right now|当前没有正在进行的恢复/)).toBeInTheDocument();
    expect(queries.at(-1)?.get("status")).toBe("active");
    expect(screen.getByRole("tab", { name: /In progress|进行中/ })).toHaveAttribute("aria-selected", "true");
  });

  it("continues with the identical query and the server cursor, then reloads from the start when it expires", async () => {
    const user = userEvent.setup();
    let expire = false;
    const queries = serveHistory((params) => {
      if (!params.has("cursor")) return page([rawItem(1), rawItem(2)], { next_cursor: "page.two" });
      if (expire) return HttpResponse.json({ code: 400, message: "请求参数不合法" }, { status: 400 });
      return page([rawItem(3)], { next_cursor: "page.three" });
    });

    render(<RecoveryHistoryPanel token="token" refreshMs={0} />);
    await screen.findByRole("list", { name: /Restores|恢复列表/ });
    await user.click(screen.getByRole("button", { name: /Load more|加载更多/ }));

    await waitFor(() => expect(screen.getAllByRole("listitem")).toHaveLength(3));
    const second = new URLSearchParams(queries[1]);
    expect(second.get("cursor")).toBe("page.two");
    second.delete("cursor");
    expect(second.toString()).toBe(queries[0].toString());

    expire = true;
    await user.click(screen.getByRole("button", { name: /Load more|加载更多/ }));
    expect(await screen.findByText(/page expired|本页已过期/)).toBeInTheDocument();
    expect(screen.getAllByRole("listitem")).toHaveLength(3);

    await user.click(screen.getByRole("button", { name: /Reload from start|从头重新加载/ }));
    await waitFor(() => expect(screen.getAllByRole("listitem")).toHaveLength(2));
    expect(queries.at(-1)?.has("cursor")).toBe(false);
  });

  it("shows a retryable error instead of an empty list when the service is unavailable", async () => {
    const user = userEvent.setup();
    serveHistory((_params, call) => call === 1
      ? HttpResponse.json({ code: 503, message: "恢复服务暂不可用" }, { status: 503 })
      : page([rawItem(1)]));

    render(<RecoveryHistoryPanel token="token" refreshMs={0} />);

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent(/recovery service is unavailable|恢复服务暂不可用/);
    expect(screen.queryByText(/No restores yet|还没有恢复记录/)).not.toBeInTheDocument();
    await user.click(within(alert).getByRole("button", { name: /Try again|重试/ }));
    expect(await screen.findByRole("list", { name: /Restores|恢复列表/ })).toBeInTheDocument();
  });

  it.each([
    ["a refresh", /^(Refresh|刷新)$/, false],
    ["the next page", /Load more|加载更多/, true],
  ] as const)("clears the list when %s is no longer permitted", async (_label, action, paged) => {
    const user = userEvent.setup();
    let forbidden = false;
    serveHistory(() => forbidden
      ? HttpResponse.json({ code: 403, message: "forbidden" }, { status: 403 })
      : page([rawItem(1)], paged ? { next_cursor: "page.two" } : {}));

    render(<RecoveryHistoryPanel token="token" refreshMs={0} />);
    await screen.findByRole("list", { name: /Restores|恢复列表/ });
    forbidden = true;
    await user.click(screen.getByRole("button", { name: action }));

    expect(await screen.findByRole("alert")).toBeInTheDocument();
    expect(screen.queryByRole("list", { name: /Restores|恢复列表/ })).not.toBeInTheDocument();
    expect(screen.queryByText("Task 1")).not.toBeInTheDocument();
  });

  it("starts from the route's recovery point and node filters, and drops a removed filter from the query", async () => {
    const user = userEvent.setup();
    const queries = serveHistory(() => page([rawItem(1)]));

    render(<RecoveryHistoryPanel token="token" recoveryPointId={pointId} taskId={4} refreshMs={0} />);
    await screen.findByRole("list", { name: /Restores|恢复列表/ });
    expect(queries[0].get("recovery_point_id")).toBe(pointId);
    expect(queries[0].get("task_id")).toBe("4");

    const nodeSelect = screen.getByLabelText(/Target node|目标节点/);
    await waitFor(() => expect(nodeSelect).toBeEnabled());
    await user.selectOptions(nodeSelect, "12");
    await waitFor(() => expect(queries.at(-1)?.get("target_node_id")).toBe("12"));

    await user.click(screen.getByRole("button", { name: /Remove filter: Recovery point|移除筛选：恢复点/ }));
    await waitFor(() => expect(queries.at(-1)?.has("recovery_point_id")).toBe(false));
    expect(queries.at(-1)?.get("task_id")).toBe("4");
    expect(queries.at(-1)?.get("target_node_id")).toBe("12");
  });

  it("does not send an inverted date range", async () => {
    const queries = serveHistory(() => page([rawItem(1)]));

    render(<RecoveryHistoryPanel token="token" refreshMs={0} />);
    await screen.findByRole("list", { name: /Restores|恢复列表/ });

    fireEvent.change(screen.getByLabelText(/Started until|开始日期（止）/), { target: { value: "2026-12-01" } });
    await waitFor(() => expect(queries.at(-1)?.get("to")).not.toBeNull());
    const sent = queries.length;
    fireEvent.change(screen.getByLabelText(/Started from|开始日期（起）/), { target: { value: "2026-12-05" } });

    expect(await screen.findByText(/start date must be on or before|起始日期不能晚于结束日期/)).toBeInTheDocument();
    expect(queries.slice(sent).every((query) => !query.has("from"))).toBe(true);
  });

  it("copies an absolute link to the restore detail", async () => {
    const user = userEvent.setup();
    serveHistory(() => page([rawItem(1)]));
    const writeText = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();

    render(<RecoveryHistoryPanel token="token" refreshMs={0} />);
    await user.click(await screen.findByRole("button", { name: /Copy link|复制链接/ }));

    expect(writeText).toHaveBeenCalledWith(
      `${window.location.origin}/app/backups/recovery?planId=${(101).toString(16).padStart(32, "0")}&jobId=${"1".padStart(32, "0")}&guided=1`,
    );
    writeText.mockRestore();
  });

  it("lists both application and database roles for split restores, keeps legacy rows, and handles ID-only database targets", async () => {
    serveHistory(() => page([
      rawItem(1, { database_target_node_id: 12, database_node_name: "edge-west", absolute_destination: "/srv/app/restore-1" }),
      rawItem(2, { database_target_node_id: 15 }),
      rawItem(3),
    ]));

    render(<RecoveryHistoryPanel token="token" refreshMs={0} />);

    const rows = within(await screen.findByRole("list", { name: /Restores|恢复列表/ })).getAllByRole("listitem");
    expect(rows).toHaveLength(3);
    expect(within(rows[0]).getByText(/^(App node|应用节点)$/)).toBeInTheDocument();
    expect(within(rows[0]).getByText("nas-east")).toBeInTheDocument();
    expect(within(rows[0]).getByText(/^(Database node|数据库节点)$/)).toBeInTheDocument();
    expect(within(rows[0]).getByText("edge-west")).toBeInTheDocument();
    expect(within(rows[0]).getByText(/^(App directory|应用目录)$/)).toBeInTheDocument();

    expect(within(rows[1]).getByText(/^(Database node|数据库节点)$/)).toBeInTheDocument();
    expect(within(rows[1]).getByText(/^(Node #15|节点 #15)$/)).toBeInTheDocument();

    expect(within(rows[2]).getByText(/^(Target|目标)$/)).toBeInTheDocument();
    expect(within(rows[2]).getByText(/^(Destination|目标目录)$/)).toBeInTheDocument();
    expect(within(rows[2]).queryByText(/^(Database node|数据库节点)$/)).not.toBeInTheDocument();
  });

  it("includes archived nodes, disambiguates duplicate names, filters by Y and deduplicates paged results", async () => {
    const user = userEvent.setup();
    const nodeUrls: string[] = [];
    const jobQueries: URLSearchParams[] = [];
    server.use(
      http.get(`${API}/nodes`, ({ request }) => {
        nodeUrls.push(request.url);
        return ok([
          { id: 9, name: "shared-host", host: "10.0.0.9", archived: false },
          { id: 12, name: "shared-host", host: "10.0.0.12", archived: true },
        ]);
      }),
      http.get(`${API}/recovery-jobs`, ({ request }) => {
        const params = new URL(request.url).searchParams;
        jobQueries.push(params);
        if (!params.has("cursor")) {
          return page([
            rawItem(1, { node_name: "shared-host", database_target_node_id: 12, database_node_name: "shared-host" }),
          ], { next_cursor: "page.two" });
        }
        return page([
          rawItem(1, { node_name: "shared-host", database_target_node_id: 12, database_node_name: "shared-host" }),
          rawItem(2, { target_node_id: 9, node_name: "shared-host", database_target_node_id: 12, database_node_name: "shared-host" }),
        ]);
      }),
    );

    render(<RecoveryHistoryPanel token="token" refreshMs={0} />);
    const row = within(await screen.findByRole("list", { name: /Restores|恢复列表/ })).getByRole("listitem");
    expect(nodeUrls[0]).toContain("include_archived=true");
    expect(within(row).getByText("shared-host (#9)")).toBeInTheDocument();
    expect(within(row).getByText(/shared-host \(#12\)(（已归档）| \(archived\))/)).toBeInTheDocument();

    const nodeSelect = screen.getByLabelText(/Target node|目标节点/);
    await waitFor(() => expect(nodeSelect).toBeEnabled());
    expect(within(nodeSelect).getByRole("option", { name: "shared-host (#9)" })).toBeInTheDocument();
    expect(within(nodeSelect).getByRole("option", { name: /shared-host \(#12\)(（已归档）| \(archived\))/ })).toBeInTheDocument();

    await user.selectOptions(nodeSelect, "12");
    await waitFor(() => expect(jobQueries.at(-1)?.get("target_node_id")).toBe("12"));
    expect(jobQueries.at(-1)?.has("database_target_node_id")).toBe(false);

    await user.click(screen.getByRole("button", { name: /Load more|加载更多/ }));
    await waitFor(() => expect(screen.getAllByRole("listitem")).toHaveLength(2));
    const paged = new URLSearchParams(jobQueries.at(-1));
    expect(paged.get("cursor")).toBe("page.two");
    expect(paged.get("target_node_id")).toBe("12");
  });

  it("disambiguates identical X and Y node names even when the node list fails to load", async () => {
    server.use(
      http.get(`${API}/nodes`, () => HttpResponse.json({ code: 503, message: "unavailable" }, { status: 503 })),
      http.get(`${API}/recovery-jobs`, () => page([
        rawItem(1, { target_node_id: 9, node_name: "twin", database_target_node_id: 12, database_node_name: "twin" }),
      ])),
    );

    render(<RecoveryHistoryPanel token="token" refreshMs={0} />);
    const row = within(await screen.findByRole("list", { name: /Restores|恢复列表/ })).getByRole("listitem");
    expect(within(row).getByText("twin (#9)")).toBeInTheDocument();
    expect(within(row).getByText("twin (#12)")).toBeInTheDocument();
    expect(screen.getByText(/Node list unavailable|无法读取节点列表/)).toBeInTheDocument();
  });

  it("withdraws success on unknown drift recheck and never turns a canceled row into ready", async () => {
    serveHistory(() => page([
      rawItem(1, {
        state: "succeeded", phase: "succeeded", start_requested: true,
        guided_readiness: { status: "unknown", checked_at: "2026-12-12T15:50:50Z" },
      }),
      rawItem(2, {
        state: "needs_attention", phase: "failed", start_requested: true, failure_code: "readiness_timeout",
        guided_readiness: { status: "unknown", checked_at: "2026-12-12T15:51:50Z" },
      }),
      rawItem(3, {
        state: "canceled", phase: "awaiting_files", files_published: true, start_requested: true,
        guided_readiness: { status: "ready", checked_at: "2026-12-12T15:52:50Z" },
      }),
    ]));

    render(<RecoveryHistoryPanel token="token" refreshMs={0} />);
    const rows = within(await screen.findByRole("list", { name: /Restores|恢复列表/ })).getAllByRole("listitem");
    expect(within(rows[0]).getByText(/^(Files delivered · app status unconfirmed|文件已交付 · 应用状态未确认)$/)).toBeInTheDocument();
    expect(rows[0]).toHaveTextContent(new RegExp(`(Rechecked|复查于) ${formatTime("2026-12-12T15:50:50Z")}`));
    expect(within(rows[1]).getByText(/^(Files delivered · app status unconfirmed|文件已交付 · 应用状态未确认)$/)).toBeInTheDocument();
    expect(within(rows[1]).queryByText(/timed out|超时/)).not.toBeInTheDocument();
    expect(within(rows[2]).getByText(/^(Canceled|已取消)$/)).toBeInTheDocument();
    expect(within(rows[2]).queryByText(/App ready|应用就绪/)).not.toBeInTheDocument();
  });
});
