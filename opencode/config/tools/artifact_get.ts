import { mkdir, stat, writeFile } from "node:fs/promises"
import { dirname, relative, resolve } from "node:path"
import type { Plugin } from "@opencode/plugin"
import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import { createArtifactDownload, gatewayErrorOutput, zArtifactRef, zError } from "../lib/gateway"
import { ask } from "../lib/permission"
import { workflowAgentName } from "../lib/workflow"

const input = z
  .object({
    workflow_name: z.string().min(1).max(32).describe("Workflow that owns this run."),
    workflowrun_name: z.string().min(1).max(253).describe("WorkflowRun the file belongs to."),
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
      "A directory output arrives as one gzip-compressed tar archive, which only tar or python3 from your sandbox's packages can unpack: prefer file outputs for what you read yourself.",
    ].join(" "),
    input,
    options: { codemode: false },
    async execute({ workflow_name, workflowrun_name, path, ...ref }, context) {
      const agentName = workflowAgentName()
      if (!agentName) {
        throw new Error(
          "AGENTZ_AGENT_NAME is not set. Configure the agent runtime before using artifact_get."
        )
      }
      const target = resolve(ctx.location.directory, path)
      await ask(ctx, context, {
        action: "edit",
        resources: [relative(ctx.location.project.directory, target)],
      })
      await context.progress({ title: `Download to ${path}`, workflowrun_name })
      const result = await createArtifactDownload({
        path: { agentName, workflowName: workflow_name, runName: workflowrun_name },
        body: ref,
        throwOnError: false,
      })
      if (!result.data) {
        const error = zError.safeParse(result.error)
        throw new Error(
          error.success
            ? `Downloading failed.\n${gatewayErrorOutput(error.data)}`
            : "Downloading failed because the gateway returned an invalid error response."
        )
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
