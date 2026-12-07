import type { Plugin } from "@opencode/plugin"
import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import { gatewayError, submitSteps, zError } from "../lib/gateway"
import {
  accepted,
  type Component,
  DEFAULT_TIMEOUT,
  MAX_STEPS_PER_CALL,
  MAX_WAIT_SECONDS,
  plan,
  readSteps,
  renderSteps,
  waitFor,
  zStep,
  zUntil,
} from "../lib/steps"
import { runRequest } from "../lib/workflow"

const input = z.object({
  steps: z
    .array(zStep)
    .min(1)
    .max(MAX_STEPS_PER_CALL)
    .describe(`At most ${MAX_STEPS_PER_CALL} steps per call.`),
  wait: zUntil
    .optional()
    .describe(
      `Block until all, or any one, of these steps has finished, for at most ${MAX_WAIT_SECONDS} seconds. Omit to return at once.`
    ),
  rationale: z
    .string()
    .min(1)
    .max(500)
    .optional()
    .describe("One line saying why this work exists."),
})

const example = `Example:
run_steps({ steps: [
  { name: "lines-a", bash: "wc -l < /data/a.txt > \\"$AGENTZ_RESULT\\"" },
  { name: "lines-b", bash: "wc -l < /data/b.txt > \\"$AGENTZ_RESULT\\"" },
  { name: "extract", bash: "grep ERROR /data/app.log > \\"$AGENTZ_OUTPUTS/errors.txt\\"", outputs: ["errors.txt"] },
  { name: "report", python: "import os\\nn = len(open(os.environ['AGENTZ_INPUTS'] + '/errors.txt').readlines())\\nopen(os.environ['AGENTZ_RESULT'], 'w').write(str(n))", inputs: { "errors.txt": "extract/errors.txt" } },
] })
starts lines-a, lines-b and extract at once, and report once extract has succeeded.
Redo a failed extract and the report that depended on it: run_steps({ steps: [{ name: "extract", retry: true, bash: "<repaired script>", outputs: ["errors.txt"] }, { name: "report", retry: true }] }).
Race: start mirror-1 to mirror-3, wait_steps({ names: ["mirror-1", "mirror-2", "mirror-3"], until: "any" }), then cancel_steps({ names: [<the unfinished ones>] }).`

/** Names the steps the gateway's field errors point to by index into one batch. */
function batchError(action: string, component: Component, error: unknown) {
  const parsed = zError.safeParse(error)
  if (!parsed.success) {
    return gatewayError(action, error)
  }
  const errors = parsed.data.errors?.map(({ field, message }) => {
    const [, i, rest] = field.match(/^steps\.(\d+)(.*)$/) ?? []
    const step = i === undefined ? undefined : component.request.steps[Number(i)]
    return { field: step ? `${step.name}${rest}` : field, message }
  })
  return gatewayError(action, { ...parsed.data, errors })
}

export default (ctx: Plugin.Context) =>
  ({
    name: "run_steps",
    description: [
      [
        "Start steps of this workflow run. Each step runs in its own sandbox with your image and packages, but without your files, this conversation or your credentials.",
        "A step is exactly one of bash, python or agent. Its name identifies it for the whole run.",
        "Steps start in parallel. A step that takes another step's output as input, or lists it in after, starts once that step has succeeded; if that step fails or is canceled, it does not run. Steps in the same call may depend on each other, so a whole pipeline is one call. A failed step never stops independent steps, and steps never retry on their own.",
        'A script reads each input at $AGENTZ_INPUTS/<local name> and must write each declared output to $AGENTZ_OUTPUTS/<name>. It may write a short result (at most 64 KiB, such as JSON) to $AGENTZ_RESULT, which comes back in its status. Its stdout and stderr are its log, "<step>/log".',
        "Sending a step again with the same name and definition is safe and returns the existing step. A different definition under a used name is rejected unless retry is true. retry: true starts a new attempt once the latest one has finished, and later references to the name use the newest attempt. Steps that did not run because a dependency failed need retry: true too.",
        `At most ${MAX_STEPS_PER_CALL} steps per call, so send larger fan-outs in several calls. Steps queue while your Organisation's quota is in use. timeout defaults to ${DEFAULT_TIMEOUT} seconds.`,
        "Returns at once unless wait is set. Instead of waiting, you can keep working or end your turn: a <step-results> message wakes you when steps finish.",
      ].join(" "),
      example,
    ].join("\n\n"),
    input,
    options: { codemode: false },
    async execute({ steps, wait, rationale }, context) {
      const run = await runRequest(ctx, context)
      const before = await readSteps(run)
      const { components, existing } = plan(steps, rationale, before)
      const labels = steps.map((step) => step.name)
      await context.progress({ title: `Run ${steps.length} steps` })
      const started = new Map<number, string>()
      for (const component of components) {
        const result = await submitSteps({ ...run, body: component.request, throwOnError: false })
        if (!result.data) {
          const error = batchError("Starting steps", component, result.error)
          if (started.size === 0) {
            throw error
          }
          const names = [...started.keys()].map((i) => labels[i]).join(", ")
          throw new Error(
            `Started ${names}. ${error.message}\nSending this same call again is safe: it returns the steps that started and starts the rest.`
          )
        }
        for (const step of result.data.steps) {
          started.set(
            steps.findIndex((s) => s.name === step.name),
            step.id
          )
        }
      }
      const ids = steps.map((_, i) => started.get(i) ?? existing.get(i)!.id)
      const fresh = components.reduce((n, c) => n + c.indexes.length, 0)
      let summary = `Started ${fresh} step${fresh === 1 ? "" : "s"}`
      if (existing.size > 0) {
        summary += `; ${existing.size} already existed and ${existing.size === 1 ? "is" : "are"} returned as ${existing.size === 1 ? "it is" : "they are"}`
      }
      summary += "."
      const targets = ids.map((id, i) => ({ id, name: labels[i]! }))
      if (wait === undefined) {
        const after = await readSteps(run)
        const shown = targets.map(
          (target) =>
            after.byId.get(target.id) ?? accepted(target, before.latest.get(target.name)?.id)
        )
        return { content: renderSteps(summary, after, shown) }
      }
      await context.progress({ title: `Wait for ${steps.length} steps` })
      const waited = await waitFor(run, targets, wait, MAX_WAIT_SECONDS)
      return {
        content: renderSteps(
          `${summary} ${waited.summary}`,
          waited.run,
          waited.steps,
          waited.notified
        ),
      }
    },
  }) satisfies Info<typeof input>
