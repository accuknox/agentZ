export type References = {
  version: number
  revision?: number
  targets: Map<string, string>
}

const marker = /(?<=\[|, )ref=(e\d+)(?=, |\])/g

export function renderReferences(
  visible: string,
  snapshot: number,
  ids: Record<string, unknown>,
  previous?: References
) {
  const refs: References = { version: previous?.version ?? snapshot, targets: new Map() }
  // A search or continuation only shows part of the current tree.
  if (previous) {
    for (const [key, ref] of previous.targets) {
      if (Object.hasOwn(ids, ref)) refs.targets.set(key, ref)
    }
  }
  return { text: issue(visible, refs, ids), refs }
}

function issue(visible: string, refs: References, ids?: Record<string, unknown>) {
  return visible.replace(marker, (match, ref: string) => {
    if (ids && !Object.hasOwn(ids, ref)) return match
    const key = `${refs.version}-${ref}`
    refs.targets.set(key, ref)
    return `ref=${key}`
  })
}

type Delta = {
  kind: "delta"
  changes: { op: "add" | "replace" | "remove"; ref: string }[]
  treeChange: { startLine: number; deleteCount: number; lines: string[] }
}

export type Snapshot = { revision: number } & (
  | { kind: "full"; tree: string; refs: Record<string, unknown> }
  | ({ baseRevision: number } & ({ kind: "unchanged" } | Delta))
)

export function renderChanges(view: Exclude<Snapshot, { kind: "full" }>, refs: References) {
  refs.revision = view.revision
  if (view.kind === "unchanged") return "Page unchanged."
  const { startLine, deleteCount, lines } = view.treeChange
  for (const { op, ref } of view.changes) {
    if (op === "remove") refs.targets.delete(refs.version + "-" + ref.slice(1))
  }
  const visible = lines.join("\n").replace(/data:[^\s"'<>]+/g, "data:")
  const text = issue(visible, refs)
  return `Page changed at line ${startLine + 1}. Replaced ${deleteCount} lines with ${lines.length}.\n${text}`
}
