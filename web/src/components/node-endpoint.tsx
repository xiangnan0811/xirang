import { formatNodeEndpoint } from "@/lib/node-form";

/** Address that may wrap inside a long host but never inside the port. */
export function NodeEndpoint({ host, port }: { host: string; port: number }) {
  const portText = `:${port}`;
  return (
    <span className="[overflow-wrap:anywhere]">
      {formatNodeEndpoint({ host, port }).slice(0, -portText.length)}
      <span className="whitespace-nowrap">{portText}</span>
    </span>
  );
}
