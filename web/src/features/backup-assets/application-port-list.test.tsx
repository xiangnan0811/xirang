import { screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";

import i18n from "@/i18n";
import { renderBackupSurface as render } from "./__tests__/test-utils";
import { ApplicationPortList } from "./application-port-list";

describe("ApplicationPortList", () => {
  it("renders nothing when there are no mapped ports", () => {
    const { container } = render(
      <ApplicationPortList id="ports-empty" groups={[{ label: "app-01", ports: [] }]} />,
    );
    expect(container).toBeEmptyDOMElement();
  });

  it("formats wildcard, loopback, IPv6 and explicit bindings and keeps describedby off the list rows", () => {
    render(
      <ApplicationPortList
        id="ports-summary"
        groups={[
          {
            label: "app-01",
            ports: [
              { service: "web", hostIp: "", hostPort: 8080, containerPort: 80, protocol: "tcp" },
              { service: "web", hostIp: "0.0.0.0", hostPort: 8443, containerPort: 443, protocol: "tcp" },
              { service: "web", hostIp: "::", hostPort: 8081, containerPort: 81, protocol: "tcp" },
              { service: "web", hostIp: "127.0.1.1", hostPort: 9000, containerPort: 9000, protocol: "tcp" },
              { service: "api", hostIp: "::1", hostPort: 9001, containerPort: 9001, protocol: "tcp" },
              { service: "v6", hostIp: "2001:db8::1", hostPort: 5000, containerPort: 5000, protocol: "udp" },
            ],
          },
        ]}
      />,
    );

    const summary = document.getElementById("ports-summary")!;
    expect(summary).toHaveTextContent(i18n.t("backupAssets.guided.split.ports.singleTitle", { node: "app-01", count: 6 }));
    expect(summary).toHaveTextContent(i18n.t("backupAssets.guided.split.ports.allInterfacesNote"));
    expect(summary).not.toHaveTextContent("2001:db8::1");

    const allInterfaces = i18n.t("backupAssets.guided.split.ports.allInterfaces");
    const loopback = i18n.t("backupAssets.guided.split.ports.loopbackOnly");
    expect(screen.getAllByText("web")).toHaveLength(1);
    expect(screen.getByText(`${allInterfaces}:8080 → 80/TCP`)).toBeInTheDocument();
    expect(screen.getByText(`${allInterfaces} 0.0.0.0:8443 → 443/TCP`)).toBeInTheDocument();
    expect(screen.getByText(`${allInterfaces} [::]:8081 → 81/TCP`)).toBeInTheDocument();
    expect(screen.getByText(`${loopback} 127.0.1.1:9000 → 9000/TCP`)).toBeInTheDocument();
    expect(screen.getByText(`${loopback} [::1]:9001 → 9001/TCP`)).toBeInTheDocument();
    expect(screen.getByText("[2001:db8::1]:5000 → 5000/UDP")).toBeInTheDocument();
  });

  it("omits the wildcard explanation when only loopback or explicit bindings are present", () => {
    render(
      <ApplicationPortList
        id="ports-local"
        groups={[
          {
            label: "app-01",
            ports: [{ service: "app", hostIp: "127.0.0.1", hostPort: 3000, containerPort: 3000, protocol: "tcp" }],
          },
        ]}
      />,
    );

    const summary = document.getElementById("ports-local")!;
    expect(summary).toHaveTextContent(i18n.t("backupAssets.guided.split.ports.singleTitle", { node: "app-01", count: 1 }));
    expect(summary).not.toHaveTextContent(i18n.t("backupAssets.guided.split.ports.allInterfacesNote"));
  });

  it("renders expanded group headings in batch mode", () => {
    render(
      <ApplicationPortList
        batch
        id="ports-batch"
        groups={[
          {
            label: "Shop #12 · app-01",
            ports: [{ service: "web", hostIp: "0.0.0.0", hostPort: 8080, containerPort: 80, protocol: "tcp" }],
          },
          {
            label: "Empty #13 · app-03",
            ports: [],
          },
          {
            label: "Forum #15 · app-02",
            ports: [{ service: "app", hostIp: "127.0.0.1", hostPort: 3000, containerPort: 3000, protocol: "tcp" }],
          },
        ]}
      />,
    );

    expect(screen.getByText(i18n.t("backupAssets.guided.split.ports.batchTitle"))).toBeInTheDocument();
    expect(screen.getByText("Shop #12 · app-01")).toBeInTheDocument();
    expect(screen.getByText("Forum #15 · app-02")).toBeInTheDocument();
    expect(screen.queryByText("Empty #13 · app-03")).not.toBeInTheDocument();
  });
});
