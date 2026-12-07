import { mkdir, stat, writeFile } from "node:fs/promises"
import { dirname, relative, resolve } from "node:path"
import type { Plugin } from "@opencode/plugin"
import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import { type ArtifactRef, createArtifactDownload, gatewayError } from "../lib/gateway"
import { ask } from "../lib/permission"
import {
  latestOf,
  missingOutput,
  notARef,
  parseRef,
  readSteps,
  type Ref,
  type Run,
  zRef,
} from "../lib/steps"
import { runRequest } from "../lib/workflow"

const textLimit = 64 << 10

/** The latest attempt's file a step ref names. */
async function stepFile(run: Run, ref: Exclude<Ref, { upload: string }>): Promise<ArtifactRef> {
  const [step] = latestOf(await readSteps(run), [ref.step])
  if ("log" in ref) {
    return { step_id: step!.id, log: true }
  }
  const missing = missingOutput(
    ref.step,
    step!.outputs.map((o) => o.name),
    ref.output
  )
  if (missing) {
    throw new Error(missing.charAt(0).toUpperCase() + missing.slice(1) + ".")
  }
  return { step_id: step!.id, output: ref.output }
}

const input = z.object({
  ref: zRef.describe('"<step>/<output>", "<step>/log" or "upload:<name>".'),
  path: z
    .string()
    .min(1)
    .optional()
    .describe(
      "Where to save it, relative to your working directory. A directory output is saved as one gzip-compressed tar archive. Omit to get the text back instead (at most 64 KiB)."
    ),
})

export default (ctx: Plugin.Context) =>
  ({
    name: "artifact_get",
    description: [
      'Download a file of this run: a step\'s output ("<step>/<output>"), its log ("<step>/log") or an upload ("upload:<name>"). With path, saves it in your working directory; without, returns its text.',
      "Only tar or python3 from your sandbox's packages can unpack a directory output, so prefer file outputs for anything you read yourself.",
    ].join(" "),
    input,
    options: { codemode: false },
    async execute({ ref, path }, context) {
      const run = await runRequest(ctx, context)
      const parsed = parseRef(ref)
      if (!parsed) {
        throw new Error(notARef(ref) + ".")
      }
      const body = "upload" in parsed ? { upload: parsed.upload } : await stepFile(run, parsed)
      const target = path === undefined ? undefined : resolve(ctx.location.directory, path)
      if (target !== undefined) {
        await ask(ctx, context, {
          action: "edit",
          resources: [relative(ctx.location.project.directory, target)],
        })
      }
      await context.progress({ title: `Download ${ref}` })
      const result = await createArtifactDownload({ ...run, body, throwOnError: false })
      if (!result.data) {
        throw gatewayError("Downloading", result.error)
      }
      if (target === undefined && result.data.type === "directory") {
        throw new Error(
          `${ref} is a directory output. Give path to save it as a gzip-compressed tar archive.`
        )
      }
      const response = await fetch(result.data.url, { signal: context.signal })
      if (!response.ok || !response.body) {
        throw new Error(
          response.status === 404
            ? `Downloading failed: ${ref} does not exist yet.`
            : `Downloading failed: storage answered ${response.status}.`
        )
      }
      if (target === undefined) {
        const bytes = new Uint8Array(await response.arrayBuffer())
        const text = new TextDecoder().decode(bytes.subarray(0, textLimit))
        if (bytes.length <= textLimit) {
          return { content: text }
        }
        return {
          content: `${text}\n... (truncated: ${ref} has ${bytes.length} bytes. Give path to save all of it)`,
        }
      }
      await mkdir(dirname(target), { recursive: true })
      await writeFile(target, response.body, { signal: context.signal })
      const { size } = await stat(target)
      const archive = result.data.type === "directory" ? " as a gzip-compressed tar archive" : ""
      return { content: `Saved ${ref} (${size} bytes) to ${target}${archive}.` }
    },
  }) satisfies Info<typeof input>
