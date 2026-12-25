/** Tasks page narrowed to the tasks a policy generated. */
export function policyRelatedTasksHref(policyId: number): string {
  return `/app/tasks?policyId=${policyId}`;
}
