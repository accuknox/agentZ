import { createHash } from "node:crypto"
import { open, realpath } from "node:fs/promises"
import { dirname, join, relative, resolve, sep } from "node:path"
import type { Plugin } from "@opencode/plugin"
import type { Info, ToolContext } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import {
  agentName,
  gatewayError,
  publishDashboardData,
  zDashboardName,
  zDashboardWidgetName,
  zPublishDashboardDataRequest,
} from "../lib/gateway"
import { ask } from "../lib/permission"

const maxFileBytes = 8 * 1024 * 1024
const agentHome = process.env.AGENTZ_HOME ?? "/home/agentz"

const inlineRecords = zPublishDashboardDataRequest.shape.records.describe(
  "Publish 1-100 small records inline when they are already in context."
)

const recordInput = z.union([
  inlineRecords,
  z
    .object({
      json_file: z
        .string()
        .min(1)
        .describe(
          "Path under the agent home directory to a UTF-8 JSON array of 1-100 records, up to 8 MiB. Relative paths resolve from the session directory. The gateway request-byte limit still applies."
        ),
    })
    .strict()
    .describe(
      "Use a JSON file when records already exist on disk or would waste model context. Do not read the file merely to copy its records into this call."
    ),
])

const input = z
  .object({
    dashboard_name: zDashboardName,
    widget_name: zDashboardWidgetName,
    data_revision: zPublishDashboardDataRequest.shape.data_revision,
    records: recordInput,
  })
  .strict()

/** Reads and validates the records of a json_file the session may read. */
async function readRecords(ctx: Plugin.Context, context: ToolContext, jsonFile: string) {
  const directory = ctx.location.directory
  const worktree = ctx.location.project.directory
  const unreadable = (message: string): never => {
    context.signal.throwIfAborted()
    throw new Error(`records.json_file: ${message}`)
  }
  const [homePath, path, directoryPath, worktreePath] = await Promise.all([
    realpath(agentHome),
    realpath(resolve(directory, jsonFile)),
    realpath(directory),
    realpath(worktree),
  ]).catch(() => unreadable("file does not exist or is not accessible."))

  const withinHome = relative(homePath, path)
  if (withinHome === "" || withinHome === ".." || withinHome.startsWith(`..${sep}`)) {
    throw new Error("records.json_file: file must be below the agent home directory.")
  }

  const fromDirectory = relative(directoryPath, path)
  const fromWorktree = relative(worktreePath, path)
  const outsideDirectory = fromDirectory === ".." || fromDirectory.startsWith(`..${sep}`)
  const outsideWorktree =
    worktreePath === "/" || fromWorktree === ".." || fromWorktree.startsWith(`..${sep}`)
  if (outsideDirectory && outsideWorktree) {
    const parentDir = dirname(path)
    const pattern = join(parentDir, "*").replaceAll("\\", "/")
    await ask(ctx, context, {
      action: "external_directory",
      resources: [pattern],
      save: [pattern],
      metadata: { filepath: path, parentDir },
    })
  }

  await ask(ctx, context, {
    action: "read",
    resources: [relative(worktree, path)],
    save: ["*"],
  })

  const file = await open(path, "r").catch(() => unreadable("file could not be read."))
  let bytes: Buffer
  try {
    const info = await file.stat().catch(() => unreadable("file could not be read."))
    if (!info.isFile()) {
      throw new Error("records.json_file: path is not a regular file.")
    }
    if (info.size > maxFileBytes) {
      throw new Error("records.json_file: file exceeds 8 MiB.")
    }
    bytes = await file
      .readFile({ signal: context.signal })
      .catch(() => unreadable("file could not be read."))
  } finally {
    await file.close()
  }
  if (bytes.byteLength > maxFileBytes) {
    throw new Error("records.json_file: file exceeds 8 MiB.")
  }

  let contents: string
  try {
    contents = new TextDecoder("utf-8", { fatal: true }).decode(bytes)
  } catch {
    throw new Error("records.json_file: file is not valid UTF-8.")
  }

  let value: unknown
  try {
    value = JSON.parse(contents)
  } catch {
    throw new Error("records.json_file: file is not valid JSON.")
  }

  const result = inlineRecords.safeParse(value)
  if (!result.success) {
    throw new Error(
      result.error.issues
        .map((issue) => `${["records", ...issue.path].join(".")}: ${issue.message}`)
        .join("\n")
    )
  }
  return result.data
}

export default (ctx: Plugin.Context) =>
  ({
    name: "publish_dashboard_data",
    description: `Publish one precomputed widget update. Read the dashboard first and copy the widget's current data_revision. Pass a few records inline. Pass records already on disk, or too many to keep in context, as {"json_file":"path"} without reading the file first. Each call takes 1-100 records within the gateway's request-byte limit. Every record of a temporal widget needs recorded_at, and records of a latest widget must omit it.`,
    input,
    options: { codemode: false },
    async execute({ dashboard_name, widget_name, data_revision, records }, context) {
      await context.progress({ title: `Publish ${widget_name}` })
      const body = {
        data_revision,
        records: Array.isArray(records)
          ? records
          : await readRecords(ctx, context, records.json_file),
      }
      const key = createHash("sha256")
        .update(JSON.stringify({ dashboard_name, widget_name, ...body }))
        .digest("hex")
      const result = await publishDashboardData({
        path: { agentName: agentName(), dashboardName: dashboard_name, widgetName: widget_name },
        headers: { "Idempotency-Key": `${context.messageID}:${key}` },
        body,
        signal: context.signal,
        throwOnError: false,
      })
      if (!result.data) {
        throw gatewayError(`Publishing to ${dashboard_name}/${widget_name}`, result.error)
      }
      const { replayed, accepted_records, received_at } = result.data
      return {
        content: `${replayed ? "Replayed" : "Accepted"} ${accepted_records} records for ${widget_name} at ${received_at}.`,
      }
    },
  }) satisfies Info<typeof input>
