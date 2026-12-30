import { cn } from "@/lib/utils";

const TAIL_COLUMNS = 12;

/**
 * File name that gives up its middle, never its ending, when space runs out. The full name stays in `title`.
 * Names no wider than `columns` (a CJK character counts as two) render as plain text.
 */
export function AssetName({ name, columns = 32, stacked = false, className }: {
  name: string;
  columns?: number;
  /** Puts the ending on its own line, for tiles. */
  stacked?: boolean;
  className?: string;
}) {
  const [head, tail] = splitName(name, columns);
  if (tail === "") {
    return (
      <span className={cn("min-w-0", stacked ? "line-clamp-2 break-all" : "truncate", className)} title={name}>
        {name}
      </span>
    );
  }
  return (
    <span className={cn("flex min-w-0", stacked && "flex-col", className)} title={name}>
      <span className={stacked ? "line-clamp-1 break-all" : "min-w-0 truncate whitespace-pre"}>{head}</span>
      <span className="shrink-0 whitespace-pre">{tail}</span>
    </span>
  );
}

function splitName(name: string, columns: number): [head: string, tail: string] {
  const characters = Array.from(name);
  let width = 0;
  let tailStart = characters.length;
  for (let index = characters.length - 1; index >= 0; index -= 1) {
    width += (characters[index].codePointAt(0) ?? 0) > 0x2e7f ? 2 : 1;
    if (width <= TAIL_COLUMNS) tailStart = index;
    if (width > columns) {
      return [characters.slice(0, tailStart).join(""), characters.slice(tailStart).join("")];
    }
  }
  return [name, ""];
}
