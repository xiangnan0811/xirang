import "@testing-library/jest-dom/vitest";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import { TaskEditorDialog } from "@/components/task-create-dialog";
import { toast } from "@/components/ui/toast-sonner";
import type { NodeRecord, PolicyRecord, TaskRecord } from "@/types/domain";
import { ApiError } from "@/lib/api/core";

vi.mock("@/components/ui/toast-sonner", () => ({
  toast: {
    success: vi.fn(),
    error: vi.fn(),
  },
}));

function createNode(id: number, name: string): NodeRecord {
  return {
    id,
    name,
    host: `${name}.example.com`,
    address: `10.0.0.${id}`,
    ip: `10.0.0.${id}`,
    port: 22,
    username: "root",
    authType: "key",
    keyId: "key-1",
    basePath: "/",
    status: "online",
    tags: ["prod"],
    lastSeenAt: "2026-03-10 10:00:00",
    lastBackupAt: "2026-03-10 09:30:00",
    connectionLatencyMs: 12,
    backupDir: name,
  };
}

function createPolicy(id: number, name: string): PolicyRecord {
  return {
    id,
    name,
    sourcePath: `/data/${id}/src`,
    targetPath: `/data/${id}/dst`,
    cron: "0 */2 * * *",
    naturalLanguage: "每 2 小时执行一次",
    enabled: true,
    criticalThreshold: 1,
    nodeIds: [],
    verifyEnabled: false,
    verifySampleRate: 0,
    drillEnabled: false,
    drillCron: "",
    drillRestorePath: "/tmp/xirang-drill",
    drillPreVerify: "",
    drillVerify: "",
    drillPostVerify: "",
    drillAutoCleanup: true,
  };
}

function createTask(): TaskRecord {
  return {
    id: 101,
    name: "原始任务名",
    policyName: "每日备份",
    policyId: 1,
    nodeName: "node-1",
    nodeId: 1,
    status: "pending",
    progress: 0,
    startedAt: "2026-03-10 08:00:00",
    rsyncSource: "/old/source",
    rsyncTarget: "/old/target",
    executorType: "rsync",
    revision: "9007199254740993",
    cronSpec: "0 0 * * *",
    speedMbps: 0,
    enabled: true,
  };
}

