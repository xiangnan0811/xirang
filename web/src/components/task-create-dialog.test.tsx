import "@testing-library/jest-dom/vitest";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
import { TaskEditorDialog } from "@/components/task-create-dialog";
import { toast } from "@/components/ui/toast-sonner";
import i18n from "@/i18n";
import type { NodeRecord, PolicyRecord, TaskRecord } from "@/types/domain";
import { apiClient } from "@/lib/api/client";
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

type User = ReturnType<typeof userEvent.setup>;
const openAdvanced = (user: User) => user.click(screen.getByRole("button", { name: /^高级设置/ }));
const choose = (user: User, name: string) => user.click(screen.getByRole("radio", { name }));
const cronExpression = () => screen.getByLabelText("Cron 表达式");
const setCustomCron = async (user: User, value: string) => {
  await user.selectOptions(screen.getByLabelText("执行频率"), "custom");
  await user.clear(cronExpression());
  if (value) await user.type(cronExpression(), value);
};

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
    expect(screen.getByLabelText("数据在哪台节点上")).toHaveValue("1");
    expect(screen.getByRole("radio", { name: "定时" })).toBeChecked();
    expect(screen.getByLabelText("执行时间")).toHaveValue("00:00");
    await openAdvanced(user);
    expect(screen.getByLabelText("关联策略")).toHaveValue("1");
    expect(screen.getByLabelText("要备份的目录")).toHaveValue("/old/source");
    expect(screen.getByText("/old/target")).toBeInTheDocument();

    await user.clear(screen.getByLabelText("任务名称"));
    await user.type(screen.getByLabelText("任务名称"), "  重命名任务  ");
    await user.selectOptions(screen.getByLabelText("数据在哪台节点上"), "2");
    await user.selectOptions(screen.getByLabelText("关联策略"), "2");
    await setCustomCron(user, "  0 */4 * * *  ");
    await user.clear(screen.getByLabelText("要备份的目录"));
    await user.type(screen.getByLabelText("要备份的目录"), "  /new/source  ");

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

  it("关闭后以新建模式重新打开时会重置为默认草稿", async () => {
    const user = userEvent.setup();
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
    expect(screen.getByLabelText("数据在哪台节点上")).toHaveValue("");
    expect(screen.getByRole("radio", { name: "手动" })).toBeChecked();
    expect(screen.getByRole("radio", { name: "文件或目录" })).toBeChecked();
    expect(screen.getByLabelText("要备份的目录")).toHaveValue("");
    expect(screen.getByText("创建后自动分配")).toBeInTheDocument();
    await openAdvanced(user);
    expect(screen.getByLabelText("关联策略")).toHaveValue("");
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
    expect(screen.getByText("每次成功保存一个版本。实际保留期限按仓库保留策略决定（未配置策略时不自动清理）。")).toBeInTheDocument();
    await openAdvanced(user);
    expect(screen.getByLabelText("更改备份方式")).toBeDisabled();
    expect(screen.queryByLabelText("云端位置")).not.toBeInTheDocument();
    expect(screen.queryByLabelText("带宽限制")).not.toBeInTheDocument();
    expect(screen.queryByLabelText("并发传输数")).not.toBeInTheDocument();
    expect(screen.getByText("云端历史版本与目标设置请在「Rclone 版本管理」中修改。")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "保存修改" }));
    expect(onUpdate).toHaveBeenCalledWith({
      expectedRevision: "9007199254740993",
    });
  });

  it("改为手动会显式提交空字符串而不是省略字段", async () => {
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

    await choose(user, "手动");
    await user.click(screen.getByRole("button", { name: "保存修改" }));

    expect(onUpdate).toHaveBeenCalledWith({
      expectedRevision: "9007199254740993",
      cronSpec: "",
    });
  });

  it("Restic 编辑器加载安全设置并标明删除保护未验证", async () => {
    const user = userEvent.setup();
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

    // The closed section says how many of its settings are in use: policy, exclude rules and format.
    expect(screen.getByRole("button", { name: "高级设置 已设置 3 项" })).toHaveAttribute("aria-expanded", "false");
    await openAdvanced(user);
    expect(screen.getByLabelText("仓库格式版本")).toHaveValue("2");
    expect(screen.getByLabelText("排除规则（每行一条）")).toHaveValue("*.log\n/tmp");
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
    { executorType: "rsync" as const, policyValue: "1", sourceLabel: "要备份的目录（可选）" },
    { executorType: "restic" as const, policyValue: "", sourceLabel: "要备份的目录" },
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

    await choose(user, executorType === "restic" ? "加密保存多个版本" : "只留最新一份");
    expect(screen.getByText("备份目标路径:")).toBeInTheDocument();
    expect(screen.getByText("创建后自动分配")).toBeInTheDocument();

    await user.type(screen.getByLabelText("任务名称"), "新任务");
    await user.selectOptions(screen.getByLabelText("数据在哪台节点上"), "1");
    await openAdvanced(user);
    await user.selectOptions(screen.getByLabelText("关联策略"), policyValue);
    await user.type(screen.getByLabelText(sourceLabel), "/data/app");
    if (executorType === "restic") {
      await user.type(screen.getByLabelText("仓库密码"), "FAKE repo password");
    }

    expect(screen.getByText("创建后自动分配")).toBeInTheDocument();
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
    expect(screen.queryByText("创建后自动分配")).not.toBeInTheDocument();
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
    expect(screen.queryByText("创建后自动分配")).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "保存修改" }));
    expect(onUpdate).toHaveBeenCalledWith({ expectedRevision: "9007199254740993" });
    expect(onUpdate.mock.calls[0][0]).not.toHaveProperty("rsyncTarget");
  });

  it("切换到 Rclone 填写云端位置后切回 Rsync 仍显示已保存目标且不提交目标", async () => {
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

    await openAdvanced(user);
    await user.selectOptions(screen.getByLabelText("更改备份方式"), "rclone");
    // The saved Rsync directory is not a cloud location, so it is never offered as one.
    expect(screen.getByLabelText("云端位置")).toHaveValue("");
    await user.click(screen.getByRole("button", { name: "保存修改" }));
    expect(onUpdate).not.toHaveBeenCalled();
    expect(screen.getByLabelText("云端位置")).toHaveFocus();
    await user.type(screen.getByLabelText("云端位置"), "s3:draft-bucket/changed");
    await user.selectOptions(screen.getByLabelText("更改备份方式"), "rsync");

    expect(screen.getByText("/old/target")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "保存修改" }));
    expect(onUpdate).toHaveBeenLastCalledWith({ expectedRevision: "9007199254740993" });

    await user.selectOptions(screen.getByLabelText("更改备份方式"), "rclone");
    expect(screen.getByLabelText("云端位置")).toHaveValue("s3:draft-bucket/changed");
    await user.click(screen.getByRole("button", { name: "保存修改" }));
    expect(onUpdate).toHaveBeenLastCalledWith({
      expectedRevision: "9007199254740993",
      executorType: "rclone",
      rsyncTarget: "s3:draft-bucket/changed",
    });
  });

  it("策略选择器在新建时排除模板策略，在编辑时仅保留已绑定的模板策略", async () => {
    const user = userEvent.setup();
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
    await openAdvanced(user);
    const select = screen.getByLabelText("关联策略");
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
    expect(screen.getByLabelText("关联策略")).toContainHTML("模板策略");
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
    await user.selectOptions(screen.getByLabelText("数据在哪台节点上"), "1");
    expect(screen.getByLabelText("要备份的目录")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "创建任务" }));
    expect(screen.getByText("请输入要备份的目录。")).toBeInTheDocument();
    expect(onCreate).not.toHaveBeenCalled();

    await openAdvanced(user);
    await user.selectOptions(screen.getByLabelText("关联策略"), "2");
    expect(screen.getByLabelText("要备份的目录")).toBeInTheDocument();

    await user.selectOptions(screen.getByLabelText("关联策略"), "1");
    expect(screen.getByLabelText("要备份的目录（可选）")).toBeInTheDocument();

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

      expect(screen.queryByLabelText("要备份的目录")).not.toBeInTheDocument();
      expect(screen.getByText(/整个数据库服务，无需目录/)).toBeInTheDocument();
      expect(screen.getByText("只留最新一份，不支持保留多个版本。")).toBeInTheDocument();
      expect(screen.getByLabelText("数据在哪台节点上")).toBeDisabled();
      await openAdvanced(user);
      expect(screen.getByLabelText("关联策略")).toBeDisabled();
      expect(screen.getByLabelText("更改备份方式")).toBeDisabled();

      await user.clear(screen.getByLabelText("任务名称"));
      await user.type(screen.getByLabelText("任务名称"), "新名称");
      await user.click(screen.getByRole("button", { name: "保存修改" }));

      expect(onUpdate).toHaveBeenCalledWith({ expectedRevision: "9007199254740993", name: "新名称" });
    });

    it("手动关联到仅数据库策略的任务仍须填写源路径", async () => {
      const user = userEvent.setup();
      const onUpdate = renderEdit([databaseOnlyPolicy], { ...generatedTask, source: "manual" });

      expect(screen.getByLabelText("要备份的目录")).toBeEnabled();
      await user.click(screen.getByRole("button", { name: "保存修改" }));

      expect(onUpdate).not.toHaveBeenCalled();
      expect(screen.getByText("请输入要备份的目录。")).toBeInTheDocument();
    });

    it("不能把其他任务手动关联到会导出数据库的策略，包括没有声明范围的旧策略", async () => {
      const user = userEvent.setup();
      renderEdit([
        databaseOnlyPolicy,
        { ...createPolicy(2, "文件策略"), preHook: "/usr/local/bin/before" },
        { ...createPolicy(3, "数据库和目录策略"), appProfile: "mysql", backupScope: "database_and_files" },
        { ...createPolicy(4, "旧数据库策略"), appProfile: "mysql", backupScope: "" },
      ], { ...createTask(), policyId: 2 });
      await openAdvanced(user);

      for (const name of ["仅数据库策略", "数据库和目录策略", "旧数据库策略"]) {
        expect(screen.getByRole("option", { name: `${name}（仅限策略生成的任务）` })).toBeDisabled();
      }
      expect(screen.getByRole("option", { name: "文件策略" })).toBeEnabled();
    });

    it("保留已有的旧数据库策略绑定", async () => {
      const user = userEvent.setup();
      const onUpdate = renderEdit(
        [{ ...createPolicy(1, "旧数据库策略"), appProfile: "mysql", backupScope: "", preHook: "/opt/dump.sh" }],
        createTask(),
      );
      await openAdvanced(user);
      expect(screen.getByRole("option", { name: "旧数据库策略" })).toBeEnabled();
      expect(screen.getByLabelText("关联策略")).toHaveValue("1");
      await user.click(screen.getByRole("button", { name: "保存修改" }));
      expect(onUpdate).toHaveBeenCalledWith({ expectedRevision: "9007199254740993" });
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

      expect(screen.queryByLabelText("要备份的目录")).not.toBeInTheDocument();
      expect(screen.getByText("/old/source")).toBeInTheDocument();
      expect(screen.queryByText("更换或取消策略后，此任务不再自动导出数据库。")).not.toBeInTheDocument();

      await openAdvanced(user);
      await user.selectOptions(screen.getByLabelText("关联策略"), "2");
      expect(screen.getByText("更换或取消策略后，此任务不再自动导出数据库。")).toBeInTheDocument();
      await user.type(screen.getByLabelText("要备份的目录"), "/typed");

      await user.selectOptions(screen.getByLabelText("关联策略"), "1");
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
    expect(screen.getByLabelText("执行时间")).toHaveValue("03:00");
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

    await choose(user, "另一任务成功后");
    await user.selectOptions(screen.getByLabelText("等待哪个任务"), "202");
    await user.click(screen.getByRole("button", { name: "保存修改" }));

    expect(screen.getByText("任务已被更新")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "重新加载最新配置" }));

    expect(screen.getByText("调度配置存在并发冲突")).toBeInTheDocument();
    expect(screen.getByRole("radio", { name: "另一任务成功后" })).toBeChecked();
    expect(screen.getByLabelText("等待哪个任务")).toHaveValue("202");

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
    expect(screen.getByLabelText("执行时间")).toHaveValue("03:00");

    await user.clear(screen.getByLabelText("任务名称"));
    await user.type(screen.getByLabelText("任务名称"), "二次修改名称");
    await user.click(screen.getByRole("button", { name: "保存修改" }));
    expect(onUpdate).toHaveBeenLastCalledWith({
      expectedRevision: "9007199254741000",
      name: "二次修改名称",
    });
  });

  it("定时设置不完整时阻止提交，改好后可以提交", async () => {
    const user = userEvent.setup();
    const onCreate = vi.fn().mockResolvedValue(undefined);

    render(
      <TaskEditorDialog open onOpenChange={vi.fn()} nodes={[createNode(1, "node-1")]} policies={[]} onCreate={onCreate} />
    );

    await user.type(screen.getByLabelText("任务名称"), "无效计划任务");
    await user.selectOptions(screen.getByLabelText("数据在哪台节点上"), "1");
    await user.type(screen.getByLabelText("要备份的目录"), "/data/src");
    await choose(user, "定时");
    await user.selectOptions(screen.getByLabelText("执行频率"), "minutes");
    const minuteInput = screen.getByLabelText("分钟间隔");
    await user.clear(minuteInput);
    await user.type(minuteInput, "60");

    await user.click(screen.getByRole("button", { name: "创建任务" }));
    expect(onCreate).not.toHaveBeenCalled();
    expect(screen.getAllByRole("alert")).toHaveLength(1);
    expect(screen.getByText("当前可视化配置参数无效，请修正后再保存。")).toBeInTheDocument();
    expect(minuteInput).toHaveFocus();

    await setCustomCron(user, "");
    await user.click(screen.getByRole("button", { name: "创建任务" }));
    expect(onCreate).not.toHaveBeenCalled();
    expect(screen.getByText("请设置运行时间。")).toBeInTheDocument();

    await user.type(cronExpression(), "0 2 * * *");
    await user.click(screen.getByRole("button", { name: "创建任务" }));
    expect(onCreate).toHaveBeenCalledWith(expect.objectContaining({ name: "无效计划任务", cronSpec: "0 2 * * *" }));
  });

  it("首次选定时即提交所见的当地 02:00，各运行方式互不清除", async () => {
    const user = userEvent.setup();
    const onCreate = vi.fn().mockResolvedValue(undefined);
    const upstreamTask = { ...createTask(), id: 202, name: "前置任务" };
    const options = new Intl.DateTimeFormat().resolvedOptions();
    const zone = vi.spyOn(Intl.DateTimeFormat.prototype, "resolvedOptions")
      .mockReturnValue({ ...options, timeZone: "Asia/Shanghai" });
    render(
      <TaskEditorDialog open onOpenChange={vi.fn()} nodes={[createNode(1, "node-1")]} policies={[]}
        tasks={[upstreamTask]} onCreate={onCreate} />
    );
    const submit = () => user.click(screen.getByRole("button", { name: "创建任务" }));
    await user.type(screen.getByLabelText("任务名称"), "运行方式");
    await user.selectOptions(screen.getByLabelText("数据在哪台节点上"), "1");
    await user.type(screen.getByLabelText("要备份的目录"), "/data/src");

    await submit();
    expect(onCreate).toHaveBeenLastCalledWith(expect.objectContaining({ cronSpec: "", dependsOnTaskId: null }));

    await choose(user, "定时");
    expect(screen.getByLabelText("执行时间")).toHaveValue("02:00");
    expect(screen.getByLabelText("时区")).toHaveValue("Asia/Shanghai");
    expect(screen.getByText(/未带 TZ= 或 CRON_TZ= 前缀的计划按 UTC 运行/)).toBeInTheDocument();
    await submit();
    expect(onCreate).toHaveBeenLastCalledWith(expect.objectContaining({
      cronSpec: "CRON_TZ=Asia/Shanghai 0 2 * * *", dependsOnTaskId: null,
    }));

    fireEvent.change(screen.getByLabelText("执行时间"), { target: { value: "04:30" } });
    await choose(user, "另一任务成功后");
    await submit();
    expect(onCreate).toHaveBeenCalledTimes(2);
    expect(screen.getByLabelText("等待哪个任务")).toHaveFocus();
    await user.selectOptions(screen.getByLabelText("等待哪个任务"), "202");
    await submit();
    expect(onCreate).toHaveBeenLastCalledWith(expect.objectContaining({ cronSpec: "", dependsOnTaskId: 202 }));

    await choose(user, "定时");
    expect(screen.getByLabelText("执行时间")).toHaveValue("04:30");
    // An unfinished time is dropped, not kept as a hidden blocker.
    fireEvent.change(screen.getByLabelText("执行时间"), { target: { value: "" } });
    await choose(user, "手动");
    await submit();
    expect(onCreate).toHaveBeenLastCalledWith(expect.objectContaining({ cronSpec: "", dependsOnTaskId: null }));
    await choose(user, "定时");
    expect(screen.getByLabelText("执行时间")).toHaveValue("04:30");
    zone.mockRestore();
  });

  it("关联策略不改变计划，只有明确填入才复制策略当前计划", async () => {
    const user = userEvent.setup();
    const onUpdate = vi.fn().mockResolvedValue(undefined);
    render(
      <TaskEditorDialog open onOpenChange={vi.fn()} nodes={[createNode(1, "node-1")]}
        policies={[createPolicy(1, "每日备份"), createPolicy(2, "每小时同步")]}
        onUpdate={onUpdate} editingTask={{ ...createTask(), source: "policy" }} />
    );
    await openAdvanced(user);
    await user.selectOptions(screen.getByLabelText("关联策略"), "2");
    expect(screen.getByLabelText("执行时间")).toHaveValue("00:00");
    expect(screen.queryByText(/不再跟随策略/)).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "填入关联策略当前的计划" }));
    expect(screen.getByLabelText("执行频率")).toHaveValue("hours");
    expect(screen.getByText(/不再跟随策略/)).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "保存修改" }));
    expect(onUpdate).toHaveBeenCalledWith({
      expectedRevision: "9007199254740993", policyId: 2, cronSpec: "0 */2 * * *",
    });
  });

  it.each(["*/15 * * * *", "0 2 * * 1-5", "@daily", "TZ=America/New_York 30 2 * * *", "CRON_TZ=Asia/Shanghai 0 2 1 * *"])(
    "打开已有计划 %s 但不修改时不提交计划",
    async (cronSpec) => {
      const user = userEvent.setup();
      const onUpdate = vi.fn().mockResolvedValue(undefined);
      render(
        <TaskEditorDialog open onOpenChange={vi.fn()} nodes={[createNode(1, "node-1")]} policies={[]}
          onUpdate={onUpdate} editingTask={{ ...createTask(), policyId: null, cronSpec }} />
      );
      await user.type(screen.getByLabelText("任务名称"), "2");
      await user.click(screen.getByRole("button", { name: "保存修改" }));
      expect(onUpdate).toHaveBeenCalledWith({ expectedRevision: "9007199254740993", name: "原始任务名2" });
    },
  );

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

    const minuteInput = screen.getByLabelText("分钟间隔");
    await user.clear(minuteInput);
    await user.type(minuteInput, "60");
    expect(screen.getAllByRole("alert")).toHaveLength(2);
    expect(screen.getAllByText("当前可视化配置参数无效，请修正后再保存。")).toHaveLength(1);
    expect(screen.queryByText(/预计下次/)).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "重新加载最新配置" }));

    expect(screen.getByLabelText("任务名称")).toBeDisabled();
    expect(screen.getByLabelText("数据在哪台节点上")).toBeDisabled();
    expect(screen.getByLabelText("执行频率")).toBeDisabled();
    expect(screen.getByLabelText("分钟间隔")).toBeDisabled();
    expect(screen.getByRole("button", { name: "保存中..." })).toBeDisabled();
    expect(screen.getAllByRole("alert")).toHaveLength(2);
    expect(screen.getAllByText("当前可视化配置参数无效，请修正后再保存。")).toHaveLength(1);
    expect(screen.queryByText(/预计下次/)).not.toBeInTheDocument();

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
    await user.selectOptions(screen.getByLabelText("数据在哪台节点上"), "1");
    await user.type(screen.getByLabelText("要备份的目录"), "/data");
    const form = screen.getByRole("button", { name: "创建任务" }).closest("form")!;
    act(() => { fireEvent.submit(form); fireEvent.submit(form); });
    expect(onCreate).toHaveBeenCalledTimes(1);
    await user.keyboard("{Escape}");
    expect(onOpenChange).not.toHaveBeenCalledWith(false);
    await act(async () => finish());
  });

  it("保留几份如实说明当前方式，并按角色指出多版本入口", async () => {
    const user = userEvent.setup();
    const element = (canManageVersioning: boolean) => (
      <TaskEditorDialog open onOpenChange={vi.fn()} nodes={[createNode(1, "node-1")]}
        policies={[createPolicy(1, "每日备份")]} onCreate={vi.fn()} canManageVersioning={canManageVersioning} />
    );
    const { rerender } = render(element(true));
    const copies = () => screen.getByRole("heading", { name: "保留几份" }).parentElement!;

    expect(copies()).toHaveTextContent("只留最新一份，下次成功后覆盖。");
    expect(copies()).toHaveTextContent(/创建后可在任务菜单选择「保留多个版本…」.*Restic.*仓库保留策略/);
    await choose(user, "加密保存多个版本");
    expect(copies()).toHaveTextContent(/每次成功保存一个加密版本/);
    expect(copies()).toHaveTextContent(/尚无可确认的保留期限/);
    expect(copies()).not.toHaveTextContent(/实际保留期限按仓库保留策略决定/);
    expect(copies()).not.toHaveTextContent(/\d+\s*天/);
    await choose(user, "同步到云存储");
    expect(copies()).toHaveTextContent("云端只留最新一份。");
    await choose(user, "文件和数据库一起");
    expect(copies()).toHaveTextContent(/仓库保留策略/);
    await choose(user, "其他：运行命令");
    expect(copies()).toHaveTextContent("息壤不管理此命令产生的文件。");
    expect(copies()).not.toHaveTextContent(/仓库保留策略/);
    expect(document.body).not.toHaveTextContent(/7 天/);

    await choose(user, "文件或目录");
    rerender(element(false));
    expect(copies()).toHaveTextContent(/请管理员设置/);
    expect(copies()).not.toHaveTextContent(/任务菜单/);
  });

  it("保存方式展示存放位置与多版本路径，选中 Restic 时提示管理员多版本替代方案与同机风险", async () => {
    const user = userEvent.setup();
    render(
      <TaskEditorDialog open onOpenChange={vi.fn()} nodes={[createNode(1, "node-1")]} policies={[]} onCreate={vi.fn()} />
    );

    expect(screen.getByRole("radio", { name: "只留最新一份" }))
      .toHaveAccessibleDescription(/Rsync.*息壤服务器.*默认只留最新一份.*符合条件的任务可在创建后设置保留多个版本/);
    expect(screen.getByRole("radio", { name: "加密保存多个版本" }))
      .toHaveAccessibleDescription(/Restic.*存放在来源节点上.*节点损坏时可能一起丢失/);
    expect(screen.getByRole("radio", { name: "同步到云存储" }))
      .toHaveAccessibleDescription(/Rclone.*云端.*默认只留最新一份.*符合条件的任务可在创建后设置保留多个版本/);
    expect(screen.queryByText(/若来源节点就是息壤服务器/)).not.toBeInTheDocument();

    await choose(user, "加密保存多个版本");
    expect(screen.getByRole("radio", { name: "加密保存多个版本" })).toBeChecked();
    const note = screen.getByText(/若来源节点就是息壤服务器，Rsync 备份仍在同一台机器/);
    expect(note).toHaveAttribute("role", "status");
    expect(note).toHaveTextContent(/只留最新一份.*同步到云存储.*管理员.*任务菜单.*保留多个版本….*需符合条件/);

    await choose(user, "同步到云存储");
    expect(screen.queryByText(/若来源节点就是息壤服务器/)).not.toBeInTheDocument();
  });

  it("按备份内容、节点、保存方式、运行时间、份数、名称和高级设置排列", async () => {
    const user = userEvent.setup();
    render(
      <TaskEditorDialog open onOpenChange={vi.fn()} nodes={[createNode(1, "node-1")]}
        policies={[createPolicy(1, "每日备份")]} onCreate={vi.fn()} />
    );
    await openAdvanced(user);

    const fields = [
      screen.getByRole("group", { name: "要备份什么" }),
      screen.getByLabelText("数据在哪台节点上"),
      screen.getByRole("group", { name: "怎么保存" }),
      screen.getByLabelText("要备份的目录"),
      screen.getByRole("group", { name: "什么时候运行" }),
      screen.getByRole("heading", { name: "保留几份" }),
      screen.getByLabelText("任务名称"),
      screen.getByLabelText("关联策略"),
    ];
    for (let i = 0; i < fields.length - 1; i += 1) {
      expect(fields[i].compareDocumentPosition(fields[i + 1]) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    }
  });

  it("切换保存方式和内容时恢复各自的输入，只提交当前方式的字段", async () => {
    const user = userEvent.setup();
    const onCreate = vi.fn().mockResolvedValue(undefined);
    render(
      <TaskEditorDialog open onOpenChange={vi.fn()} nodes={[createNode(1, "node-1")]} policies={[]} onCreate={onCreate} />
    );
    await user.type(screen.getByLabelText("任务名称"), "切换");
    await user.selectOptions(screen.getByLabelText("数据在哪台节点上"), "1");
    await user.type(screen.getByLabelText("要备份的目录"), "/data/app");
    await choose(user, "加密保存多个版本");
    await user.type(screen.getByLabelText("仓库密码"), "FAKE secret");
    await choose(user, "同步到云存储");
    await user.type(screen.getByLabelText("云端位置"), "s3:bucket/app");
    await choose(user, "其他：运行命令");
    await user.type(screen.getByLabelText("要运行的命令"), "echo ok");
    await user.click(screen.getByRole("button", { name: "创建任务" }));
    expect(onCreate).toHaveBeenLastCalledWith({
      name: "切换", nodeId: 1, policyId: null, dependsOnTaskId: null, executorType: "command", command: "echo ok", cronSpec: "",
    });

    await choose(user, "文件或目录");
    expect(screen.getByRole("radio", { name: "同步到云存储" })).toBeChecked();
    expect(screen.getByLabelText("云端位置")).toHaveValue("s3:bucket/app");
    await choose(user, "只留最新一份");
    await user.click(screen.getByRole("button", { name: "创建任务" }));
    expect(onCreate).toHaveBeenLastCalledWith({
      name: "切换", nodeId: 1, policyId: null, dependsOnTaskId: null, executorType: "rsync", rsyncSource: "/data/app", cronSpec: "",
    });
  });

  it.each([
    ["加密保存多个版本", "请设置仓库密码。"],
    ["同步到云存储", "请输入云端位置。"],
  ])("%s 缺少必填项时在字段旁说明", async (method, message) => {
    const user = userEvent.setup();
    const onCreate = vi.fn();
    render(
      <TaskEditorDialog open onOpenChange={vi.fn()} nodes={[createNode(1, "node-1")]} policies={[]} onCreate={onCreate} />
    );
    await choose(user, method);
    await user.click(screen.getByRole("button", { name: "创建任务" }));
    expect(onCreate).not.toHaveBeenCalled();
    expect(screen.getByText(message)).toBeInTheDocument();
    expect(screen.getByLabelText("数据在哪台节点上")).toHaveFocus();
  });

  it("操作员不能选择数据库类内容", () => {
    render(
      <TaskEditorDialog open onOpenChange={vi.fn()} nodes={[createNode(1, "node-1")]} policies={[]} onCreate={vi.fn()} />
    );
    expect(screen.getByRole("radio", { name: "数据库" })).toBeDisabled();
    expect(screen.getByRole("radio", { name: "数据库" })).toHaveAccessibleDescription("需要管理员设置。");
    expect(screen.getByRole("radio", { name: "文件和数据库一起" })).toBeDisabled();
    expect(screen.queryByRole("button", { name: "连接新节点" })).not.toBeInTheDocument();
  });

  it("整个数据库服务未填其他字段时直接转到新建策略，有真实输入仍先确认", async () => {
    const user = userEvent.setup();
    const onCreatePolicy = vi.fn();
    const onCreate = vi.fn();
    const { unmount } = render(
      <TaskEditorDialog open onOpenChange={vi.fn()} nodes={[createNode(1, "node-1")]} policies={[]}
        onCreate={onCreate} onCreatePolicy={onCreatePolicy} canEditComposedSources />
    );
    await choose(user, "数据库");
    await choose(user, "整个数据库服务");
    expect(screen.getByRole("button", { name: "创建任务" })).toBeDisabled();
    expect(screen.queryByLabelText("任务名称")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "去新建策略" }));
    expect(onCreatePolicy).toHaveBeenCalledTimes(1);
    unmount();

    onCreatePolicy.mockClear();
    render(
      <TaskEditorDialog open onOpenChange={vi.fn()} nodes={[createNode(1, "node-1")]} policies={[]}
        onCreate={onCreate} onCreatePolicy={onCreatePolicy} canEditComposedSources />
    );
    await user.type(screen.getByLabelText("任务名称"), "重要草稿");
    await choose(user, "数据库");
    await choose(user, "整个数据库服务");
    await user.click(screen.getByRole("button", { name: "去新建策略" }));
    expect(onCreatePolicy).not.toHaveBeenCalled();
    await user.click(await screen.findByRole("button", { name: i18n.t("discardGuard.keep") }));
    expect(onCreatePolicy).not.toHaveBeenCalled();
    await user.click(screen.getByRole("button", { name: "去新建策略" }));
    await user.click(await screen.findByRole("button", { name: i18n.t("discardGuard.discard") }));
    expect(onCreatePolicy).toHaveBeenCalledTimes(1);
  });

  it("多版本入口在草稿有修改时先确认，未修改时直接交给列表", async () => {
    const user = userEvent.setup();
    const onManageVersions = vi.fn();
    render(
      <TaskEditorDialog open onOpenChange={vi.fn()} nodes={[createNode(1, "node-1")]} policies={[createPolicy(1, "每日备份")]}
        onUpdate={vi.fn()} editingTask={createTask()} canManageVersioning onManageVersions={onManageVersions} />
    );
    await user.click(screen.getByRole("button", { name: "设置多个版本" }));
    expect(onManageVersions).toHaveBeenCalledTimes(1);
    await user.type(screen.getByLabelText("任务名称"), "改");
    await user.click(screen.getByRole("button", { name: "设置多个版本" }));
    expect(onManageVersions).toHaveBeenCalledTimes(1);
    await user.click(await screen.findByRole("button", { name: i18n.t("discardGuard.discard") }));
    expect(onManageVersions).toHaveBeenCalledTimes(2);
  });

  it("有修改时关闭需要确认，继续编辑保留草稿", async () => {
    const user = userEvent.setup();
    const onOpenChange = vi.fn();
    render(
      <TaskEditorDialog open onOpenChange={onOpenChange} nodes={[createNode(1, "node-1")]} policies={[]} onCreate={vi.fn()} />
    );
    await user.click(screen.getByRole("button", { name: "取消" }));
    expect(onOpenChange).toHaveBeenCalledTimes(1);
    await user.type(screen.getByLabelText("任务名称"), "草稿");
    await user.keyboard("{Escape}");
    await user.click(await screen.findByRole("button", { name: i18n.t("discardGuard.keep") }));
    expect(onOpenChange).toHaveBeenCalledTimes(1);
    expect(screen.getByLabelText("任务名称")).toHaveValue("草稿");
    await user.keyboard("{Escape}");
    await user.click(await screen.findByRole("button", { name: i18n.t("discardGuard.discard") }));
    expect(onOpenChange).toHaveBeenLastCalledWith(false);
  });

  it("空表单必填校验不显示保存失败前缀", async () => {
    const user = userEvent.setup();
    const onCreate = vi.fn();
    render(
      <TaskEditorDialog
        open
        onOpenChange={vi.fn()}
        nodes={[createNode(1, "node-1")]}
        policies={[]}
        onCreate={onCreate}
      />
    );

    await user.click(screen.getByRole("button", { name: "创建任务" }));

    expect(onCreate).not.toHaveBeenCalled();
    expect(screen.getByText("请选择节点。")).toBeInTheDocument();
    expect(screen.getByText("请输入任务名称。")).toBeInTheDocument();
    expect(screen.getByText("请输入要备份的目录。")).toBeInTheDocument();
    expect(screen.queryByText(/保存失败/)).not.toBeInTheDocument();
  });

  it("创建请求断连进入结果未知状态时聚焦并滚动恢复提示区", async () => {
    const user = userEvent.setup();
    const scrollIntoView = vi.fn();
    Element.prototype.scrollIntoView = scrollIntoView;
    const onCreate = vi.fn().mockRejectedValue(new TypeError("Failed to fetch"));
    vi.spyOn(apiClient, "getTasks").mockResolvedValue([]);
    render(
      <TaskEditorDialog
        open
        onOpenChange={vi.fn()}
        nodes={[createNode(1, "node-1")]}
        policies={[]}
        authToken="token-1"
        onCreate={onCreate}
      />
    );
    await user.selectOptions(screen.getByLabelText("数据在哪台节点上"), "1");
    await user.type(screen.getByLabelText("任务名称"), "断连测试");
    await user.type(screen.getByLabelText("要备份的目录"), "/srv/data");
    await user.click(screen.getByRole("button", { name: "创建任务" }));

    const alert = await screen.findByText(i18n.t("tasks.createRecovery.title"));
    const focusWrapper = alert.closest("[tabindex='-1']");
    expect(focusWrapper).toHaveFocus();
    expect(scrollIntoView).toHaveBeenCalledWith({ block: "nearest" });
    expect(await screen.findByRole("button", { name: i18n.t("tasks.createRecovery.continue") })).toBeInTheDocument();
    expect(onCreate).toHaveBeenCalledTimes(1);
  });

  describe("Restic 保留期限摘要", () => {
    afterEach(() => {
      vi.restoreAllMocks();
    });

    const resticTask = (overrides: Partial<TaskRecord> = {}): TaskRecord => ({
      id: 42,
      name: "restic-nightly",
      policyName: "restic-nightly",
      policyId: null,
      nodeName: "node-1",
      nodeId: 1,
      status: "success",
      progress: 100,
      startedAt: "2026-03-10 10:00:00",
      executorType: "restic",
      rsyncSource: "/data/app",
      rsyncTarget: "/backup/restic",
      cronSpec: "",
      speedMbps: 0,
      enabled: true,
      revision: "10",
      ...overrides,
    });

    const repoWithLink = (
      id: string,
      taskId: number,
      nodeId: number,
      linkId: string,
    ) => ({
      status: "available" as const,
      value: {
        id,
        providerKind: "restic" as const,
        displayName: `repo-${id.slice(0, 4)}`,
        description: "",
        versionMode: "native_snapshot" as const,
        status: "online" as const,
        capabilityRevision: 1,
        capabilities: {
          list: true,
          searchPath: true,
          openSequential: true,
          openRange: true,
          download: true,
          restore: true,
          diff: true,
          nativeHistory: true,
          reason: null,
        },
        immutabilityLevel: "backend_versioned" as const,
        accessActive: true,
        lastSeenAt: null,
        lastReconciledAt: null,
        createdAt: "",
        updatedAt: "",
        catalog: {
          recoveryPointCount: 0,
          completeCatalogCount: 0,
          coverage: "complete" as const,
          contentAvailability: { available: true, reason: null },
          permissions: { list: true, preview: true, download: true },
        },
        lineages: [
          {
            source: "task_link" as const,
            active: true,
            taskRepositoryLinkId: linkId,
            taskId,
            nodeId,
            taskName: "restic-nightly",
            nodeName: "node-1",
          },
        ],
      },
    });

    const activePolicy = (
      id: string,
      scopeKind: "repository" | "task_link",
      scopeId: string,
      rules: { version: 1; age?: { keepDays: number }; count?: { keepLatest: number }; calendar?: Array<{ unit: "day" | "week" | "month" | "year"; keep: number }> },
    ) => ({
      status: "available" as const,
      value: {
        id,
        scopeKind,
        scopeId,
        revision: 1,
        rules,
        ruleDigest: "d".repeat(64),
        status: "active" as const,
        createdBy: 1,
        updatedBy: 1,
        createdAt: "",
        updatedAt: "",
      },
    });

    it("管理员编辑已保存 Restic 任务时分别展示仓库和关联策略，切换节点后停止展示旧数字", async () => {
      const user = userEvent.setup();
      const repoId = "a".repeat(32);
      const otherRepoId = "b".repeat(32);
      const linkId = "1".repeat(32);
      const otherLinkId = "2".repeat(32);
      const listRepos = vi.spyOn(apiClient, "listBackupRepositories").mockResolvedValue({
        items: [repoWithLink(repoId, 42, 1, linkId), repoWithLink(otherRepoId, 99, 1, otherLinkId)],
        nextCursor: null,
      });
      const listPolicies = vi.spyOn(apiClient, "listRetentionPolicies").mockResolvedValue({
        items: [
          activePolicy("c".repeat(32), "repository", repoId, { version: 1, age: { keepDays: 14 }, count: { keepLatest: 8 } }),
          activePolicy("d".repeat(32), "task_link", linkId, { version: 1, calendar: [{ unit: "week", keep: 4 }] }),
          activePolicy("e".repeat(32), "repository", otherRepoId, { version: 1, age: { keepDays: 999 } }),
        ],
        nextCursor: null,
      });
      const onUpdate = vi.fn();

      render(
        <TaskEditorDialog
          open
          onOpenChange={vi.fn()}
          nodes={[createNode(1, "node-1"), createNode(2, "node-2")]}
          policies={[]}
          authToken="admin-token"
          canEditComposedSources
          editingTask={resticTask()}
          onUpdate={onUpdate}
        />,
      );

      expect(await screen.findByText(/仓库策略（满足任一即保留）：近 14 天全部 · 最近 8 份/)).toBeInTheDocument();
      expect(screen.getByText(/任务关联策略（满足任一即保留）：最近 4 个有备份的周各留最新 1 份（UTC）/)).toBeInTheDocument();
      expect(screen.getByText(/单条策略内满足任一条件即保留（重叠不加总），不推测跨策略交集，不构成保留保证/)).toBeInTheDocument();
      expect(screen.queryByText(/999/)).not.toBeInTheDocument();
      expect(listRepos).toHaveBeenCalledWith("admin-token", expect.objectContaining({ limit: 100 }));
      expect(listPolicies).toHaveBeenCalledWith("admin-token", expect.objectContaining({ limit: 100 }));
      expect(onUpdate).not.toHaveBeenCalled();

      await user.selectOptions(screen.getByLabelText("数据在哪台节点上"), "2");
      expect(screen.queryByText(/14 天/)).not.toBeInTheDocument();
      expect(screen.queryByText(/最近 8 份/)).not.toBeInTheDocument();
      expect(screen.getByText(/当前尚未绑定仓库，尚无可确认的保留期限/)).toBeInTheDocument();
      expect(onUpdate).not.toHaveBeenCalled();
    });

    it("非管理员不发起策略读取并提示无权限", () => {
      const listRepos = vi.spyOn(apiClient, "listBackupRepositories");
      const listPolicies = vi.spyOn(apiClient, "listRetentionPolicies");

      render(
        <TaskEditorDialog
          open
          onOpenChange={vi.fn()}
          nodes={[createNode(1, "node-1")]}
          policies={[]}
          authToken="operator-token"
          canEditComposedSources={false}
          editingTask={resticTask()}
          onUpdate={vi.fn()}
        />,
      );

      expect(screen.getByText(/当前账号无法读取仓库保留策略/)).toBeInTheDocument();
      expect(listRepos).not.toHaveBeenCalled();
      expect(listPolicies).not.toHaveBeenCalled();
    });

    it("列表不全、受限、歧义、无策略或接口失败时准确降级且不显示他人数字", async () => {
      const repoId = "a".repeat(32);
      const linkId = "1".repeat(32);
      const otherRepoId = "b".repeat(32);
      const listRepos = vi.spyOn(apiClient, "listBackupRepositories");
      const listPolicies = vi.spyOn(apiClient, "listRetentionPolicies");

      // Incomplete policy list
      listRepos.mockResolvedValueOnce({ items: [repoWithLink(repoId, 42, 1, linkId)], nextCursor: null });
      listPolicies.mockResolvedValueOnce({
        items: [activePolicy("c".repeat(32), "repository", otherRepoId, { version: 1, age: { keepDays: 777 } })],
        nextCursor: "next-cursor",
      });
      const view = render(
        <TaskEditorDialog
          open
          onOpenChange={vi.fn()}
          nodes={[createNode(1, "node-1")]}
          policies={[]}
          authToken="admin-token"
          canEditComposedSources
          editingTask={resticTask({ id: 42 })}
          onUpdate={vi.fn()}
        />,
      );
      expect(await screen.findByText(/列表不完整或存在受限项/)).toBeInTheDocument();
      expect(screen.queryByText(/777/)).not.toBeInTheDocument();

      // Ambiguous active links
      listRepos.mockResolvedValueOnce({
        items: [repoWithLink(repoId, 43, 1, linkId), repoWithLink(otherRepoId, 43, 1, "2".repeat(32))],
        nextCursor: null,
      });
      listPolicies.mockResolvedValueOnce({ items: [], nextCursor: null });
      view.rerender(
        <TaskEditorDialog
          open
          onOpenChange={vi.fn()}
          nodes={[createNode(1, "node-1")]}
          policies={[]}
          authToken="admin-token"
          canEditComposedSources
          editingTask={resticTask({ id: 43 })}
          onUpdate={vi.fn()}
        />,
      );
      expect(await screen.findByText(/匹配到多个有效关联或保留策略/)).toBeInTheDocument();

      // No active policies configured
      listRepos.mockResolvedValueOnce({ items: [repoWithLink(repoId, 44, 1, linkId)], nextCursor: null });
      listPolicies.mockResolvedValueOnce({ items: [], nextCursor: null });
      view.rerender(
        <TaskEditorDialog
          open
          onOpenChange={vi.fn()}
          nodes={[createNode(1, "node-1")]}
          policies={[]}
          authToken="admin-token"
          canEditComposedSources
          editingTask={resticTask({ id: 44 })}
          onUpdate={vi.fn()}
        />,
      );
      expect(await screen.findByText(/均未配置活跃的保留策略/)).toBeInTheDocument();

      // 403 forbidden
      const forbidden = new ApiError(403, "forbidden");
      forbidden.httpStatus = 403;
      listRepos.mockRejectedValueOnce(forbidden);
      listPolicies.mockResolvedValueOnce({ items: [], nextCursor: null });
      view.rerender(
        <TaskEditorDialog
          open
          onOpenChange={vi.fn()}
          nodes={[createNode(1, "node-1")]}
          policies={[]}
          authToken="admin-token"
          canEditComposedSources
          editingTask={resticTask({ id: 45 })}
          onUpdate={vi.fn()}
        />,
      );
      expect(await screen.findByText(/当前账号无法读取仓库保留策略/)).toBeInTheDocument();
    });

    it("切换任务后忽略旧任务的迟到响应", async () => {
      let resolveOld!: (value: { items: ReturnType<typeof repoWithLink>[]; nextCursor: string | null }) => void;
      const listRepos = vi.spyOn(apiClient, "listBackupRepositories")
        .mockImplementationOnce(() => new Promise((resolve) => { resolveOld = resolve; }))
        .mockResolvedValueOnce({ items: [], nextCursor: null });
      vi.spyOn(apiClient, "listRetentionPolicies")
        .mockResolvedValueOnce({
          items: [activePolicy("c".repeat(32), "repository", "a".repeat(32), { version: 1, age: { keepDays: 365 } })],
          nextCursor: null,
        })
        .mockResolvedValueOnce({ items: [], nextCursor: null });

      const view = render(
        <TaskEditorDialog
          open
          onOpenChange={vi.fn()}
          nodes={[createNode(1, "node-1")]}
          policies={[]}
          authToken="admin-token"
          canEditComposedSources
          editingTask={resticTask({ id: 50 })}
          onUpdate={vi.fn()}
        />,
      );
      expect(listRepos).toHaveBeenCalledTimes(1);

      view.rerender(
        <TaskEditorDialog
          open
          onOpenChange={vi.fn()}
          nodes={[createNode(1, "node-1")]}
          policies={[]}
          authToken="admin-token"
          canEditComposedSources
          editingTask={resticTask({ id: 51 })}
          onUpdate={vi.fn()}
        />,
      );
      expect(await screen.findByText(/尚无有效的仓库关联/)).toBeInTheDocument();

      await act(async () => {
        resolveOld({ items: [repoWithLink("a".repeat(32), 50, 1, "1".repeat(32))], nextCursor: null });
      });
      expect(screen.queryByText(/365/)).not.toBeInTheDocument();
      expect(screen.getByText(/尚无有效的仓库关联/)).toBeInTheDocument();
    });
  });

});
