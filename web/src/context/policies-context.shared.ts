import { createContext } from "react";
import type { NewPolicyInput, PolicyRecord } from "@/types/domain";

export interface PoliciesContextValue {
  policies: PolicyRecord[];
  policiesLoading: boolean;
  policiesError: string | null;
  policiesLoaded: boolean;
  refreshPolicies: () => Promise<void>;
  /** Resolves to the ID of the created policy. */
  createPolicy: (input: NewPolicyInput) => Promise<number>;
  updatePolicy: (policyId: number, input: NewPolicyInput) => Promise<void>;
  deletePolicy: (policyId: number) => Promise<void>;
  togglePolicy: (policyId: number) => Promise<void>;
  updatePolicySchedule: (
    policyId: number,
    cron: string,
    naturalLanguage: string
  ) => Promise<void>;
};

export const PoliciesContext = createContext<PoliciesContextValue | null>(null);
