import { getMultipartBoundary, parseMultipartStream } from "@remix-run/multipart-parser/future"
import { createReadStream } from "node:fs"
import { pipeline } from "node:stream/promises"
import { createServer, type IncomingMessage } from "node:http"
import { timingSafeEqual, randomUUID } from "node:crypto"
import { readFile, mkdir, rm, writeFile } from "node:fs/promises"
import { basename, join } from "node:path"
import { WebSocketServer } from "ws"
import { z } from "zod"
import { zBrowserRequest } from "../config/lib/gateway/client/zod.gen"
import { attachDriver } from "./agent-browser"
import {
  type Tab,
  tabs,
  artifacts,
  maxFileBytes,
  scratch,
  operate,
  result,
  upload,
  connectViewer,
  shutdown,
} from "./browser"

const port = 4098
const agentTokenPath = process.env.BROWSER_TOKEN_PATH ?? "/var/run/agentz/browser/token"
const gatewayTokenPath =
  process.env.BROWSER_GATEWAY_TOKEN_PATH ?? "/var/run/agentz/browser/gateway-token"

async function credentials() {
  // Read projected Secret files again after kubelet replaces the projection.
  const [agent, gateway] = await Promise.all([readFile(agentTokenPath), readFile(gatewayTokenPath)])
  if (!agent.length || !gateway.length || agent.equals(gateway))
    throw new Error("Browser credentials are missing or invalid")
  return { agent, gateway }
}

function authorized(header = "", host = "", token: Buffer) {
  let hostname: string
  try {
    hostname = new URL(`http://${host}`).hostname
  } catch {
    return false
  }
  if (!["127.0.0.1", "localhost", "[::1]", process.env.BROWSER_HOST].includes(hostname))
    return false
  if (!header.startsWith("Bearer ")) return false
  const supplied = Buffer.from(header.slice("Bearer ".length))
  return supplied.length === token.length && timingSafeEqual(supplied, token)
}

async function transferFiles(req: IncomingMessage, url: URL, tab: Tab, signal: AbortSignal) {
  signal.throwIfAborted()
  const directory = join(scratch, randomUUID())
  const paths: string[] = []
  let total = 0
  async function save(name: string, source: AsyncIterable<Uint8Array>) {
    const folder = join(directory, String(paths.length))
    await mkdir(folder, { recursive: true })
    const path = join(folder, basename(name))
    async function* bounded() {
      for await (const chunk of source) {
        total += chunk.byteLength
        if (total > maxFileBytes) throw new Error("Uploads must total at most 90 MiB")
        yield chunk
      }
    }
    await writeFile(path, bounded(), { flag: "wx", signal })
    paths.push(path)
  }
  try {
    const contentType = req.headers["content-type"] ?? ""
    if (contentType.startsWith("multipart/form-data")) {
      const boundary = getMultipartBoundary(contentType)
      if (!boundary) throw new Error("Missing multipart boundary")
      const parts = parseMultipartStream(ReadableStream.from(req), {
        boundary,
        maxParts: 20,
        maxFileSize: maxFileBytes,
        maxTotalSize: maxFileBytes,
      })
      for await (const part of parts) {
        if (!part.filename) throw new Error("Upload fields must be files")
        await save(part.filename, part)
      }
    } else await save(url.searchParams.get("name") ?? "upload", req)
    if (!paths.length) throw new Error("Select at least one file")
    await upload(tab, paths, url.searchParams.get("locator") ?? undefined, signal)
    if (tab.closed) throw new Error("Tab closed")
    tab.uploads.push(directory)
  } catch (error) {
    await rm(directory, { force: true, recursive: true })
    throw error
  }
}

async function readAction(req: IncomingMessage) {
  const chunks: Buffer[] = []
  let bytes = 0
  for await (const chunk of req) {
    bytes += chunk.length
    if (bytes > 1024 * 1024) throw new Error("Browser request is too large")
    chunks.push(chunk)
  }
  return zBrowserRequest.parse(JSON.parse(Buffer.concat(chunks, bytes).toString()))
}

