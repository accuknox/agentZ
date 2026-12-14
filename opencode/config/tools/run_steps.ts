import type { Plugin } from "@opencode/plugin"
import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import { gatewayError, submitSteps, zSubmitStepsRequest } from "../lib/gateway"
import type { Inputs } from "../lib/input"
import {
  MAX_WAIT_SECONDS,
  operation,
  receive,
  renderReceived,
  waitFor,
  waitSummary,
  where,
  writer,
  zUntil,
} from "../lib/steps"

const input = z.object({
  rationale: zSubmitStepsRequest.shape.rationale.describe(
    "One line on why this work exists. It stays with the attempts."
  ),
  steps: zSubmitStepsRequest.shape.steps.describe("The steps to start, at most 50."),
  resume: zSubmitStepsRequest.shape.batch_key
    .regex(/^[a-f0-9]{64}$/)
    .optional()
    .describe(
      "Recovery key from an interrupted run_steps call. Repeat the entire original steps array unchanged, including retries. Omit for new work."
    ),
  wait: zUntil
    .optional()
    .describe(
      `Block until all, or any one, of these steps has finished, for at most ${MAX_WAIT_SECONDS} seconds. Omit to return at once.`
    ),
})

const example = `Example: run_steps({ rationale: "Count errors per log", steps: [
  { name: "extract", kind: "script", timeout_seconds: 300,
    script: { interpreter: "bash", source: "grep ERROR \\"$AGENTZ_INPUTS/app.log\\" > \\"$AGENTZ_OUTPUTS/errors.txt\\"" },
    inputs: [{ name: "app.log", from: { upload: "<sha256 from artifact_put>" } }],
    outputs: [{ name: "errors.txt", type: "file" }] },
  { name: "count", kind: "script", timeout_seconds: 60,
    script: { interpreter: "python3", source: "import os\\nn = len(open(os.environ['AGENTZ_INPUTS'] + '/errors.txt').readlines())\\nopen(os.environ['AGENTZ_RESULT'], 'w').write(str(n))" },
    inputs: [{ name: "errors.txt", from: { step: "extract", output: "errors.txt" } }] },
] })
Repair extract and redo count with it: run_steps({ rationale: "Fix the extractor", steps: [{ name: "extract", retry: true, script: { interpreter: "bash", source: "<repaired>" } }, { name: "count", retry: true }] }).`

export default (ctx: Plugin.Context, inputs: Inputs) =>
  ({
    name: "run_steps",
    description: [
      [
        "Start steps, each in its own sandbox with your environment. A step sees none of your files, this conversation or your credentials: only its script or prompt and the inputs it declares.",
        '- Every new step needs name, kind and timeout_seconds. Kind "script" also needs script.interpreter, such as bash or python3, and script.source. Kind "subagent" also needs subagent.prompt and takes an optional subagent.model as provider/model. A subagent has no MCP connectors and cannot start steps; its final answer is its result and its transcript is output "transcript".',
        "- A step reads each input at $AGENTZ_INPUTS/<input name>, writes each declared output to $AGENTZ_OUTPUTS/<output name>, and may write a short result to $AGENTZ_RESULT. A missing output fails the step. Its stdout and stderr are its log.",
        '- An input comes from an upload ({ upload: "<sha256>" } from artifact_put), from a step of this call or the latest attempt of an earlier step if it succeeded ({ step: "<name>", output: "<name>" } or { step: "<name>", log: true }), or from an exact attempt ({ step_id, output }). Use the returned attempt id for evidence and follow-up inputs so later retries cannot change what you read. depends_on names steps that must succeed first without passing a file. A step waits for the steps it reads; independent steps run in parallel and keep running when another fails.',
        "- timeout_seconds limits running time only; time queued for quota does not count.",
        "- A name you already used with an identical definition and inputs returns its existing attempt. A different definition under that name is rejected. retry: true, or retry_of with the exact attempt id, starts a new attempt of a finished step from its last definition, and the fields you give replace it. Retry a producer and its consumers in one call to feed them its new output. A new call with retry: true can start another attempt. Use resume for interrupted submissions.",
        "- Returns the attempt ids at once unless wait is set. Keep working or end your turn: a <step-results> message resumes this conversation when they finish.",
      ].join("\n"),
      example,
    ].join("\n\n"),
    input,
    options: { codemode: false },
    async execute({ rationale, steps, wait, resume }, context) {
      const scope = await writer(ctx, context, inputs)
      const { scope: kind, scopeId } = scope.path
      const title = `Run ${steps.length} step${steps.length === 1 ? "" : "s"}`
      await context.progress({ title, scope: kind, scopeId })
      const key = resume ?? operation(context)
      const recovery = `To recover, call run_steps with resume: "${key}" and the entire original steps array unchanged. A new retry could duplicate work.`
      const request = {
        path: scope.path,
        headers: scope.headers,
        signal: scope.signal,
        body: { batch_key: key, rationale, steps },
      }
      let result = await submitSteps(request)
      const lost = ({ data, response }: typeof result) =>
        !data && (!response || response.ok || response.status >= 500)
      if (result.data?.error !== undefined || lost(result)) {
        scope.signal.throwIfAborted()
        const replay = await submitSteps(request)
        if (replay.data || !result.data) result = replay
      }
      if (!result.data) {
        scope.signal.throwIfAborted()
        throw lost(result)
          ? new Error(`Submission could not be confirmed. ${recovery}`)
          : gatewayError("Starting steps", result.error)
      }
      const submitted = result.data.steps
      await context.progress({ title, scope: kind, scopeId, steps: submitted })
      const ids = submitted.map((step) => step.id)
      const started = submitted.filter((step) => !step.reused).length
      let summary = `Accepted ${started} new attempt${started === 1 ? "" : "s"} in ${where(scope)}.`
      if (started < submitted.length) {
        summary += ` ${submitted.length - started} already existed with the same definition.`
      }
      if (result.data.error !== undefined) {
        const accepted = ids.join(", ") || "none"
        throw new Error(
          `${summary} ${result.data.error}\nConfirmed attempts: ${accepted}.\nUnconfirmed: ${result.data.remaining?.join(", ")}. ${recovery}`
        )
      }
      const received = await (
        wait ? waitFor(scope, ids, wait, MAX_WAIT_SECONDS) : receive(scope, ids)
      ).catch((error: unknown) => {
        scope.signal.throwIfAborted()
        throw new Error(
          `${summary} Use get_steps or wait_steps for ${ids.join(", ")}. Do not resubmit these attempts.`,
          { cause: error }
        )
      })
      if (wait) summary += ` ${waitSummary(ids, received.steps, wait)}`
      return {
        content: renderReceived(summary, ids, received),
        metadata: { receivedSteps: received.received },
      }
    },
  }) satisfies Info<typeof input>
