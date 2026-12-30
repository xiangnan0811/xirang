import type { NodeSummary } from "@/lib/api/nodes-api";
import type { AlertStatus, NodeRecord } from "@/types/domain";

export type NodeDetailAuthToken = string | null;

export type NodeDetailTabProps = {
  nodeId: number;
  token: NodeDetailAuthToken;
};

export type TasksFilter = "all" | "running" | "failed";

/** Overview tab reuses the page-level record and summary requests. */
export type OverviewTabProps = NodeDetailTabProps & {
  /** Null while the record is loading or could not be read; the page reports that failure. */
  node: NodeRecord | null;
  summary: NodeSummary | null;
  summaryError: unknown;
  summaryLoading: boolean;
  onRetrySummary: () => void;
  onOpenTasks: (filter: TasksFilter) => void;
  onOpenAlerts: (filter: AlertStatus) => void;
};
