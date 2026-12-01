import { openAsBlob } from "node:fs"
import { stat } from "node:fs/promises"
import { relative, resolve } from "node:path"
import type { Plugin } from "@opencode/plugin"
import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import { createArtifactUpload, gatewayError, zStepFileName } from "../lib/gateway"
import { ask } from "../lib/permission"
import { runRequest } from "../lib/workflow"

const input = z.object({
  path: z
    .string()
    .min(1)
    .describe(
      "Local file to upload, at most 5 GiB. Relative paths resolve from the session directory. Archive a directory first."
    ),
  name: zStepFileName.describe(
    "Name of the upload. Uploading the same name again replaces the earlier file."
  ),
})

export default (ctx: Plugin.Context) =>
  ({
    name: "artifact_put",
    description:
      'Upload a local file straight to this workflow run\'s storage so steps can read it: give a step the input {"name": ..., "from": {"upload": <name>}}.',
    input,
    options: { codemode: false },
    async execute({ path, name }, context) {
      const run = await runRequest(ctx, context)
      const source = resolve(ctx.location.directory, path)
      await ask(ctx, context, {
        action: "read",
        resources: [relative(ctx.location.project.directory, source)],
      })
      const file = await stat(source).catch(() => undefined)
      if (!file?.isFile()) {
        throw new Error(`${path} is not a file. Archive a directory before uploading it.`)
      }
      await context.progress({ title: `Upload ${name}`, workflowrun_name: run.path.runName })
      const result = await createArtifactUpload({
        ...run,
        body: { name, size: file.size },
        throwOnError: false,
      })
      if (!result.data) {
        throw gatewayError("Uploading", result.error)
      }
      // A file Blob streams from disk and sends the exact Content-Length the URL is signed for.
      const response = await fetch(result.data.url, {
        method: "PUT",
        body: await openAsBlob(source),
        signal: context.signal,
      })
      if (!response.ok) {
        throw new Error(`Uploading failed: storage answered ${response.status}.`)
      }
      return {
        content: `Uploaded ${file.size} bytes as ${name}.`,
        metadata: { name, size: file.size },
      }
    },
  }) satisfies Info<typeof input>
