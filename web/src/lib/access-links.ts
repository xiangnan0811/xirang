export function accessId(params: URLSearchParams, name: string): number | null {
  const values = params.getAll(name);
  if (values.length !== 1 || !/^[1-9]\d*$/.test(values[0])) return null;
  const id = Number(values[0]);
  return Number.isSafeInteger(id) ? id : null;
}

export function nodeAccessLink(nodeId: number, taskId: number | null): string {
  return `/app/nodes?nodeId=${nodeId}${taskId ? `&returnTask=${taskId}` : ""}`;
}

export function keyAccessLink(key: string, nodeId?: number, taskId?: number | null): string | null {
  const id = /^key-([1-9]\d*)$/.exec(key)?.[1];
  if (!id || !Number.isSafeInteger(Number(id))) return null;
  const params = new URLSearchParams({ keyId: id });
  if (nodeId) params.set("returnNode", String(nodeId));
  if (taskId) params.set("returnTask", String(taskId));
  return `/app/ssh-keys?${params}`;
}
