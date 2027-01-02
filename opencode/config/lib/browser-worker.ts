import { buffer } from "node:stream/consumers"
import { pipeline } from "node:stream/promises"
import { request, type IncomingMessage, type RequestOptions } from "node:http"
import { readFile } from "node:fs/promises"
import { join } from "node:path"
import { zBrowserResult, zError } from "./gateway/client/zod.gen"
import type { BrowserArtifact, BrowserRequest, BrowserResult } from "./gateway/client/types.gen"
import { saveOnce } from "./browser-files"
import { workingSet } from "./working-set"

export const home = "/home/agentz"
export const coding = process.env.AGENTZ_WORKSPACE_TYPE === "coding"

const readOperations: BrowserRequest["operation"][] = ["status", "waitFor"]
const observedOperations: BrowserRequest["operation"][] = [
  "open",
  "waitFor",
  "dialog",
  "click",
  "select",
  "press",
  "history",
  "reload",
  "check",
  "uncheck",
]
const timeouts: { [operation in BrowserRequest["operation"]]?: number } = {
  open: 30000,
  history: 30000,
  reload: 30000,
  login: 60000,
}

export type Session = {
  id: string
  /** The conversation, which shares its tabs with its sub-agents. */
  root: string
  directory: string
  workflowRun: boolean
  /** Where each downloaded file was saved, by its ID. */
  exported: Map<string, string>
}

/** A call whose effect is unknown. Look at the page instead of sending it again. */
export class Interrupted extends Error {}

/** Someone is using the browser privately. */
export class Paused extends Interrupted {}

type Upload = { bytes: ReadableStream<Uint8Array>; contentType: string }

/** The browser container beside this agent, which drives the pages. */
export class BrowserWorker {
  private lastRequest = 0

  constructor(
    private readonly url: string,
    private readonly tokenPath: string
  ) {}

  /** Runs one action. Repeating its id never repeats the action. */
  async send(session: Session, input: BrowserRequest, signal: AbortSignal, id?: string) {
    const bytes = await this.call(session, input, signal, undefined, id)
    try {
      return zBrowserResult.parse(JSON.parse(bytes.toString()))
    } catch (cause) {
      throw new Error(
        "Browser returned invalid output. The operation may have completed. Inspect browser state before retrying.",
        { cause }
      )
    }
  }

  async upload(session: Session, input: BrowserRequest, file: Upload, signal: AbortSignal) {
    await this.call(session, input, signal, file)
  }

  /** Saves a file from the browser where the agent can use it, and returns its path. */
  async save(session: Session, artifact: BrowserArtifact, signal: AbortSignal) {
    const saved = session.exported.get(artifact.id)
    if (saved) return saved
    // Coding downloads stay out of every checkout, with the conversation's attachments.
    const attachments = join(home, ".agentz", "attachments", session.root, "downloads")
    const file = {
      id: artifact.id,
      name: artifact.fileName,
      size: artifact.sizeBytes,
      directory: coding ? attachments : join(home, "Downloads"),
      staging: join(home, ".agentz", "browser", session.root),
    }
    const content = async () => {
      const query = new URLSearchParams({ session: session.root, artifact: artifact.id })
      const response = await this.request(query, { signal })
      if (response.statusCode === 200) return response
      response.resume()
      throw new Error("Browser artifact unavailable")
    }
    const path = await saveOnce(file, content, signal)
    session.exported.set(artifact.id, path)
    return path
  }

  /**
   * Keeps the worker's reading of this container's memory current, since people can open pages
   * without the agent calling a tool.
   */
  reportMemory() {
    const timer = setInterval(() => {
      if (Date.now() - this.lastRequest < 4000) return
      const signal = AbortSignal.timeout(2000)
      void this.request(new URLSearchParams(), { method: "HEAD", signal })
        .then((response) => response.resume())
        .catch(() => {})
    }, 5000).unref()
    return () => clearInterval(timer)
  }

