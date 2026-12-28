import { useState, useSyncExternalStore, type ReactNode } from "react";
import { getAuthSessionGeneration, subscribeAuthSessionGeneration } from "@/lib/api/core";
import { useAuth } from "@/context/auth-context.hooks";
import {
  TasksContext,
  TaskReceiptContext,
  type TaskReceipt,
  type TasksContextValue,
} from "@/context/tasks-context.shared";

export function TasksContextProvider({
  children,
  value,
}: {
  children: ReactNode;
  value: TasksContextValue;
}) {
  // Keep only this session's receipt set while the operator visits full logs. Never persist it in history or storage.
  const { token, role } = useAuth();
  const generation = useSyncExternalStore(subscribeAuthSessionGeneration, getAuthSessionGeneration);
  const [owner, setOwner] = useState({ token, role, generation });
  const receipts = useState<TaskReceipt[]>([]);
  if (owner.token !== token || owner.role !== role || owner.generation !== generation) {
    setOwner({ token, role, generation });
    receipts[1]([]);
  }
  return (
    <TasksContext.Provider value={value}>
      <TaskReceiptContext.Provider value={receipts}>{children}</TaskReceiptContext.Provider>
    </TasksContext.Provider>
  );
}
