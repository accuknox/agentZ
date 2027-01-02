import { constants } from "node:fs"
import {
  link,
  lstat,
  mkdir,
  open,
  readFile,
  readlink,
  realpath,
  rename,
  rm,
  stat,
  writeFile,
  type FileHandle,
} from "node:fs/promises"
import { basename, extname, join, resolve, sep } from "node:path"

/** A name that stays in its directory, is visible, and leaves room for a collision suffix. */
export function safeFileName(name: string) {
  const clean = basename(name.replaceAll("\\", "/"))
    .replace(/[\p{Cc}\p{Cf}]/gu, "")
    .trim()
    .replace(/^\.+/, "")
  const extension = extname(clean).length <= 16 ? extname(clean) : ""
  const stem = [...clean.slice(0, clean.length - extension.length)]
  while (Buffer.byteLength(stem.join("") + extension) > 200) stem.pop()
  return (stem.join("") || "download") + extension
}

const exists = (path: string) =>
  lstat(path).then(
    () => true,
    () => false
  )

async function publish(staged: string, directory: string, name: string, receipt: string) {
  const extension = extname(name)
  const stem = name.slice(0, name.length - extension.length)
  for (let copy = 0; copy < 1000; copy++) {
    const path = join(directory, copy ? `${stem} (${copy})${extension}` : name)
    if (await exists(path)) continue
    // Claim the name before it appears, so a retry after a crash finishes this copy instead of adding one.
    await writeFile(receipt + ".tmp", path)
    await rename(receipt + ".tmp", receipt)
    try {
      await link(staged, path)
    } catch (error) {
      if (error instanceof Error && "code" in error && error.code === "EEXIST") continue
      throw error
    }
    await rm(staged, { force: true })
    return path
  }
  throw new Error(`${directory} already holds 1000 copies of ${name}`)
}

/**
 * Saves a file into directory once, under a free version of its name, and never overwrites.
 * Only a complete file appears there. A retry after a lost reply or a restart returns the same path.
 */
export async function saveOnce(
  file: { id: string; name: string; size: number; directory: string; staging: string },
  content: () => Promise<AsyncIterable<Uint8Array>>,
  signal: AbortSignal
) {
  const name = safeFileName(file.name)
  const receipt = join(file.staging, file.id)
  const staged = receipt + ".partial"
  await Promise.all([
    mkdir(file.directory, { recursive: true }),
    mkdir(file.staging, { recursive: true, mode: 0o700 }),
  ])
  const claimed = await readFile(receipt, "utf8").catch(() => undefined)
  if (claimed !== undefined) {
    const [copy, published] = await Promise.all([
      stat(staged).catch(() => undefined),
      stat(claimed).catch(() => undefined),
    ])
    // Without a staged copy the file was published, and may since have been moved or deleted.
    if (!copy) return claimed
    if (published?.ino === copy.ino) {
      await rm(staged, { force: true })
      return claimed
    }
    return publish(staged, file.directory, name, receipt)
  }
  try {
    let received = 0
    const source = await content()
    async function* counted() {
      for await (const chunk of source) {
        received += chunk.byteLength
        if (received > file.size) throw new Error("The file is larger than the browser reported")
        yield chunk
      }
    }
    await writeFile(staged, counted(), { signal })
    if (received !== file.size) throw new Error("The file transfer ended early")
    return await publish(staged, file.directory, name, receipt)
  } catch (error) {
    if (!(await exists(receipt))) await rm(staged, { force: true })
    throw error
  }
}

export type Upload = { name: string; size: number; handle: FileHandle }

/**
 * Opens each file for upload and checks the file actually opened, so a path swapped after the check
 * cannot send something else. Close the handles when done.
 */
export async function openUploads(paths: string[], base: string, allowed: string[], limit: number) {
  const files: Upload[] = []
  const inside = (path: string) => allowed.some((root) => path.startsWith(root + sep))
  try {
    let total = 0
    for (const path of paths) {
      if (!inside(await realpath(resolve(base, path))))
        throw new Error("Upload file is outside the session's allowed directories")
      // Non-blocking, so a named pipe cannot stall the open.
      const handle = await open(resolve(base, path), constants.O_RDONLY | constants.O_NONBLOCK)
      const [opened, info] = await Promise.all([
        readlink(`/proc/self/fd/${handle.fd}`).catch(() => ""),
        handle.stat(),
      ])
      files.push({ name: basename(opened), size: info.size, handle })
      if (!inside(opened))
        throw new Error("Upload file is outside the session's allowed directories")
      total += info.size
      if (!info.isFile() || total > limit)
        throw new Error(
          `Uploads must be regular files totalling at most ${limit / 1024 / 1024} MiB`
        )
    }
    return files
  } catch (error) {
    await closeUploads(files)
    throw error
  }
}

export const closeUploads = (files: Upload[]) =>
  Promise.all(files.map(({ handle }) => handle.close().catch(() => {})))

/** Streams files as multipart/form-data, closing the handles once read. */
export function multipart(files: Upload[], boundary: string) {
  const parts = encodeParts(files, boundary)
  return new ReadableStream<Uint8Array>({
    async pull(controller) {
      const { done, value } = await parts.next()
      if (done) controller.close()
      else controller.enqueue(value)
    },
    async cancel() {
      await parts.return(undefined)
    },
  })
}

async function* encodeParts(files: Upload[], boundary: string) {
  const encoder = new TextEncoder()
  const hex = (c: string) => "%" + c.charCodeAt(0).toString(16).toUpperCase().padStart(2, "0")
  // Browsers escape a plain filename this way. Parsers that understand filename* prefer it.
  const disposition = (name: string) =>
    `form-data; name="files"; filename="${name.replace(/["\r\n]/g, hex)}"; filename*=UTF-8''${encodeURIComponent(name).replace(/['()*]/g, hex)}`
  try {
    for (const { name, handle } of files) {
      yield encoder.encode(
        `--${boundary}\r\nContent-Disposition: ${disposition(name)}\r\nContent-Type: application/octet-stream\r\n\r\n`
      )
      for await (const chunk of handle.createReadStream({ autoClose: false, start: 0 })) yield chunk
      yield encoder.encode("\r\n")
    }
    yield encoder.encode(`--${boundary}--\r\n`)
  } finally {
    await closeUploads(files)
  }
}
