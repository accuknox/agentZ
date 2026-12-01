import { openAsBlob } from "node:fs"
import { stat } from "node:fs/promises"
import { relative, resolve } from "node:path"
import type { Plugin } from "@opencode/plugin"
import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import { createArtifactUpload, gatewayErrorOutput, zError, zStepFileName } from "../lib/gateway"
import { ask } from "../lib/permission"
import { workflowAgentName } from "../lib/workflow"

const input = z.object({
  workflow_name: z.string().min(1).max(32).describe("Workflow that owns this run."),
  workflowrun_name: z.string().min(1).max(253).describe("WorkflowRun to upload the file to."),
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
    async execute({ workflow_name, workflowrun_name, path, name }, context) {
      const agentName = workflowAgentName()
      if (!agentName) {
        throw new Error(
          "AGENTZ_AGENT_NAME is not set. Configure the agent runtime before using artifact_put."
        )
      }
      const source = resolve(ctx.location.directory, path)
      await ask(ctx, context, {
        action: "read",
        resources: [relative(ctx.location.project.directory, source)],
      })
      const file = await stat(source).catch(() => undefined)
      if (!file?.isFile()) {
        throw new Error(`${path} is not a file. Archive a directory before uploading it.`)
      }
      await context.progress({ title: `Upload ${name}`, workflowrun_name })
      const result = await createArtifactUpload({
        path: { agentName, workflowName: workflow_name, runName: workflowrun_name },
        body: { name, size: file.size },
        throwOnError: false,
      })
      if (!result.data) {
        const error = zError.safeParse(result.error)
        throw new Error(
          error.success
            ? `Uploading failed.\n${gatewayErrorOutput(error.data)}`
            : "Uploading failed because the gateway returned an invalid error response."
        )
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
