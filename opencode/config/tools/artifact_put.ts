import { createHash } from "node:crypto"
import { createReadStream, openAsBlob } from "node:fs"
import { stat } from "node:fs/promises"
import { relative, resolve } from "node:path"
import type { Plugin } from "@opencode/plugin"
import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import { createArtifactUpload, gatewayError } from "../lib/gateway"
import type { Inputs } from "../lib/input"
import { ask } from "../lib/permission"
import { writer } from "../lib/steps"

const input = z.object({
  path: z
    .string()
    .min(1)
    .describe(
      "Local file to stage, at most 5 GiB, relative to your working directory. Archive a directory first."
    ),
})

async function sha256(path: string, signal: AbortSignal) {
  const hash = createHash("sha256")
  for await (const chunk of createReadStream(path, { signal })) hash.update(chunk)
  return hash.digest()
}

export default (ctx: Plugin.Context, inputs: Inputs) =>
  ({
    name: "artifact_put",
    description:
      'Stage a file from your working directory for steps to read. Returns its immutable reference { upload: "<sha256>" }: give it as a step input\'s from, under any input name. The same bytes always get the same reference, so staging a file again is safe and changing it gives a new reference.',
    input,
    options: { codemode: false },
    async execute({ path }, context) {
      const scope = await writer(ctx, context, inputs)
      const source = resolve(ctx.location.directory, path)
      await ask(ctx, context, {
        action: "read",
        resources: [relative(ctx.location.project.directory, source)],
      })
      const file = await stat(source).catch(() => undefined)
      if (!file?.isFile()) {
        throw new Error(`${path} is not a file. Archive a directory before staging it.`)
      }
      await context.progress({ title: `Stage ${path}` })
      const digest = await sha256(source, context.signal)
      const name = digest.toString("hex")
      const result = await createArtifactUpload({
        path: scope.path,
        headers: scope.headers,
        signal: scope.signal,
        body: { name, size: file.size },
      })
      if (!result.data) {
        throw gatewayError("Staging", result.error)
      }
      // A file Blob streams from disk with the exact Content-Length the URL is signed for. Storage
      // rejects bytes that no longer match the digest, so a file changed meanwhile never lands.
      const response = await fetch(result.data.url, {
        method: "PUT",
        headers: { "x-amz-checksum-sha256": digest.toString("base64") },
        body: await openAsBlob(source),
        signal: context.signal,
      })
      if (!response.ok) {
        throw new Error(
          `Staging failed: storage answered ${response.status}. If ${path} changed while it was uploaded, stage it again.`
        )
      }
      return {
        content: `Staged ${path} (${file.size} bytes) as { "upload": "${name}" }.`,
      }
    },
  }) satisfies Info<typeof input>
