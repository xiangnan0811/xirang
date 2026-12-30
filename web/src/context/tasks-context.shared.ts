import { createContext, type Dispatch, type SetStateAction } from "react";
import type { LogEvent, NewTaskInput, TaskRecord, UpdateTaskInput } from "@/types/domain";

export interface TasksContextValue {
  tasks: TaskRecord[];
  tasksLoading: boolean;
  tasksError: string | null;
  tasksLoaded: boolean;
  tasksInventoryComplete?: boolean;
  refreshTasks: (options?: { limit?: number; offset?: number; force?: boolean }) => Promise<void>;
  createTask: (input: NewTaskInput) => Promise<number>;
  updateTask: (taskId: number, input: UpdateTaskInput) => Promise<void>;
  deleteTask: (taskId: number) => Promise<boolean>;
  triggerTask: (
    taskId: number,
    isCurrent?: () => boolean,
    expected?: { revision?: string; policyRevision?: string },
  ) => Promise<number | void>;
  cancelTask: (taskId: number) => Promise<void>;
  retryTask: (
    taskId: number,
    isCurrent?: () => boolean,
    expected?: { revision?: string; policyRevision?: string },
  ) => Promise<number | void>;
  pauseTask: (taskId: number, cancelRunning?: boolean) => Promise<void>;
  resumeTask: (taskId: number) => Promise<void>;
  skipNextTask: (taskId: number) => Promise<void>;
  refreshTask: (taskId: number) => Promise<void>;
  reloadTaskById?: (taskId: number) => Promise<TaskRecord | null>;
  fetchTaskLogs: (
    taskId: number,
    options?: { beforeId?: number; limit?: number }
  ) => Promise<LogEvent[]>;
};

export const TasksContext = createContext<TasksContextValue | null>(null);

export type TaskReceipt = { taskId: number; runId?: number; error?: string; skipped?: string };
export const TaskReceiptContext = createContext<[TaskReceipt[], Dispatch<SetStateAction<TaskReceipt[]>>] | null>(null);