  private async call(
    session: Session,
    input: BrowserRequest,
    signal: AbortSignal,
    file?: Upload,
    id: string = crypto.randomUUID()
  ) {
    signal.throwIfAborted()
    const { operation, tabId, locator } = input
    const query = new URLSearchParams({ session: session.root })
    if (file && tabId) query.set("tabId", tabId)
    if (file && locator) query.set("locator", locator)
    const read = readOperations.includes(operation) || (operation === "snapshot" && !input.save)
    const caller = { "x-browser-caller": session.id }
    const receipt = { ...caller, "x-browser-operation": id }
    const timeoutMs = input.timeoutMs ?? timeouts[operation]
    const timeout = timeoutMs ?? (operation === "recordingStop" ? 120000 : 15000)
    const deadline = AbortSignal.any([signal, AbortSignal.timeout(timeout + (file ? 60000 : 5000))])
    const observe = input.observe ?? observedOperations.includes(operation)
    const json = Buffer.from(JSON.stringify({ ...input, observe, timeoutMs }))
    const attempt = async () => {
      const response = await this.request(
        query,
        {
          method: file ? "PUT" : "POST",
          // Avoid racing the idle socket timeout on operations we cannot replay.
          agent: read ? undefined : false,
          signal: deadline,
          headers: {
            ...(read ? caller : receipt),
            "content-type": file?.contentType ?? "application/json",
            ...(!file && { "content-length": json.length }),
          },
        },
        file?.bytes ?? json
      )
      return { status: response.statusCode ?? 500, bytes: await buffer(response) }
    }
    const { status, bytes } = await attempt().catch(async (cause) => {
      signal.throwIfAborted()
      if (!read) throw await this.reconcile(query, receipt, signal, cause)
      return attempt().catch((error) => {
        signal.throwIfAborted()
        throw new Interrupted("Browser connection interrupted.", { cause: error })
      })
    })
    if (status < 400) return bytes
    if (status === 423)
      throw new Paused(
        "Someone used the browser and returned it, so this action stopped. Continue from the current page, and do not repeat anything that already took effect."
      )
    let message = `Browser request failed (HTTP ${status})`
    try {
      message = zError.parse(JSON.parse(bytes.toString())).message
    } catch {
      // Failures before the worker can have an empty response.
    }
    throw new Error(message)
  }

  /** Asks whether an action whose reply was lost had completed. */
  private async reconcile(
    query: URLSearchParams,
    headers: Record<string, string>,
    signal: AbortSignal,
    cause: unknown
  ) {
    const response = await this.request(query, {
      method: "GET",
      headers,
      signal: AbortSignal.any([signal, AbortSignal.timeout(2000)]),
    }).catch(() => undefined)
    response?.resume()
    signal.throwIfAborted()
    return new Interrupted(
      response?.statusCode === 204
        ? "The action completed but its reply was lost. Do not repeat it."
        : "The browser connection dropped, so the action may have completed. Verify its outcome on the site before doing anything else. If you cannot tell, stop and explain instead of repeating it.",
      { cause }
    )
  }

  private async request(
    query: URLSearchParams,
    options: RequestOptions & { headers?: Record<string, string | number> },
    body?: Buffer | ReadableStream<Uint8Array>
  ) {
    const [token, memory] = await Promise.all([
      readFile(this.tokenPath, "utf8"),
      readMemory().catch(() => undefined),
    ])
    this.lastRequest = Date.now()
    const headers = {
      authorization: `Bearer ${token}`,
      ...(memory !== undefined && { "x-browser-memory": memory }),
      ...options.headers,
    }
    return new Promise<IncomingMessage>((resolve, reject) => {
      const url = new URL(`?${query}`, this.url)
      const sent = request(url, { ...options, headers }, resolve).on("error", reject)
      if (body instanceof ReadableStream) void pipeline(body, sent).catch(reject)
      else sent.end(body)
    })
  }
}

async function readMemory() {
  const [current, stat] = await Promise.all([
    readFile("/sys/fs/cgroup/memory.current", "utf8"),
    readFile("/sys/fs/cgroup/memory.stat", "utf8"),
  ])
  return workingSet(current, stat)
}

/** The given tab, or the caller's own when it names none. */
export function findTab({ tabs }: BrowserResult, tabId?: string) {
  return tabs.find((tab) => (tabId ? tab.id === tabId : tab.ownedByCaller))
}
