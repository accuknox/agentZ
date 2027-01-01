import { randomUUID } from "node:crypto"
import { copyFile, mkdir, readdir, readFile, rename, rm, stat, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { z } from "zod"
import { zBrowserArtifact } from "../config/lib/gateway/client/zod.gen"
import type { BrowserArtifact } from "../config/lib/gateway/client/types.gen"

const zSaved = z.object({
  session: z.string(),
  /** Only this user may read a file from their private work. */
  user: z.string().optional(),
  expires: z.number(),
  info: zBrowserArtifact,
})
export type Artifact = z.infer<typeof zSaved> & { path: string }

/**
 * Downloads, recordings and screenshots, kept on the agent's volume so they survive a restart
 * until they expire, their conversation is deleted or newer files need the space.
 */
export class Artifacts extends Map<string, Artifact> {
  bytes = 0

  constructor(
    readonly directory: string,
    readonly maxBytes = 256 * 1024 * 1024,
    readonly maxCount = 100,
    readonly ttl = 7 * 24 * 60 * 60 * 1000
  ) {
    super()
  }

  async load() {
    await mkdir(this.directory, { recursive: true, mode: 0o700 })
    const names = await readdir(this.directory)
    const saved: Artifact[] = []
    for (const name of names) {
      if (!name.endsWith(".json")) continue
      const path = join(this.directory, name.slice(0, -".json".length))
      const [entry, size] = await Promise.all([
        readFile(join(this.directory, name), "utf8")
          .then((text) => zSaved.parse(JSON.parse(text)))
          .catch(() => undefined),
        stat(path).then(
          (info) => info.size,
          () => -1
        ),
      ])
      if (entry && join(this.directory, entry.info.id) === path && size === entry.info.sizeBytes)
        saved.push({ ...entry, path })
    }
    saved.sort((a, b) => a.expires - b.expires)
    for (const entry of saved) this.insert(entry)
    const kept = (name: string) => this.has(name) || this.has(name.slice(0, -".json".length))
    await Promise.all(
      names
        .filter((name) => !kept(name))
        .map((name) => rm(join(this.directory, name), { force: true }))
    )
    await this.prune()
  }

  /** Takes ownership of file and stores it. */
  async add(
    file: string,
    owner: { session: string; user?: string },
    details: Omit<BrowserArtifact, "id" | "url">
  ) {
    const id = randomUUID()
    const entry: Artifact = {
      ...owner,
      path: file,
      expires: Date.now() + this.ttl,
      info: { ...details, id, url: `?artifact=${id}` },
    }
    this.insert(entry)
    await Promise.all([this.persist(entry), this.prune()])
    return entry.info
  }

  async drop(id: string) {
    const entry = this.get(id)
    if (!entry) return
    this.delete(id)
    this.bytes -= entry.info.sizeBytes
    await this.remove(entry)
  }

  /** Removes expired files, then the oldest until the store fits its limits. */
  async prune() {
    const dropping: Promise<void>[] = []
    for (const [id, entry] of this)
      if (entry.expires <= Date.now() || this.size > this.maxCount || this.bytes > this.maxBytes)
        dropping.push(this.drop(id))
    await Promise.all(dropping)
  }

  private insert(entry: Artifact) {
    this.set(entry.info.id, entry)
    this.bytes += entry.info.sizeBytes
  }

  private async persist(entry: Artifact) {
    const path = join(this.directory, entry.info.id)
    const staged = entry.path
    try {
      await rename(staged, path).catch(() => copyFile(staged, path))
      entry.path = path
      await rm(staged, { force: true })
      const { session, user, expires, info } = entry
      await writeFile(path + ".tmp", JSON.stringify({ session, user, expires, info }))
      await rename(path + ".tmp", path + ".json")
    } catch (error) {
      console.error("Browser file is kept only until the worker restarts", error)
    }
    // Deleted while it was being stored.
    if (this.get(entry.info.id) !== entry) await this.remove({ ...entry, path })
  }

  private async remove({ path }: Artifact) {
    await Promise.all([
      rm(path, { force: true }),
      rm(path + ".json", { force: true }),
      rm(path + ".tmp", { force: true }),
    ])
  }
}
