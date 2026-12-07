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
  name: zStepFileName.describe(
    'Upload name. Steps take it as input "upload:<name>". Uploading a name again replaces the file.'
  ),
  path: z
    .string()
    .min(1)
    .describe(
      "Local file to upload, at most 5 GiB, relative to your working directory. Archive a directory first."
    ),
})

export default (ctx: Plugin.Context) =>
  ({
    name: "artifact_put",
    description:
      'Upload a file from your working directory so steps can read it as input "upload:<name>".',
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
      await context.progress({ title: `Upload ${name}` })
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
      return { content: `Uploaded ${file.size} bytes as upload:${name}.` }
    },
  }) satisfies Info<typeof input>
