import { useCallback, useLayoutEffect, useRef, type Dispatch, type SetStateAction } from "react";
import i18n from "@/i18n";
import { apiClient } from "@/lib/api/client";
import { getAuthSessionGeneration, isAuthTransitionActive } from "@/lib/api/core";
import { cronToNatural } from "@/lib/cron-utils";
import { useApiAction } from "@/hooks/use-api-action";
import type {
  AlertRecord,
  NewPolicyInput,
  PolicyRecord,
  TaskRecord
} from "@/types/domain";

type UsePolicyOperationsParams = {
  token: string | null;
  policies: PolicyRecord[];
  setPolicies: Dispatch<SetStateAction<PolicyRecord[]>>;
  setTasks: Dispatch<SetStateAction<TaskRecord[]>>;
  setAlerts: Dispatch<SetStateAction<AlertRecord[]>>;
  markTasksMutated: () => void;
  refreshTasks?: (options?: { force?: boolean }) => Promise<void>;
  ensureDemoWriteAllowed: (action: string) => void;
  handleWriteApiError: (action: string, error: unknown) => void;
};

export function usePolicyOperations({
  token,
  policies,
  setPolicies,
  setTasks,
  setAlerts,
  markTasksMutated,
  refreshTasks,
  ensureDemoWriteAllowed,
  handleWriteApiError
}: UsePolicyOperationsParams) {
  const exec = useApiAction({ token, ensureDemoWriteAllowed, handleWriteApiError });

  const lifetimeRef = useRef(0);
  const mountedRef = useRef(false);
  useLayoutEffect(() => {
    const lifetimeState = lifetimeRef;
    const lifetime = ++lifetimeState.current;
    mountedRef.current = true;
    return () => { mountedRef.current = false; if (lifetimeState.current === lifetime) lifetimeState.current++; };
  }, [token]);

  const refreshAfterWrite = useCallback(() => {
    markTasksMutated();
    void refreshTasks?.({ force: true });
  }, [markTasksMutated, refreshTasks]);

  /** Resolves to the ID of the created policy. */
  const createPolicy = useCallback(async (input: NewPolicyInput): Promise<number> => {
    const lifetime = lifetimeRef.current;
    const session = getAuthSessionGeneration();
    const current = () => mountedRef.current && lifetimeRef.current === lifetime && !isAuthTransitionActive() && getAuthSessionGeneration() === session;
    if (!current()) throw new Error(i18n.t("policyRecovery.writeUnknown"));
    const result = await exec(i18n.t("policies.actions.createPolicy"), (t) => apiClient.createPolicy(t, input), current);
    if (!current() || (result && !result.ok)) throw new Error(i18n.t("policyRecovery.writeUnknown"));
    if (result) {
      setPolicies((prev) => [{
        ...result.data,
        criticalThreshold: input.criticalThreshold,
        naturalLanguage: cronToNatural(result.data.cron)
      }, ...prev]);
      // 后端 SyncPolicyTasks 会自动创建关联任务，需刷新任务列表
      if (input.nodeIds.length > 0) {
        refreshAfterWrite();
      }
      return result.data.id;
    }
    // Demo builders must not enter the production startup chunk (same as mock.ts).
    const { buildDemoPolicy } = await import("@/hooks/use-console-data.demo");
    if (!current()) throw new Error(i18n.t("policyRecovery.writeUnknown"));
    const demoPolicy = buildDemoPolicy(input, policies);
    setPolicies((prev) => [demoPolicy, ...prev]);
    return demoPolicy.id;
  }, [exec, policies, refreshAfterWrite, setPolicies]);

  const updatePolicy = useCallback(async (policyID: number, input: NewPolicyInput) => {
    const lifetime = lifetimeRef.current;
    const session = getAuthSessionGeneration();
    const current = () => mountedRef.current && lifetimeRef.current === lifetime && !isAuthTransitionActive() && getAuthSessionGeneration() === session;
    if (!current()) throw new Error(i18n.t("policyRecovery.writeUnknown"));
    const result = await exec(i18n.t("policies.actions.updatePolicy"), (t) => apiClient.updatePolicy(t, policyID, input), current);
    if (!current() || (result && !result.ok)) throw new Error(i18n.t("policyRecovery.writeUnknown"));
    if (result) {
      if (result.ok) {
        setPolicies((prev) => prev.map((policy) => (policy.id === policyID ? {
          ...result.data,
          criticalThreshold: input.criticalThreshold,
          naturalLanguage: cronToNatural(result.data.cron)
        } : policy)));
        // 后端 SyncPolicyTasks 会同步更新关联任务，需刷新任务列表
        refreshAfterWrite();
      }
      return;
    }
    setPolicies((prev) =>
      prev.map((policy) =>
        policy.id === policyID
          ? {
              ...policy,
              name: input.name,
              sourcePath: input.sourcePath,
              targetPath: input.targetPath || "/backup",
              cron: input.cron,
              naturalLanguage: cronToNatural(input.cron),
              enabled: input.enabled,
              criticalThreshold: Math.max(1, input.criticalThreshold),
              nodeIds: input.nodeIds,
              verifyEnabled: input.verifyEnabled,
              verifySampleRate: input.verifySampleRate,
            }
          : policy
      )
    );
  }, [exec, refreshAfterWrite, setPolicies]);

  const buildPolicyUpdateInput = useCallback((policy: PolicyRecord, overrides: Partial<NewPolicyInput> = {}): NewPolicyInput => ({
    name: policy.name,
    sourcePath: policy.sourcePath,
    // 未声明范围的历史策略省略该字段，由服务端保留原值。
    backupScope: policy.backupScope || undefined,
    targetPath: policy.targetPath,
    cron: policy.cron,
    criticalThreshold: policy.criticalThreshold,
    enabled: policy.enabled,
    nodeIds: policy.nodeIds ?? [],
    verifyEnabled: policy.verifyEnabled ?? false,
    verifySampleRate: policy.verifySampleRate ?? 0,
    preHook: policy.preHook,
    postHook: policy.postHook,
    hookTimeoutSeconds: policy.hookTimeoutSeconds,
    maxRetries: policy.maxRetries,
    retryBaseSeconds: policy.retryBaseSeconds,
    bandwidthSchedule: policy.bandwidthSchedule,
    escalationPolicyId: policy.escalationPolicyId ?? null,
    appProfile: policy.appProfile,
    appCredentialId: policy.appCredentialId ?? null,
    retentionDays: policy.retentionDays,
    retentionMode: policy.retentionMode,
    keepDaily: policy.keepDaily,
    keepWeekly: policy.keepWeekly,
    keepMonthly: policy.keepMonthly,
    keepYearly: policy.keepYearly,
    rpoMinutes: policy.rpoMinutes,
    rtoMinutes: policy.rtoMinutes,
    drillEnabled: policy.drillEnabled,
    drillCron: policy.drillCron,
    drillTargetNodeId: policy.drillTargetNodeId ?? null,
    drillRestorePath: policy.drillRestorePath,
    drillPreVerify: policy.drillPreVerify,
    drillVerify: policy.drillVerify,
    drillPostVerify: policy.drillPostVerify,
    drillAutoCleanup: policy.drillAutoCleanup,
    ...overrides,
  }), []);

  const deletePolicy = useCallback(async (policyID: number) => {
    const lifetime = lifetimeRef.current;
    const session = getAuthSessionGeneration();
    const current = () => mountedRef.current && lifetimeRef.current === lifetime && !isAuthTransitionActive() && getAuthSessionGeneration() === session;
    if (!current()) throw new Error(i18n.t("policyRecovery.writeUnknown"));
    const result = await exec(i18n.t("policies.actions.deletePolicy"), (t) => apiClient.deletePolicy(t, policyID), current);
    if (!current() || (result && !result.ok)) throw new Error(i18n.t("policyRecovery.writeUnknown"));
    const policyName = policies.find((policy) => policy.id === policyID)?.name;
    setPolicies((prev) => prev.filter((policy) => policy.id !== policyID));
    markTasksMutated();
    setTasks((prev) => prev.filter((task) => task.policyId !== policyID));
    if (policyName) {
      setAlerts((prev) => prev.filter((alert) => alert.policyName !== policyName));
    }
  }, [exec, markTasksMutated, policies, setAlerts, setPolicies, setTasks]);

  const togglePolicy = useCallback(async (policyID: number) => {
    const current = policies.find((policy) => policy.id === policyID);
    if (!current) {
      throw new Error(i18n.t("policyRecovery.policyUnavailable"));
    }
    await updatePolicy(policyID, buildPolicyUpdateInput(current, { enabled: !current.enabled }));
  }, [buildPolicyUpdateInput, policies, updatePolicy]);

  const updatePolicySchedule = useCallback(async (policyID: number, cron: string, naturalLanguage: string) => {
    const current = policies.find((policy) => policy.id === policyID);
    if (!current) {
      throw new Error(i18n.t("policyRecovery.policyUnavailable"));
    }
    await updatePolicy(policyID, buildPolicyUpdateInput(current, { cron }));
    setPolicies((prev) =>
      prev.map((policy) =>
        policy.id === policyID
          ? { ...policy, naturalLanguage }
          : policy
      )
    );
  }, [buildPolicyUpdateInput, policies, setPolicies, updatePolicy]);

  return {
    createPolicy,
    updatePolicy,
    deletePolicy,
    togglePolicy,
    updatePolicySchedule
  };
}
