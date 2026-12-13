import { mkdir, stat, writeFile } from "node:fs/promises"
import { dirname, relative, resolve } from "node:path"
import type { Plugin } from "@opencode/plugin"
import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import type { Inputs } from "../lib/input"

import { createArtifactDownload, gatewayError, zArtifactRef } from "../lib/gateway"
import type { ArtifactRef } from "../lib/gateway/client/types.gen"
import { ask } from "../lib/permission"
import { latestOf, type Reader, reader, refText, runName } from "../lib/steps"

const textLimit = 64 << 10

const input = z.object({
  run_name: runName,
  ref: zArtifactRef.describe(
    'The file: { step_id, output } or { step_id, log: true } for an exact attempt, { step, output } or { step, log: true } for the latest attempt of a step name, or { upload }. A truncated result is output "result"; a subagent step\'s transcript is output "transcript".'
  ),
  path: z
    .string()
    .min(1)
    .optional()
    .describe(
      "Where to save it, relative to your working directory. A directory output is saved as one gzip-compressed tar archive. Omit to get text back instead (at most 64 KiB)."
    ),
})

/** The exact file ref names: a step name resolves once to its latest attempt. */
async function exact(scope: Reader, { step, ...ref }: ArtifactRef): Promise<ArtifactRef> {
  if (step === undefined) return ref
  if (ref.step_id !== undefined) {
    throw new Error("Give step or step_id, not both.")
  }
  const [attempt] = await latestOf(scope, [step])
  return { ...ref, step_id: attempt!.id }
}

export default (ctx: Plugin.Context, inputs: Inputs) =>
  ({
    name: "artifact_get",
    description:
      "Download a file of your steps, or of a workflow run's with run_name: a step attempt's declared output, its log, or a staged upload. With path, saves it in your working directory; without, returns its text. Unpack a directory output with tar.",
    input,
    options: { codemode: false },
    async execute({ run_name, ref, path }, context) {
      const scope = await reader(ctx, context, inputs, run_name)
      const target = path === undefined ? undefined : resolve(ctx.location.directory, path)
      if (target !== undefined) {
        await ask(ctx, context, {
          action: "edit",
          resources: [relative(ctx.location.project.directory, target)],
        })
      }
      const file = await exact(scope, ref)
      const name = refText(file)
      await context.progress({ title: `Download ${name}` })
      const result = await createArtifactDownload({
        path: scope.path,
        headers: scope.headers,
        signal: scope.signal,
        body: file,
      })
      if (!result.data) {
        throw gatewayError(`Downloading ${name}`, result.error)
      }
      if (target === undefined && result.data.type === "directory") {
        throw new Error(
          `${name} is a directory output. Give path to save it as a gzip-compressed tar archive.`
        )
      }
      const response = await fetch(result.data.url, { signal: context.signal })
      if (!response.ok || !response.body) {
        throw new Error(
          response.status === 404
            ? `${name} was never stored, or has expired: the step may not have written it.`
            : `Downloading ${name} failed: storage answered ${response.status}.`
        )
      }
      if (target === undefined) {
        const bytes = new Uint8Array(await response.arrayBuffer())
        const shown = bytes.subarray(0, textLimit)
        if (shown.includes(0)) {
          return { content: `${name} is binary (${bytes.length} bytes). Give path to save it.` }
        }
        const text = new TextDecoder().decode(shown)
        if (bytes.length <= textLimit) {
          return { content: `${name}:\n${text}` }
        }
        return {
          content: `${name}:\n${text}\n... (truncated: ${bytes.length} bytes in all. Give path to save all of it)`,
        }
      }
      await mkdir(dirname(target), { recursive: true })
      await writeFile(target, response.body, { signal: context.signal })
      const { size } = await stat(target)
      const archive = result.data.type === "directory" ? " as a gzip-compressed tar archive" : ""
      return { content: `Saved ${name} (${size} bytes) to ${target}${archive}.` }
    },
  }) satisfies Info<typeof input>
