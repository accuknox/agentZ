import { mkdir, stat, writeFile } from "node:fs/promises"
import { dirname, relative, resolve } from "node:path"
import type { Plugin } from "@opencode/plugin"
import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import { createArtifactDownload, gatewayError, zArtifactRef } from "../lib/gateway"
import { ask } from "../lib/permission"
import { runRequest } from "../lib/workflow"

const input = z
  .object({
    path: z
      .string()
      .min(1)
      .describe("Where to write the file. Relative paths resolve from the session directory."),
  })
  .extend(zArtifactRef.shape)

export default (ctx: Plugin.Context) =>
  ({
    name: "artifact_get",
    description: [
      "Download one file of this workflow run straight from storage: an upload (upload), a step's declared output (step_id and output), or a step's archived log (step_id and log: true).",
      "A directory output arrives as one gzip-compressed tar archive. Only tar or python3 from your sandbox's packages can unpack it, so prefer file outputs for anything you read yourself.",
    ].join(" "),
    input,
    options: { codemode: false },
    async execute({ path, ...ref }, context) {
      const run = await runRequest(ctx, context)
      const target = resolve(ctx.location.directory, path)
      await ask(ctx, context, {
        action: "edit",
        resources: [relative(ctx.location.project.directory, target)],
      })
      await context.progress({ title: `Download to ${path}`, workflowrun_name: run.path.runName })
      const result = await createArtifactDownload({ ...run, body: ref, throwOnError: false })
      if (!result.data) {
        throw gatewayError("Downloading", result.error)
      }
      const response = await fetch(result.data.url, { signal: context.signal })
      if (!response.ok || !response.body) {
        throw new Error(
          response.status === 404
            ? "Downloading failed: the file does not exist yet."
            : `Downloading failed: storage answered ${response.status}.`
        )
      }
      await mkdir(dirname(target), { recursive: true })
      await writeFile(target, response.body, { signal: context.signal })
      const { size } = await stat(target)
      const archive = result.data.type === "directory" ? " as a gzip-compressed tar archive" : ""
      return {
        content: `Saved ${size} bytes to ${target}${archive}.`,
        metadata: { path: target, size },
      }
    },
  }) satisfies Info<typeof input>