// Retain no page content or input. A missing receipt after restart is an unknown outcome.
const receipts = new Map<string, boolean>()
const sockets = new WebSocketServer({ noServer: true, maxPayload: 128 * 1024 })
const server = createServer(async (req, res) => {
  const abort = new AbortController()
  res.once("close", () => {
    if (!res.writableEnded) abort.abort()
  })
  try {
    const loopback = req.socket.remoteAddress === "127.0.0.1"
    const { agent: agentToken, gateway: gatewayToken } = await credentials()
    if (req.url === "/health" && loopback) {
      res.end("ok")
      return
    }
    const { authorization, host, origin } = req.headers
    const viewer = req.headers["x-browser-viewer"]
    const gateway = authorized(authorization, host, gatewayToken)
    const agent = loopback && viewer === undefined && authorized(authorization, host, agentToken)
    if (origin || !(agent || (gateway && viewer))) {
      res.writeHead(401).end()
      return
    }
    const url = new URL(req.url ?? "/", "http://browser")
    const session = url.searchParams.get("session")
    if (!session || session.length > 128) throw new Error("Session is required")
    const caller = req.headers["x-browser-caller"] ?? session
    if (Array.isArray(caller)) throw new Error("Invalid caller")
    if (Array.isArray(viewer)) throw new Error("Invalid viewer")
    const operationId = agent ? req.headers["x-browser-operation"] : undefined
    const receipt = operationId && JSON.stringify([session, caller, z.uuid().parse(operationId)])
    if (receipt && req.method === "GET") {
      res.writeHead(receipts.get(receipt) ? 204 : 404).end()
      return
    }
    const input = req.method === "POST" ? await readAction(req) : undefined
    const id = url.searchParams.get("artifact")
    if (agent && tabs.values().some((tab) => tab.session === session && tab.control.viewer))
      throw new Error(
        "Browser paused for human input. Wait for the user to return control, then inspect the page."
      )
    if (req.method === "GET" && id) {
      const file = artifacts.get(id)
      if (!file || file.session !== session) {
        res.writeHead(404).end()
        return
      }
      res.setHeader("Content-Type", file.info.mimeType)
      res.setHeader(
        "Content-Disposition",
        `attachment; filename*=UTF-8''${encodeURIComponent(file.info.fileName)}`
      )
      res.setHeader("Content-Length", file.info.sizeBytes)
      await pipeline(createReadStream(file.path), res)
      return
    }
    if (receipt) {
      if (receipts.has(receipt))
        throw new Error("Action already submitted. Check the page before continuing.")
      if (receipts.size >= 512) {
        const oldest = receipts.keys().next()
        if (!oldest.done) receipts.delete(oldest.value)
      }
      receipts.set(receipt, false)
    }
    if (req.method === "PUT") {
      const tab = tabs.get(url.searchParams.get("tabId") ?? "")
      if (!tab || tab.session !== session) throw new Error("Tab not found")
      if (!viewer && tab.caller !== caller)
        throw new Error("This tab belongs to another caller session")
      if (viewer && tab.control.viewer !== viewer) throw new Error("Take control before uploading")
      await tab.control.run(
        viewer ?? null,
        () => transferFiles(req, url, tab, abort.signal),
        Infinity,
        tab.id
      )
      if (receipt && receipts.has(receipt)) receipts.set(receipt, true)
      res.writeHead(204).end()
      return
    }
    if (!input) {
      res.setHeader("Content-Type", "application/json")
      res.end(JSON.stringify(result(session, caller)))
      return
    }
    const response = await operate(session, input, viewer ?? null, abort.signal, caller)
    if (receipt && receipts.has(receipt)) receipts.set(receipt, true)
    res.setHeader("Content-Type", "application/json")
    res.end(JSON.stringify(response))
  } catch (error) {
    if (res.destroyed || res.headersSent) return
    res.writeHead(409, { "Content-Type": "application/json" })
    res.end(
      JSON.stringify({
        code: "browser_error",
        message: error instanceof Error ? error.message : "Browser operation failed",
      })
    )
  }
})
server.on("upgrade", async (req, socket, head) => {
  if (attachDriver(req, socket, head)) return
  const { authorization, host, origin } = req.headers
  const onError = () => socket.destroy()
  socket.on("error", onError)
  const tokens = await credentials().catch(() => null)
  socket.off("error", onError)
  if (socket.destroyed) return
  if (origin || !tokens || !authorized(authorization, host, tokens.gateway)) {
    socket.end("HTTP/1.1 403 Forbidden\r\nConnection: close\r\nContent-Length: 0\r\n\r\n")
    return
  }
  const url = new URL(req.url ?? "/", "http://browser")
  const tab = tabs.get(url.searchParams.get("tabId") ?? "")
  const viewer = req.headers["x-browser-viewer"]
  if (!tab || tab.session !== url.searchParams.get("session") || !viewer || Array.isArray(viewer)) {
    socket.end("HTTP/1.1 404 Not Found\r\nConnection: close\r\nContent-Length: 0\r\n\r\n")
    return
  }
  sockets.handleUpgrade(
    req,
    socket,
    head,
    (ws) => void connectViewer(tab, viewer, ws).catch(() => ws.close())
  )
})

for (const signal of ["SIGINT", "SIGTERM"] as const)
  process.on(signal, () => {
    server.close()
    void shutdown().finally(() => process.exit())
  })
await credentials()
server.listen(port, "0.0.0.0", () => console.log(`Browser worker ready on ${port}`))
