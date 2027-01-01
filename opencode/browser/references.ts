export type References = {
  version: number
  revision?: number
  targets: Map<string, string>
}

type Ids = Record<string, unknown>

const marker = /(?<=\[|, )ref=(e\d+)(?=, |\])/g

/** Issues a versioned reference for each element the agent is about to see. */
export function renderReferences(visible: string, refs: References, ids?: Ids) {
  return visible.replace(marker, (match, ref: string) => {
    if (ids && !Object.hasOwn(ids, ref)) return match
    const key = `${refs.version}-${ref}`
    refs.targets.set(key, ref)
    return `ref=${key}`
  })
}

/** Forgets references to elements missing from a read of the whole page. */
export function prune(refs: References, ids: Ids) {
  for (const [key, ref] of refs.targets) if (!Object.hasOwn(ids, ref)) refs.targets.delete(key)
}

type Delta = {
  kind: "delta"
  changes: { op: "add" | "replace" | "remove"; ref: string }[]
  treeChange: { startLine: number; deleteCount: number; lines: string[] }
}

export type Snapshot = { revision: number } & (
  | { kind: "full"; tree: string; refs: Ids }
  | ({ baseRevision: number } & ({ kind: "unchanged" } | Delta))
)

export function renderChanges(view: Exclude<Snapshot, { kind: "full" }>, refs: References) {
  if (view.kind === "unchanged") return "Page unchanged."
  const { startLine, deleteCount, lines } = view.treeChange
  for (const { op, ref } of view.changes) {
    if (op === "remove") refs.targets.delete(refs.version + "-" + ref.slice(1))
  }
  const text = renderReferences(shortenData(lines.join("\n")), refs)
  return `Page changed at line ${startLine + 1}. Replaced ${deleteCount} lines with ${lines.length}.\n${text}`
}

export function shortenData(tree: string) {
  return tree.replace(/data:[^\s"'<>]+/g, "data:")
}

const indent = (line: string) => line.length - line.trimStart().length

/** Keeps matching lines, their ancestors and, for a specific search, their neighbours. */
export function findText(tree: string, text: string) {
  const lines = tree.split("\n")
  const needle = text.toLowerCase()
  const matches = lines.flatMap((line, i) => (line.toLowerCase().includes(needle) ? [i] : []))
  const reach = matches.length > 20 ? 0 : 4
  const kept = new Set<number>()
  for (const match of matches) {
    for (let i = Math.max(0, match - reach); i <= match + reach && i < lines.length; i++)
      kept.add(i)
    let depth = indent(lines[match])
    for (let i = match - 1; i >= 0 && depth > 0; i--) {
      if (indent(lines[i]) >= depth) continue
      depth = indent(lines[i])
      kept.add(i)
    }
  }
  let previous = -1
  return [...kept]
    .sort((a, b) => a - b)
    .flatMap((i) => {
      const gap = previous >= 0 && i > previous + 1 && reach > 0
      previous = i
      return gap ? ["…", lines[i]] : [lines[i]]
    })
    .join("\n")
}
