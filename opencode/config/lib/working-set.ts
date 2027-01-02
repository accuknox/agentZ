/** Exclude inactive file cache that the kernel can reclaim under pressure. */
export function workingSet(current: string, stat: string) {
  const cache = /^inactive_file (\d+)$/m.exec(stat)
  const bytes = Number(current)
  if (!cache || !current.trim() || !Number.isSafeInteger(bytes) || bytes < 0) return
  return Math.max(0, bytes - Number(cache[1]))
}