describe("TaskEditorDialog", () => {
  it("编辑模式只提交实际改动的字段并携带精确 revision 字符串", async () => {
    const user = userEvent.setup();
    const onUpdate = vi.fn().mockResolvedValue(undefined);
    const onOpenChange = vi.fn();

    render(
      <TaskEditorDialog
        open
        onOpenChange={onOpenChange}
        nodes={[createNode(1, "node-1"), createNode(2, "node-2")]}
        policies={[createPolicy(1, "每日备份"), createPolicy(2, "每小时同步")]}
        onUpdate={onUpdate}
        editingTask={createTask()}
      />
    );

    expect(screen.getByText("编辑任务")).toBeInTheDocument();
    expect(screen.getByLabelText("任务名称")).toHaveValue("原始任务名");
    expect(screen.getByLabelText("目标节点")).toHaveValue("1");
    expect(screen.getByLabelText("关联策略（可选）")).toHaveValue("1");
    expect(screen.getByLabelText("Cron（可选）")).toHaveValue("0 0 * * *");
    expect(screen.getByLabelText("Rsync 源路径")).toHaveValue("/old/source");
    expect(screen.getByText("/old/target")).toBeInTheDocument();

    await user.clear(screen.getByLabelText("任务名称"));
    await user.type(screen.getByLabelText("任务名称"), "  重命名任务  ");
    await user.selectOptions(screen.getByLabelText("目标节点"), "2");
    await user.selectOptions(screen.getByLabelText("关联策略（可选）"), "2");
    await user.clear(screen.getByLabelText("Cron（可选）"));
    await user.type(screen.getByLabelText("Cron（可选）"), "  0 */4 * * *  ");
    await user.clear(screen.getByLabelText("Rsync 源路径"));
    await user.type(screen.getByLabelText("Rsync 源路径"), "  /new/source  ");

    await user.click(screen.getByRole("button", { name: "保存修改" }));

    expect(onUpdate).toHaveBeenCalledWith({
      expectedRevision: "9007199254740993",
      name: "重命名任务",
      nodeId: 2,
      policyId: 2,
      rsyncSource: "/new/source",
      cronSpec: "0 */4 * * *",
    });
    expect(toast.error).not.toHaveBeenCalled();
  });

  it("关闭后以新建模式重新打开时会重置为默认草稿", () => {
    const onUpdate = vi.fn().mockResolvedValue(undefined);
    const onOpenChange = vi.fn();
    const nodes = [createNode(1, "node-1")];
    const policies = [createPolicy(1, "每日备份")];

    const { rerender } = render(
      <TaskEditorDialog
        open
        onOpenChange={onOpenChange}
        nodes={nodes}
        policies={policies}
        onUpdate={onUpdate}
        editingTask={createTask()}
      />
    );

    expect(screen.getByText("编辑任务")).toBeInTheDocument();
    expect(screen.getByLabelText("任务名称")).toHaveValue("原始任务名");

    rerender(
      <TaskEditorDialog
        open={false}
        onOpenChange={onOpenChange}
        nodes={nodes}
        policies={policies}
        onCreate={onUpdate}
        editingTask={null}
      />
    );

    rerender(
      <TaskEditorDialog
        open
        onOpenChange={onOpenChange}
        nodes={nodes}
        policies={policies}
        onCreate={onUpdate}
        editingTask={null}
      />
    );

    expect(screen.getByText("新建任务")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "创建任务" })).toBeInTheDocument();
    expect(screen.getByLabelText("任务名称")).toHaveValue("");
    expect(screen.getByLabelText("目标节点")).toHaveValue("");
    expect(screen.getByLabelText("关联策略（可选）")).toHaveValue("");
    expect(screen.getByLabelText("Cron（可选）")).toHaveValue("");
    expect(screen.getByLabelText("Rsync 源路径")).toHaveValue("");
    expect(screen.getByText("任务创建成功后由系统分配")).toBeInTheDocument();
  });

  it("编辑 Rsync 任务时仅显示安全的恢复点状态摘要", () => {
    render(
      <TaskEditorDialog
        open
        onOpenChange={vi.fn()}
        nodes={[createNode(1, "node-1")]}
        policies={[createPolicy(1, "每日备份")]}
        onUpdate={vi.fn().mockResolvedValue(undefined)}
        editingTask={{
          ...createTask(),
          rsyncPublication: {
            mode: "versioned_full_copy",
            state: "committed",
            reasonCode: "ready",
            capabilityRevision: 8,
            taskRevision: "9007199254740993",
            seedFullCopyRequired: false,
          },
        }}
      />
    );

    expect(screen.getByText("当前保存方式")).toBeInTheDocument();
    expect(screen.getByText("每次完整保存")).toBeInTheDocument();
    expect(screen.getByText("已保存")).toBeInTheDocument();
  });

  it("编辑受管 Rclone 任务时只显示安全摘要且未改动时只提交 revision", async () => {
    const user = userEvent.setup();
    const onUpdate = vi.fn().mockResolvedValue(undefined);

    render(
      <TaskEditorDialog
        open
        onOpenChange={vi.fn()}
        nodes={[createNode(1, "node-1")]}
        policies={[createPolicy(1, "每日备份")]}
        onUpdate={onUpdate}
        editingTask={{
          ...createTask(),
          executorType: "rclone",
          rsyncTarget: undefined,
          executorSettings: { bandwidthLimit: "10M", transfers: 4 },
          rclonePublication: {
            mode: "native_object_versions",
            state: "ready",
            reasonCode: "ready",
            taskRevision: "9007199254740993",
            bindingRevision: "7",
            capabilityRevision: "8",
            consistencyClass: "provider_strong",
            hashFidelity: "provider_strong_checksum",
            estimatedReadBytes: "1024",
            apiCostClass: "low",
            storageCostClass: "moderate",
            egressCostClass: "none",
            credentialExpiresAt: "2026-07-17T10:00:00Z",
            encryptionProfile: "sse_kms_cmk",
            kmsKeyStatus: "ready",
            kmsReadKeyCount: 2,
            rollbackLocatorPresent: true,
            rollbackCapability: "preparation_only",
          },
        }}
      />
    );

    expect(screen.getByText("AWS S3 原生版本")).toBeInTheDocument();
    expect(screen.getByText("已就绪")).toBeInTheDocument();
    expect(screen.getByLabelText("执行器类型")).toBeDisabled();
    expect(screen.queryByLabelText("Rclone 远端路径（可选）")).not.toBeInTheDocument();
    expect(screen.queryByLabelText("带宽限制（可选）")).not.toBeInTheDocument();
    expect(screen.queryByLabelText("并发传输数（可选）")).not.toBeInTheDocument();
    expect(screen.getByText("云端历史版本与目标设置请在「Rclone 版本管理」中修改。")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "保存修改" }));
    expect(onUpdate).toHaveBeenCalledWith({
      expectedRevision: "9007199254740993",
    });
  });

  it("清空 Cron 会显式提交空字符串而不是省略字段", async () => {
    const user = userEvent.setup();
    const onUpdate = vi.fn().mockResolvedValue(undefined);

    render(
      <TaskEditorDialog
        open
        onOpenChange={vi.fn()}
        nodes={[createNode(1, "node-1")]}
        policies={[createPolicy(1, "每日备份")]}
        onUpdate={onUpdate}
        editingTask={createTask()}
      />
    );

    await user.clear(screen.getByLabelText("Cron（可选）"));
    await user.click(screen.getByRole("button", { name: "保存修改" }));

    expect(onUpdate).toHaveBeenCalledWith({
      expectedRevision: "9007199254740993",
      cronSpec: "",
    });
  });

  it("Restic 编辑器加载安全设置并标明删除保护未验证", () => {
    render(
      <TaskEditorDialog
        open
        onOpenChange={vi.fn()}
        nodes={[createNode(1, "node-1")]}
        policies={[createPolicy(1, "每日备份")]}
        onUpdate={vi.fn().mockResolvedValue(undefined)}
        editingTask={{
          ...createTask(),
          executorType: "restic",
          executorSettings: { excludePatterns: ["*.log", "/tmp"], repositoryVersion: 2 },
          executorSecretsConfigured: { repositoryPassword: true },
        }}
      />
    );

    expect(screen.getByLabelText("仓库格式版本")).toHaveValue("2");
    expect(screen.getByLabelText("排除规则（可选，每行一条）")).toHaveValue("*.log\n/tmp");
    expect(screen.getByText("删除保护：未验证")).toBeInTheDocument();
    expect(screen.getByText(/格式版本 2 不等于不可变/)).toBeInTheDocument();
    expect(screen.queryByText(/Append-Only/)).not.toBeInTheDocument();
    expect(screen.getByText(/已配置仓库密码/)).toBeInTheDocument();
    expect(screen.getByLabelText("仓库密码")).toHaveValue("");
  });

  it("更换仓库密码保留首尾空白而不改变密码", async () => {
    const user = userEvent.setup();
    const onUpdate = vi.fn().mockResolvedValue(undefined);
    render(
      <TaskEditorDialog
        open
        onOpenChange={vi.fn()}
        nodes={[createNode(1, "node-1")]}
        policies={[]}
        onUpdate={onUpdate}
        editingTask={{ ...createTask(), executorType: "restic" }}
      />
    );
    await user.type(screen.getByLabelText("仓库密码"), "  FAKE replacement password  ");
    await user.click(screen.getByRole("button", { name: "保存修改" }));
    expect(onUpdate).toHaveBeenCalledWith({
      expectedRevision: "9007199254740993",
      executorSecrets: { repositoryPassword: "  FAKE replacement password  " },
    });
  });

  it("409 冲突时保留草稿并提示关闭后重新打开", async () => {
    const user = userEvent.setup();
    const onUpdate = vi.fn().mockRejectedValue(new ApiError(409, "revision conflict"));
    const onOpenChange = vi.fn();

    render(
      <TaskEditorDialog
        open
        onOpenChange={onOpenChange}
        nodes={[createNode(1, "node-1")]}
        policies={[createPolicy(1, "每日备份")]}
        onUpdate={onUpdate}
        editingTask={createTask()}
      />
    );

    await user.clear(screen.getByLabelText("任务名称"));
    await user.type(screen.getByLabelText("任务名称"), "未保存的草稿名");
    await user.click(screen.getByRole("button", { name: "保存修改" }));

    expect(onOpenChange).not.toHaveBeenCalledWith(false);
    expect(screen.getByText("编辑任务")).toBeInTheDocument();
    expect(screen.getByLabelText("任务名称")).toHaveValue("未保存的草稿名");
    expect(screen.getByText("任务已被更新")).toBeInTheDocument();
    expect(screen.getByText(/关闭后重新打开编辑/)).toBeInTheDocument();
  });

  it.each([
    { executorType: "rsync" as const, policyValue: "1", sourceLabel: "Rsync 源路径（可选）" },
    { executorType: "restic" as const, policyValue: "", sourceLabel: "源路径（可选）" },
  ])("新建 $executorType 任务不按节点目录猜测目标且不提交目标（策略：$policyValue）", async ({ executorType, policyValue, sourceLabel }) => {
    const user = userEvent.setup();
    const onCreate = vi.fn().mockResolvedValue(undefined);

    render(
      <TaskEditorDialog
        open
        onOpenChange={vi.fn()}
        nodes={[createNode(1, "node-1")]}
        policies={[createPolicy(1, "每日备份")]}
        onCreate={onCreate}
        editingTask={null}
      />
    );

    await user.selectOptions(screen.getByLabelText("执行器类型"), executorType);
    expect(screen.getByText("备份目标路径:")).toBeInTheDocument();
    expect(screen.getByText("任务创建成功后由系统分配")).toBeInTheDocument();

    await user.type(screen.getByLabelText("任务名称"), "新任务");
    await user.selectOptions(screen.getByLabelText("目标节点"), "1");
    await user.selectOptions(screen.getByLabelText("关联策略（可选）"), policyValue);
    await user.type(screen.getByLabelText(sourceLabel), "/data/app");
    if (executorType === "restic") {
      await user.type(screen.getByLabelText("仓库密码"), "FAKE repo password");
    }

    expect(screen.getByText("任务创建成功后由系统分配")).toBeInTheDocument();
    expect(screen.queryByText(/\/backup\//)).not.toBeInTheDocument();
    expect(screen.queryByText(/专属目录/)).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "创建任务" }));

    expect(onCreate).toHaveBeenCalledTimes(1);
    const payload = onCreate.mock.calls[0][0];
    expect(payload).toEqual({
      name: "新任务",
      nodeId: 1,
      policyId: policyValue ? 1 : null,
      dependsOnTaskId: null,
      executorType,
      rsyncSource: "/data/app",
      cronSpec: "",
      executorConfig: executorType === "restic"
        ? JSON.stringify({ repository_password: "FAKE repo password", exclude_patterns: [] })
        : undefined,
    });
    expect(payload.rsyncTarget).toBeUndefined();
  });

  it.each(["rsync", "restic"] as const)("编辑 %s 任务保留已保存目标中的连续空格", (executorType) => {
    const savedTarget = "/backup/project  archive/end";
    render(
      <TaskEditorDialog
        open
        onOpenChange={vi.fn()}
        nodes={[createNode(1, "node-1")]}
        policies={[createPolicy(1, "每日备份")]}
        onUpdate={vi.fn().mockResolvedValue(undefined)}
        editingTask={{ ...createTask(), executorType, rsyncTarget: savedTarget }}
      />
    );

    expect(screen.getByText("备份目标路径:")).toBeInTheDocument();
    expect(screen.getByText(savedTarget, { normalizer: (text) => text })).toBeVisible();
    expect(screen.queryByText("任务创建成功后由系统分配")).not.toBeInTheDocument();
    expect(screen.queryByText("此任务未记录目标路径")).not.toBeInTheDocument();
  });

  it.each([
    { executorType: "rsync" as const, rsyncTarget: undefined },
    { executorType: "rsync" as const, rsyncTarget: "   " },
    { executorType: "restic" as const, rsyncTarget: undefined },
    { executorType: "restic" as const, rsyncTarget: "" },
  ])("编辑 $executorType 任务缺少已保存目标时说明未记录且不猜测路径（$rsyncTarget）", async ({ executorType, rsyncTarget }) => {
    const user = userEvent.setup();
    const onUpdate = vi.fn().mockResolvedValue(undefined);
    render(
      <TaskEditorDialog
        open
        onOpenChange={vi.fn()}
        nodes={[createNode(1, "node-1")]}
        policies={[createPolicy(1, "每日备份")]}
        onUpdate={onUpdate}
        editingTask={{ ...createTask(), executorType, rsyncTarget }}
      />
    );

    expect(screen.getByText("备份目标路径:")).toBeInTheDocument();
    expect(screen.getByText("此任务未记录目标路径")).toBeInTheDocument();
    expect(screen.queryByText(/\/backup\//)).not.toBeInTheDocument();
    expect(screen.queryByText("任务创建成功后由系统分配")).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "保存修改" }));
    expect(onUpdate).toHaveBeenCalledWith({ expectedRevision: "9007199254740993" });
    expect(onUpdate.mock.calls[0][0]).not.toHaveProperty("rsyncTarget");
  });

  it("切换到 Rclone 修改远端后切回 Rsync 仍显示已保存目标且不提交目标", async () => {
    const user = userEvent.setup();
    const onUpdate = vi.fn().mockResolvedValue(undefined);
    render(
      <TaskEditorDialog
        open
        onOpenChange={vi.fn()}
        nodes={[createNode(1, "node-1")]}
        policies={[createPolicy(1, "每日备份")]}
        onUpdate={onUpdate}
        editingTask={createTask()}
      />
    );

    await user.selectOptions(screen.getByLabelText("执行器类型"), "rclone");
    const remote = screen.getByLabelText("Rclone 远端路径（可选）");
    expect(remote).toHaveValue("/old/target");
    await user.clear(remote);
    await user.type(remote, "s3:draft-bucket/changed");
    await user.selectOptions(screen.getByLabelText("执行器类型"), "rsync");

    expect(screen.getByText("/old/target")).toBeInTheDocument();
    expect(screen.queryByText("s3:draft-bucket/changed")).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "保存修改" }));
    expect(onUpdate).toHaveBeenCalledWith({ expectedRevision: "9007199254740993" });
    expect(onUpdate.mock.calls[0][0]).not.toHaveProperty("rsyncTarget");
    expect(onUpdate.mock.calls[0][0]).not.toHaveProperty("executorType");
  });

  it("策略选择器在新建时排除模板策略，在编辑时仅保留已绑定的模板策略", () => {
    const templatePolicy = { ...createPolicy(9, "模板策略"), isTemplate: true };
    const normalPolicy = createPolicy(1, "普通策略");

    const { rerender } = render(
      <TaskEditorDialog
        open
        onOpenChange={vi.fn()}
        nodes={[createNode(1, "node-1")]}
        policies={[normalPolicy, templatePolicy]}
        onCreate={vi.fn()}
        editingTask={null}
      />
    );
    const select = screen.getByLabelText("关联策略（可选）");
    expect(select).toContainHTML("普通策略");
    expect(select).not.toContainHTML("模板策略");

    rerender(
      <TaskEditorDialog
        open
        onOpenChange={vi.fn()}
        nodes={[createNode(1, "node-1")]}
        policies={[normalPolicy, templatePolicy]}
        onUpdate={vi.fn()}
        editingTask={{ ...createTask(), policyId: 9 }}
      />
    );
    expect(screen.getByLabelText("关联策略（可选）")).toContainHTML("模板策略");
  });

  it("Rsync 源路径在无策略或策略无源路径时必填并校验，绑定有源路径策略时为可选且提交空 cronSpec", async () => {
    const user = userEvent.setup();
    const onCreate = vi.fn().mockResolvedValue(undefined);
    const policyWithoutSource = { ...createPolicy(2, "无源路径策略"), sourcePath: "  " };
    const policyWithSource = createPolicy(1, "有源路径策略");

    render(
      <TaskEditorDialog
        open
        onOpenChange={vi.fn()}
        nodes={[createNode(1, "node-1")]}
        policies={[policyWithSource, policyWithoutSource]}
        onCreate={onCreate}
        editingTask={null}
      />
    );

    await user.type(screen.getByLabelText("任务名称"), "手动任务");
    await user.selectOptions(screen.getByLabelText("目标节点"), "1");
    expect(screen.getByLabelText("Rsync 源路径")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "创建任务" }));
    expect(screen.getByText("保存失败：请输入 Rsync 源路径。")).toBeInTheDocument();
    expect(onCreate).not.toHaveBeenCalled();

    await user.selectOptions(screen.getByLabelText("关联策略（可选）"), "2");
    expect(screen.getByLabelText("Rsync 源路径")).toBeInTheDocument();

    await user.selectOptions(screen.getByLabelText("关联策略（可选）"), "1");
    expect(screen.getByLabelText("Rsync 源路径（可选）")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "创建任务" }));
    expect(onCreate).toHaveBeenCalledWith(expect.objectContaining({
      policyId: 1,
      cronSpec: "",
    }));
  });

  describe("数据库策略的任务", () => {
    const databaseOnlyPolicy: PolicyRecord = {
      ...createPolicy(1, "仅数据库策略"),
      sourcePath: "",
      appProfile: "mysql",
      backupScope: "database_only",
    };
    const generatedTask: TaskRecord = { ...createTask(), source: "policy", rsyncSource: "" };

    function renderEdit(policies: PolicyRecord[], editingTask: TaskRecord) {
      const onUpdate = vi.fn().mockResolvedValue(undefined);
      render(
        <TaskEditorDialog
          open
          onOpenChange={vi.fn()}
          nodes={[createNode(1, "node-1"), createNode(2, "node-2")]}
          policies={policies}
          onUpdate={onUpdate}
          editingTask={editingTask}
        />
      );
      return onUpdate;
    }

    it.each([
      ["策略已加载", [databaseOnlyPolicy]],
      ["策略不可用", []],
    ])("%s时，仅数据库策略生成的任务可以改名而无需源路径", async (_label, policies) => {
      const user = userEvent.setup();
      const onUpdate = renderEdit(policies, generatedTask);

      expect(screen.queryByLabelText("Rsync 源路径")).not.toBeInTheDocument();
      expect(screen.getByText("仅备份数据库，无需源路径")).toBeInTheDocument();
      expect(screen.getByLabelText("目标节点")).toBeDisabled();
      expect(screen.getByLabelText("关联策略（可选）")).toBeDisabled();
      expect(screen.getByLabelText("执行器类型")).toBeDisabled();

      await user.clear(screen.getByLabelText("任务名称"));
      await user.type(screen.getByLabelText("任务名称"), "新名称");
      await user.click(screen.getByRole("button", { name: "保存修改" }));

      expect(onUpdate).toHaveBeenCalledWith({ expectedRevision: "9007199254740993", name: "新名称" });
    });

    it("手动关联到仅数据库策略的任务仍须填写源路径", async () => {
      const user = userEvent.setup();
      const onUpdate = renderEdit([databaseOnlyPolicy], { ...generatedTask, source: "manual" });

      expect(screen.getByLabelText("Rsync 源路径")).toBeEnabled();
      await user.click(screen.getByRole("button", { name: "保存修改" }));

      expect(onUpdate).not.toHaveBeenCalled();
      expect(screen.getByText("保存失败：请输入 Rsync 源路径。")).toBeInTheDocument();
    });

    it("不能把其他任务手动关联到仅数据库策略", () => {
      renderEdit([databaseOnlyPolicy, createPolicy(2, "文件策略")], { ...createTask(), policyId: 2 });

      expect(screen.getByRole("option", { name: "仅数据库策略（仅限策略生成的任务）" })).toBeDisabled();
      expect(screen.getByRole("option", { name: "文件策略" })).toBeEnabled();
    });

    it("数据库和目录任务的源路径只读，换绑时提示不再导出数据库", async () => {
      const user = userEvent.setup();
      const policy: PolicyRecord = {
        ...createPolicy(1, "数据库和目录"),
        sourcePath: "/old/source",
        appProfile: "mysql",
        backupScope: "database_and_files",
      };
      const onUpdate = renderEdit([policy, createPolicy(2, "文件策略")], { ...createTask(), source: "policy" });

      expect(screen.queryByLabelText("Rsync 源路径")).not.toBeInTheDocument();
      expect(screen.getByText("/old/source")).toBeInTheDocument();
      expect(screen.queryByText("更换或取消策略后，此任务不再自动导出数据库。")).not.toBeInTheDocument();

      await user.selectOptions(screen.getByLabelText("关联策略（可选）"), "2");
      expect(screen.getByText("更换或取消策略后，此任务不再自动导出数据库。")).toBeInTheDocument();
      await user.type(screen.getByLabelText("Rsync 源路径"), "/typed");

      await user.selectOptions(screen.getByLabelText("关联策略（可选）"), "1");
      await user.click(screen.getByRole("button", { name: "保存修改" }));
      expect(onUpdate).toHaveBeenCalledWith({ expectedRevision: "9007199254740993" });
    });
  });

  it("409 冲突时原地重新加载最新配置执行 3-way merge 并更新 expectedRevision", async () => {
    const user = userEvent.setup();
    const onUpdate = vi.fn().mockRejectedValueOnce(new ApiError(409, "conflict")).mockResolvedValueOnce(undefined);
    const onReloadTask = vi.fn().mockResolvedValue({
      ...createTask(),
      name: "最新服务端名称",
      cronSpec: "0 3 * * *",
      revision: "9007199254740999",
    });

    render(
      <TaskEditorDialog
        open
        onOpenChange={vi.fn()}
        nodes={[createNode(1, "node-1")]}
        policies={[createPolicy(1, "每日备份")]}
        onUpdate={onUpdate}
        onReloadTask={onReloadTask}
        editingTask={{ ...createTask(), cronSpec: "0 2 * * *" }}
      />
    );

    await user.clear(screen.getByLabelText("任务名称"));
    await user.type(screen.getByLabelText("任务名称"), "冲突草稿");
    await user.click(screen.getByRole("button", { name: "保存修改" }));

    expect(toast.error).not.toHaveBeenCalled();
    expect(screen.getByText("任务已被更新")).toBeInTheDocument();
    const reloadBtn = screen.getByRole("button", { name: "重新加载最新配置" });
    await user.click(reloadBtn);

    expect(onReloadTask).toHaveBeenCalledWith(101);
    expect(screen.getByLabelText("任务名称")).toHaveValue("冲突草稿");
    expect(screen.getByLabelText("Cron（可选）")).toHaveValue("0 3 * * *");
    expect(screen.queryByText("任务已被更新")).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "保存修改" }));
    expect(onUpdate).toHaveBeenLastCalledWith({
      expectedRevision: "9007199254740999",
      name: "冲突草稿",
    });
  });

  it("关闭任务 A 并切换到任务 B 时丢弃任务 A 晚到的 reload 响应", async () => {
    const user = userEvent.setup();
    let resolveTaskAReload!: (value: TaskRecord | null) => void;
    const onReloadTask = vi.fn().mockImplementationOnce(
      () => new Promise<TaskRecord | null>((resolve) => { resolveTaskAReload = resolve; }),
    );
    const onUpdate = vi.fn().mockRejectedValueOnce(new ApiError(409, "conflict")).mockResolvedValueOnce(undefined);

    const taskA: TaskRecord = { ...createTask(), id: 101, name: "任务 A", revision: "1001" };
    const taskB: TaskRecord = { ...createTask(), id: 202, name: "任务 B", revision: "2002" };

    const { rerender } = render(
      <TaskEditorDialog
        open
        onOpenChange={vi.fn()}
        nodes={[createNode(1, "node-1")]}
        policies={[createPolicy(1, "每日备份")]}
        onUpdate={onUpdate}
        onReloadTask={onReloadTask}
        editingTask={taskA}
      />
    );

    await user.clear(screen.getByLabelText("任务名称"));
    await user.type(screen.getByLabelText("任务名称"), "任务 A 草稿");
    await user.click(screen.getByRole("button", { name: "保存修改" }));
    await user.click(screen.getByRole("button", { name: "重新加载最新配置" }));
    expect(onReloadTask).toHaveBeenCalledWith(101);

    rerender(
      <TaskEditorDialog
        open={false}
        onOpenChange={vi.fn()}
        nodes={[createNode(1, "node-1")]}
        policies={[createPolicy(1, "每日备份")]}
        onUpdate={onUpdate}
        onReloadTask={onReloadTask}
        editingTask={null}
      />
    );
    rerender(
      <TaskEditorDialog
        open
        onOpenChange={vi.fn()}
        nodes={[createNode(1, "node-1")]}
        policies={[createPolicy(1, "每日备份")]}
        onUpdate={onUpdate}
        onReloadTask={onReloadTask}
        editingTask={taskB}
      />
    );

    resolveTaskAReload({ ...taskA, name: "任务 A 最新", revision: "1999" });
    await Promise.resolve();

    expect(screen.getByLabelText("任务名称")).toHaveValue("任务 B");
    await user.clear(screen.getByLabelText("任务名称"));
    await user.type(screen.getByLabelText("任务名称"), "任务 B 新名称");
    await user.click(screen.getByRole("button", { name: "保存修改" }));
    expect(onUpdate).toHaveBeenLastCalledWith({
      expectedRevision: "2002",
      name: "任务 B 新名称",
    });
  });

  it("409 冲突时处理 dependsOnTaskId 与 cronSpec 耦合冲突并提示核对后提交", async () => {
    const user = userEvent.setup();
    const onUpdate = vi.fn().mockRejectedValueOnce(new ApiError(409, "conflict")).mockResolvedValueOnce(undefined);
    const onReloadTask = vi.fn().mockResolvedValue({
      ...createTask(),
      cronSpec: "0 3 * * *",
      dependsOnTaskId: null,
      revision: "9007199254741005",
    });
    const upstreamTask: TaskRecord = { ...createTask(), id: 202, name: "前置依赖任务" };

    render(
      <TaskEditorDialog
        open
        onOpenChange={vi.fn()}
        nodes={[createNode(1, "node-1")]}
        policies={[createPolicy(1, "每日备份")]}
        tasks={[createTask(), upstreamTask]}
        onUpdate={onUpdate}
        onReloadTask={onReloadTask}
        editingTask={{ ...createTask(), cronSpec: "0 2 * * *", dependsOnTaskId: null }}
      />
    );

    await user.selectOptions(screen.getByLabelText("前置任务（可选）"), "202");
    await user.click(screen.getByRole("button", { name: "保存修改" }));

    expect(screen.getByText("任务已被更新")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "重新加载最新配置" }));

    expect(screen.getByText("调度配置存在并发冲突")).toBeInTheDocument();
    expect(screen.getByLabelText("前置任务（可选）")).toHaveValue("202");
    expect(screen.getByLabelText("Cron（可选）")).toHaveValue("");

    await user.click(screen.getByRole("button", { name: "保存修改" }));
    expect(onUpdate).toHaveBeenLastCalledWith({
      expectedRevision: "9007199254741005",
      dependsOnTaskId: 202,
      cronSpec: "",
    });
  });

  it("503 配置已保存但调度同步不可用时刷新状态、合并未改字段并支持新 revision 重试", async () => {
    const user = userEvent.setup();
    const onUpdate = vi.fn()
      .mockRejectedValueOnce(
        new ApiError(503, "任务配置已保存，但定时调度暂不可用；服务恢复后将自动对账恢复，无需重复编辑"),
      )
      .mockResolvedValueOnce(undefined);
    const onReloadTask = vi.fn().mockResolvedValue({
      ...createTask(),
      name: "已保存的新名称",
      cronSpec: "0 3 * * *",
      revision: "9007199254741000",
    });

    render(
      <TaskEditorDialog
        open
        onOpenChange={vi.fn()}
        nodes={[createNode(1, "node-1")]}
        policies={[createPolicy(1, "每日备份")]}
        onUpdate={onUpdate}
        onReloadTask={onReloadTask}
        editingTask={{ ...createTask(), cronSpec: "0 2 * * *" }}
      />
    );

    await user.clear(screen.getByLabelText("任务名称"));
    await user.type(screen.getByLabelText("任务名称"), "已保存的新名称");
    await user.click(screen.getByRole("button", { name: "保存修改" }));

    expect(onReloadTask).toHaveBeenCalledWith(101);
    expect(screen.getByText("配置已保存，调度同步暂不可用")).toBeInTheDocument();
    expect(screen.getByLabelText("Cron（可选）")).toHaveValue("0 3 * * *");

    await user.clear(screen.getByLabelText("任务名称"));
    await user.type(screen.getByLabelText("任务名称"), "二次修改名称");
    await user.click(screen.getByRole("button", { name: "保存修改" }));
    expect(onUpdate).toHaveBeenLastCalledWith({
      expectedRevision: "9007199254741000",
      name: "二次修改名称",
    });
  });

  it("可视化 Cron 构建器存在无效值时阻止提交，选择预设后恢复可提交", async () => {
    const user = userEvent.setup();
    const onCreate = vi.fn().mockResolvedValue(undefined);

    render(
      <TaskEditorDialog
        open
        onOpenChange={vi.fn()}
        nodes={[createNode(1, "node-1")]}
        policies={[createPolicy(1, "每日备份")]}
        onCreate={onCreate}
        editingTask={null}
      />
    );

    await user.type(screen.getByLabelText("任务名称"), "无效 Cron 任务");
    await user.selectOptions(screen.getByLabelText("目标节点"), "1");
    await user.type(screen.getByLabelText("Rsync 源路径"), "/data/src");
    await user.click(screen.getByRole("button", { name: "可视化配置" }));
    await user.selectOptions(screen.getByLabelText("执行频率"), "minutes");

    const minuteInput = screen.getByLabelText("分钟间隔");
    await user.clear(minuteInput);
    await user.type(minuteInput, "60");
    expect(screen.getAllByRole("alert")).toHaveLength(1);

    await user.click(screen.getByRole("button", { name: "创建任务" }));
    expect(onCreate).not.toHaveBeenCalled();
    expect(screen.getAllByRole("alert")).toHaveLength(1);
    expect(screen.getByText("当前可视化配置参数无效，请修正后再保存。")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "每天 02:00 (UTC)" }));
    await user.click(screen.getByRole("button", { name: "创建任务" }));
    expect(onCreate).toHaveBeenCalledWith(expect.objectContaining({
      name: "无效 Cron 任务",
      cronSpec: "0 2 * * *",
    }));
  });

  it("收起无效 Cron 可视化构建器后仍阻止提交且保持单一 alert，直到手动输入恢复有效", async () => {
    const user = userEvent.setup();
    const onCreate = vi.fn().mockResolvedValue(undefined);

    render(
      <TaskEditorDialog
        open
        onOpenChange={vi.fn()}
        nodes={[createNode(1, "node-1")]}
        policies={[createPolicy(1, "每日备份")]}
        onCreate={onCreate}
        editingTask={null}
      />
    );

    await user.type(screen.getByLabelText("任务名称"), "收起后拦截");
    await user.selectOptions(screen.getByLabelText("目标节点"), "1");
    await user.type(screen.getByLabelText("Rsync 源路径"), "/data/src");
    await user.click(screen.getByRole("button", { name: "可视化配置" }));
    await user.selectOptions(screen.getByLabelText("执行频率"), "minutes");

    const minuteInput = screen.getByLabelText("分钟间隔");
    await user.clear(minuteInput);
    await user.type(minuteInput, "60");
    await user.click(screen.getByRole("button", { name: "收起配置" }));

    expect(screen.getAllByRole("alert")).toHaveLength(1);
    expect(screen.getByText("当前可视化配置参数无效，请修正后再保存。")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "创建任务" }));
    expect(onCreate).not.toHaveBeenCalled();
    expect(screen.getAllByRole("alert")).toHaveLength(1);

    await user.clear(screen.getByLabelText("Cron（可选）"));
    await user.click(screen.getByRole("button", { name: "创建任务" }));
    expect(onCreate).toHaveBeenCalledWith(expect.objectContaining({
      name: "收起后拦截",
      cronSpec: "",
    }));
  });

  it("在 reload 期间禁用表单输入与提交按钮并保持无效构建器 alert 与预估抑制", async () => {
    const user = userEvent.setup();
    let resolveReload!: (value: TaskRecord | null) => void;
    const onReloadTask = vi.fn().mockImplementationOnce(
      () => new Promise<TaskRecord | null>((resolve) => { resolveReload = resolve; }),
    );
    const onUpdate = vi.fn().mockRejectedValueOnce(new ApiError(409, "conflict")).mockResolvedValueOnce(undefined);

    render(
      <TaskEditorDialog
        open
        onOpenChange={vi.fn()}
        nodes={[createNode(1, "node-1")]}
        policies={[createPolicy(1, "每日备份")]}
        onUpdate={onUpdate}
        onReloadTask={onReloadTask}
        editingTask={{ ...createTask(), cronSpec: "*/15 * * * *" }}
      />
    );

    await user.clear(screen.getByLabelText("任务名称"));
    await user.type(screen.getByLabelText("任务名称"), "竞态测试草稿");
    await user.click(screen.getByRole("button", { name: "保存修改" }));

    await user.click(screen.getByRole("button", { name: "可视化配置" }));
    const minuteInput = screen.getByLabelText("分钟间隔");
    await user.clear(minuteInput);
    await user.type(minuteInput, "60");
    expect(screen.getAllByRole("alert")).toHaveLength(2);
    expect(screen.getAllByText("当前可视化配置参数无效，请修正后再保存。")).toHaveLength(1);
    expect(screen.queryByText(/浏览器时钟预估/)).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "重新加载最新配置" }));

    expect(screen.getByLabelText("任务名称")).toBeDisabled();
    expect(screen.getByLabelText("目标节点")).toBeDisabled();
    expect(screen.getByLabelText("Cron（可选）")).toBeDisabled();
    expect(screen.getByLabelText("分钟间隔")).toBeDisabled();
    expect(screen.getByRole("button", { name: "保存中..." })).toBeDisabled();
    expect(screen.getAllByRole("alert")).toHaveLength(2);
    expect(screen.getAllByText("当前可视化配置参数无效，请修正后再保存。")).toHaveLength(1);
    expect(screen.queryByText(/浏览器时钟预估/)).not.toBeInTheDocument();

    resolveReload({ ...createTask(), name: "服务端最新", cronSpec: "0 4 * * *", revision: "9007199254741111" });
    await user.click(await screen.findByRole("button", { name: "保存修改" }));
    expect(onUpdate).toHaveBeenCalledTimes(1);

    await user.clear(minuteInput);
    await user.type(minuteInput, "15");
    await user.click(screen.getByRole("button", { name: "保存修改" }));
    expect(onUpdate).toHaveBeenCalledTimes(2);
    expect(onUpdate).toHaveBeenLastCalledWith({
      cronSpec: "*/15 * * * *",
      expectedRevision: "9007199254741111",
      name: "竞态测试草稿",
    });
  });

  it("在空白 Cron 打开每日构建器清空时间后切换前置依赖再清除时可恢复默认时间并正常保存", async () => {
    const user = userEvent.setup();
    const onCreate = vi.fn().mockResolvedValue(undefined);
    const upstreamTask = { ...createTask(), id: 202, name: "前置任务" };

    render(
      <TaskEditorDialog
        open
        onOpenChange={vi.fn()}
        nodes={[createNode(1, "node-1")]}
        policies={[createPolicy(1, "每日备份")]}
        tasks={[upstreamTask]}
        onCreate={onCreate}
      />
    );

    await user.type(screen.getByLabelText("任务名称"), "依赖切换测试");
    await user.selectOptions(screen.getByLabelText("目标节点"), "1");
    await user.type(screen.getByLabelText("Rsync 源路径"), "/data/src");
    await user.click(screen.getByRole("button", { name: "可视化配置" }));
    const timeInput = screen.getByLabelText("执行时间");
    expect(timeInput).toHaveValue("02:00");

    await user.clear(timeInput);
    expect(screen.getAllByRole("alert")).toHaveLength(1);

    const dependsSelect = screen.getByLabelText("前置任务（可选）");
    await user.selectOptions(dependsSelect, "202");
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();

    await user.selectOptions(dependsSelect, "");
    expect(screen.getByLabelText("执行时间")).toHaveValue("02:00");
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "创建任务" }));
    expect(onCreate).toHaveBeenCalledWith(expect.objectContaining({
      name: "依赖切换测试",
      dependsOnTaskId: null,
      cronSpec: "",
    }));
  });
  it("shows the confirmed save and clears the password while its single reload is pending", async () => {
    const user = userEvent.setup();
    const initial = { ...createTask(), executorType: "restic" as const };
    let finish!: (task: TaskRecord | null) => void;
    const onReloadTask = vi.fn(() => new Promise<TaskRecord | null>((resolve) => { finish = resolve; }));
    const onUpdate = vi.fn().mockRejectedValue(new ApiError(503, "任务配置已保存，但定时调度暂不可用；服务恢复后将自动对账恢复，无需重复编辑"));
    render(<TaskEditorDialog open onOpenChange={vi.fn()} nodes={[createNode(1, "node-1")]} policies={[]} editingTask={initial} onUpdate={onUpdate} onReloadTask={onReloadTask} />);
    await user.type(screen.getByLabelText("仓库密码"), "saved secret");
    await user.click(screen.getByRole("button", { name: "保存修改" }));
    expect(screen.getByText("配置已保存，调度同步暂不可用")).toBeInTheDocument();
    expect(screen.getByLabelText("仓库密码")).toHaveValue("");
    expect(onReloadTask).toHaveBeenCalledTimes(1);
    await act(async () => finish(null));
    expect(screen.getByRole("button", { name: "重新加载最新配置" })).toBeEnabled();
  });
  it("已保存的 503 重新加载失败时禁止旧 revision 重试，恢复后采用最新值且不重放密码", async () => {
    const user = userEvent.setup();
    const initial = { ...createTask(), executorType: "restic" as const };
    const onUpdate = vi.fn().mockRejectedValueOnce(new ApiError(503, "任务配置已保存，但定时调度暂不可用；服务恢复后将自动对账恢复，无需重复编辑")).mockResolvedValue(undefined);
    const onReloadTask = vi.fn().mockResolvedValueOnce(null).mockResolvedValueOnce({
      ...initial, name: "其他用户的最新名称", rsyncSource: "/remote", revision: "latest", executorSecretsConfigured: { repositoryPassword: true },
    });
    render(<TaskEditorDialog open onOpenChange={vi.fn()} nodes={[createNode(1, "node-1")]} policies={[]} editingTask={initial} onUpdate={onUpdate} onReloadTask={onReloadTask} />);
    await user.clear(screen.getByLabelText("任务名称"));
    await user.type(screen.getByLabelText("任务名称"), "提交的名称");
    await user.type(screen.getByLabelText("仓库密码"), "saved secret");
    await user.click(screen.getByRole("button", { name: "保存修改" }));
    expect(screen.getByLabelText("仓库密码")).toHaveValue("");
    expect(screen.getByRole("button", { name: "保存修改" })).toBeDisabled();
    expect(onUpdate).toHaveBeenCalledTimes(1);
    await user.clear(screen.getByPlaceholderText("/data/source"));
    await user.type(screen.getByPlaceholderText("/data/source"), "/local-after-submit");
    await user.click(screen.getByRole("button", { name: "重新加载最新配置" }));
    expect(screen.getByLabelText("任务名称")).toHaveValue("其他用户的最新名称");
    await user.click(screen.getByRole("button", { name: "保存修改" }));
    expect(onUpdate).toHaveBeenLastCalledWith({ expectedRevision: "latest", rsyncSource: "/local-after-submit" });
  });

  it("409 重载失败保留草稿并禁止使用过期 revision", async () => {
    const user = userEvent.setup();
    const onUpdate = vi.fn().mockRejectedValue(new ApiError(409, "conflict"));
    const onReloadTask = vi.fn().mockRejectedValue(new Error("offline"));
    render(<TaskEditorDialog open onOpenChange={vi.fn()} nodes={[createNode(1, "node-1")]} policies={[]} editingTask={createTask()} onUpdate={onUpdate} onReloadTask={onReloadTask} />);
    await user.clear(screen.getByLabelText("任务名称"));
    await user.type(screen.getByLabelText("任务名称"), "未保存草稿");
    await user.click(screen.getByRole("button", { name: "保存修改" }));
    await user.click(screen.getByRole("button", { name: "重新加载最新配置" }));
    expect(screen.getByLabelText("任务名称")).toHaveValue("未保存草稿");
    expect(screen.getByRole("button", { name: "保存修改" })).toBeDisabled();
    expect(onUpdate).toHaveBeenCalledTimes(1);
  });

  it.each([409, 503])("%s 重新加载发现任务已归档时关闭编辑并禁止再写入", async (status) => {
    const user = userEvent.setup();
    const initial = createTask();
    const message = status === 409 ? "conflict" : "任务配置已保存，但定时调度暂不可用；服务恢复后将自动对账恢复，无需重复编辑";
    const onUpdate = vi.fn().mockRejectedValue(new ApiError(status, message));
    const onOpenChange = vi.fn();
    const onReloadTask = vi.fn().mockResolvedValue({ ...initial, archived: true, revision: "archived" });
    render(<TaskEditorDialog open onOpenChange={onOpenChange} nodes={[createNode(1, "node-1")]} policies={[]} editingTask={initial} onUpdate={onUpdate} onReloadTask={onReloadTask} />);
    await user.click(screen.getByRole("button", { name: "保存修改" }));
    if (status === 409) await user.click(screen.getByRole("button", { name: "重新加载最新配置" }));
    expect(onOpenChange).toHaveBeenCalledWith(false);
    await waitFor(() => expect(screen.getByRole("button", { name: "保存修改" })).toBeDisabled());
    expect(screen.getByLabelText("任务名称")).toBeDisabled();
    expect(onUpdate).toHaveBeenCalledTimes(1);
  });

  it("创建请求期间阻止重叠提交和关闭", async () => {
    const user = userEvent.setup();
    let finish!: () => void;
    const onCreate = vi.fn(() => new Promise<void>((resolve) => { finish = resolve; }));
    const onOpenChange = vi.fn();
    render(<TaskEditorDialog open onOpenChange={onOpenChange} nodes={[createNode(1, "node-1")]} policies={[]} onCreate={onCreate} />);
    await user.type(screen.getByLabelText("任务名称"), "任务");
    await user.selectOptions(screen.getByLabelText("目标节点"), "1");
    await user.type(screen.getByLabelText("Rsync 源路径"), "/data");
    const form = screen.getByRole("button", { name: "创建任务" }).closest("form")!;
    act(() => { fireEvent.submit(form); fireEvent.submit(form); });
    expect(onCreate).toHaveBeenCalledTimes(1);
    await user.keyboard("{Escape}");
    expect(onOpenChange).not.toHaveBeenCalledWith(false);
    await act(async () => finish());
  });

});
