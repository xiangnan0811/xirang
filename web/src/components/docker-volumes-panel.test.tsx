import "@testing-library/jest-dom/vitest";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { DockerVolumesPanel } from "./docker-volumes-panel";

const { listDockerVolumes } = vi.hoisted(() => ({ listDockerVolumes: vi.fn() }));
vi.mock("@/lib/api/client", () => ({ apiClient: { listDockerVolumes } }));

const volume = (name: string, mountpoint: string) => ({ name, driver: "local", mountpoint });

describe("DockerVolumesPanel", () => {
  beforeEach(() => listDockerVolumes.mockReset());

  it("hands over an absolute mount point only after its scope was confirmed", async () => {
    const user = userEvent.setup();
    const onSelectPath = vi.fn();
    listDockerVolumes.mockResolvedValue({
      volumes: [volume("app", "/var/lib/docker/volumes/app/_data"), volume("odd", "relative/path")], partial: false,
    });
    render(<DockerVolumesPanel nodeId={1} token="token-1" onSelectPath={onSelectPath} />);

    expect(await screen.findByRole("button", { name: "使用此路径：odd" })).toBeDisabled();
    await user.click(screen.getByRole("button", { name: "使用此路径：app" }));
    expect(onSelectPath).not.toHaveBeenCalled();
    expect(screen.getByText(/不能单独恢复整个容器/)).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "带入备份任务" }));
    expect(onSelectPath).toHaveBeenCalledExactlyOnceWith("/var/lib/docker/volumes/app/_data");
  });

  it("offers the read again after a failure instead of reporting no volumes", async () => {
    const user = userEvent.setup();
    listDockerVolumes.mockRejectedValueOnce(new Error("SSH 连接失败"))
      .mockResolvedValueOnce({ volumes: [volume("app", "/data")], partial: false });
    render(<DockerVolumesPanel nodeId={1} token="token-1" />);
    expect(await screen.findByRole("alert")).toHaveTextContent("SSH 连接失败");
    expect(screen.queryByText("未检测到 Docker 数据卷")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "重试" }));
    expect(await screen.findByText("/data")).toBeInTheDocument();
  });
});
