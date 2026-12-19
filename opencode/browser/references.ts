export type References = {
  version: number
  snapshot: number
  targets: Map<string, string>
}

export function renderReferences(
  tree: string,
  visible: string,
  snapshot: number,
  ids?: Set<string>,
  previous?: References
) {
  // Navigation in a nested frame can reuse element IDs in a new document.
  if (previous?.snapshot !== snapshot - 1) previous = undefined
  const version = previous?.version ?? snapshot
  const targets = new Map<string, string>()
  const marker = /\[ref=([^\]]+)\]/g
  // A search or continuation only shows part of the current tree.
  if (previous) {
    for (const [, ref] of tree.matchAll(marker)) {
      const key = `${version}-${ref}`
      if (previous.targets.has(key) && (!ids || ids.has(ref))) targets.set(key, ref)
    }
  }
  const text = visible.replace(marker, (_, ref: string) => {
    if (ids && !ids.has(ref)) return ""
    const key = `${version}-${ref}`
    targets.set(key, ref)
    return `[ref=${key}]`
  })
  return { text, refs: { version, snapshot, targets } }
}
