import { createHash } from "node:crypto"
import { setTimeout } from "node:timers/promises"
import type { Plugin } from "@opencode/plugin"
import type { ToolContext } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import { agentName, gatewayError, getSteps, receiveSteps, zWorkflowRunName } from "./gateway"
import type {
  ArtifactRef,
  GetStepsData,
  RunBatch,
  RunStep,
  StepStatus,
  SubmitStepsData,
} from "./gateway/client/types.gen"
import type { Inputs } from "./input"

export const MAX_WAIT_SECONDS = 120
// The gateway's limits on ids per read and per receive.
const readLimit = 500
const receiveLimit = 100
// A wait or receive shows the start of each result, within a budget for all of them.
const resultPreview = 500
const resultBudget = 8 << 10

export const zUntil = z.enum(["all", "any"])
type Until = z.infer<typeof zUntil>

type Path = SubmitStepsData["path"]

/** Where and as whom a tool reads steps. */
export interface Reader {
  path: Path
  headers: SubmitStepsData["headers"]
  signal: AbortSignal
}

/** Where and as whom a tool changes steps, and the tool call that receives them. */
export interface Writer extends Reader {
  call: { message_id: string; call_id: string }
}

/** Optional tool argument naming a saved run to read instead of the caller's own steps. */
export const runName = zWorkflowRunName
  .optional()
  .describe("A workflow run of this Agent to read. Omit for your own steps.")

/**
 * Binds the caller to the steps its session owns: its WorkflowRun's, or its root conversation's.
 * In chat the gateway acts with the permissions of the participant whose admitted input this model
 * step answers. The input is read before any network call, so an interrupted call cannot pick up a
 * later turn's input.
 */
async function caller(ctx: Plugin.Context, context: ToolContext, inputs: Inputs): Promise<Reader> {
  const input = await inputs.input(context.sessionID)
  const session = await ctx.session.get({ sessionID: context.sessionID })
  const scope = { headers: { "X-AgentZ-Session-ID": context.sessionID }, signal: context.signal }
  const run = zWorkflowRunName.safeParse(session.metadata?.["agentz.dev/workflow-run"])
  if (run.success) {
    return { ...scope, path: { agentName: agentName(), scope: "workflow", scopeId: run.data } }
  }
  if (session.parentID !== undefined) {
    throw new Error(
      "Steps belong to the root conversation. A subagent cannot reach them: report back to the session that started you instead."
    )
  }
  if (context.automation !== undefined) {
    throw new Error(
      "An automation cannot reach a conversation's steps: no participant asked it to."
    )
  }
  if (input === undefined) {
    throw new Error(
      "No participant's request in this conversation is known to have started this call, so it cannot reach steps. Ask the participant to send the request again."
    )
  }
  return {
    path: { agentName: agentName(), scope: "chat", scopeId: context.sessionID },
    headers: { ...scope.headers, "X-AgentZ-Input-ID": input },
    signal: context.signal,
  }
}

export async function reader(
  ctx: Plugin.Context,
  context: ToolContext,
  inputs: Inputs,
  run: string | undefined
): Promise<Reader> {
  const own = await caller(ctx, context, inputs)
  if (run === undefined) return own
  return { ...own, path: { agentName: agentName(), scope: "workflow", scopeId: run } }
}

/** Binds a call that starts, receives or cancels steps to the caller and to the tool call. */
export async function writer(
  ctx: Plugin.Context,
  context: ToolContext,
  inputs: Inputs
): Promise<Writer> {
  if (context.automation !== undefined) {
    throw new Error(
      "An automation cannot start, receive or cancel steps: no conversation would hear about them."
    )
  }
  if (context.agent === "plan") {
    throw new Error(
      "Plan mode is read-only. Read progress with get_steps, or leave Plan mode to start, wait for or cancel steps."
    )
  }
  const own = await caller(ctx, context, inputs)
  return { ...own, call: { message_id: context.messageID, call_id: context.id } }
}

/** The idempotency key of one tool call. Resending the call's request returns its receipt. */
export function operation(context: { sessionID: string; messageID: string; id: string }) {
  return createHash("sha256")
    .update([context.sessionID, context.messageID, context.id].join("\n"))
    .digest("hex")
}

export function where({ path }: Pick<Reader, "path">) {
  return path.scope === "chat" ? "this conversation" : `workflow run ${path.scopeId}`
}

export async function readSteps({ path, headers, signal }: Reader, query: GetStepsData["query"]) {
  const result = await getSteps({ path, headers, signal, query })
  if (!result.data) {
    throw gatewayError("Reading steps", result.error)
  }
  return result.data
}

const finished = (status: StepStatus) =>
  status === "Succeeded" || status === "Failed" || status === "Canceled"

/** Attempts no later attempt retries. */
export const latest = (steps: RunStep[]) => steps.filter((step) => !step.retried_by?.length)

/** The latest attempt of each name. Throws naming the unknown ones. */
export async function latestOf(scope: Reader, names: string[]) {
  const steps = latest((await readSteps(scope, { name: names })).steps)
  const missing = names.filter((name) => !steps.some((step) => step.name === name))
  if (missing.length > 0) {
    throw new Error(`No step named ${missing.join(", ")} in ${where(scope)}.`)
  }
  return steps
}

async function read(scope: Reader, ids: string[]) {
  const steps: RunStep[] = []
  for (let i = 0; i < ids.length; i += readLimit) {
    steps.push(...(await readSteps(scope, { step_id: ids.slice(i, i + readLimit) })).steps)
  }
  return steps
}

/** Exactly the attempts ids name. Throws naming the unknown ones. */
export async function attempts(scope: Reader, ids: string[]) {
  const steps = await read(scope, ids)
  const missing = ids.filter((id) => !steps.some((step) => step.id === id))
  if (missing.length > 0) {
    throw new Error(`No step attempt ${missing.join(", ")} in ${where(scope)}.`)
  }
  return steps
}

/**
 * Returns the attempts and claims the finished ones for this tool call. Only the call's completed
 * result confirms the claim: if the call fails, a <step-results> message delivers them instead.
 */
export async function receive(scope: Writer, ids: string[]) {
  const byId = new Map<string, RunStep>()
  const notified = new Set<string>()
  for (let i = 0; i < ids.length; i += receiveLimit) {
    const result = await receiveSteps({
      path: scope.path,
      headers: scope.headers,
      signal: scope.signal,
      body: { ...scope.call, step_ids: ids.slice(i, i + receiveLimit) },
    })
    if (!result.data) {
      throw gatewayError("Receiving steps", result.error)
    }
    for (const step of result.data.steps) byId.set(step.id, step)
    result.data.notified.forEach((id) => notified.add(id))
  }
  const steps = ids.flatMap((id) => byId.get(id) ?? [])
  const received = steps
    .filter((step) => finished(step.status) && !notified.has(step.id))
    .map((step) => step.id)
  return { steps, notified, received }
}

/** How many of ids finished, and whether a wait is over: one finished for any, every one for all. */
function progress(steps: RunStep[], ids: string[], until: Until) {
  const targets = new Set(ids)
  const count = steps.filter((step) => targets.has(step.id) && finished(step.status)).length
  return { count, over: until === "any" ? count > 0 : count === ids.length }
}

/**
 * Polls ids until the wait is over or seconds pass, then receives them. Polling claims nothing, so
 * an interrupted wait loses no result.
 */
export async function waitFor(
  scope: Writer,
  ids: string[],
  until: Until,
  seconds: number,
  pollMilliseconds = 3000
) {
  const deadline = Date.now() + seconds * 1000
  let steps = await read(scope, ids)
  while (!progress(steps, ids, until).over && Date.now() < deadline) {
    await setTimeout(Math.min(pollMilliseconds, deadline - Date.now()), undefined, {
      signal: scope.signal,
    })
    steps = await read(scope, ids)
  }
  return receive(scope, ids)
}

/** A wait's outcome and what to do next. */
export function waitSummary(ids: string[], steps: RunStep[], until: Until) {
  const { count, over } = progress(steps, ids, until)
  if (count === ids.length) {
    return `All ${ids.length} finished.`
  }
  const summary = `${count} of ${ids.length} finished.`
  if (over) return summary
  return `${summary} Do not wait again: do other work or end your turn. A <step-results> message resumes this conversation when they finish.`
}

function duration(seconds: number) {
  const s = Math.max(0, Math.round(seconds))
  if (s < 60) return `${s}s`
  if (s < 3600) return `${Math.floor(s / 60)}m${s % 60 ? `${s % 60}s` : ""}`
  const m = Math.floor(s / 60)
  return `${Math.floor(m / 60)}h${m % 60 ? `${m % 60}m` : ""}`
}

const seconds = (from: string, to?: string) =>
  ((to === undefined ? Date.now() : Date.parse(to)) - Date.parse(from)) / 1000

/** A file reference as tools print it: upload:<sha256>, <step id>/<output> or <step id>/log. */
export function refText(ref: ArtifactRef) {
  if (ref.upload !== undefined) return `upload:${ref.upload}`
  const step = ref.step_id ?? ref.step
  return ref.log ? `${step}/log` : `${step}/${ref.output}`
}

/** Status counts, retries, worker time and tokens of attempts. */
export function tally(steps: RunStep[]) {
  const counts = new Map<StepStatus, number>()
  let ran = 0
  let tokens = 0
  for (const step of steps) {
    counts.set(step.status, (counts.get(step.status) ?? 0) + 1)
    if (step.started_at !== undefined) ran += seconds(step.started_at, step.completed_at)
    tokens += step.tokens ?? 0
  }
  const parts = [[...counts].map(([status, n]) => `${n} ${status}`).join(", ")]
  const retries = steps.filter((step) => step.retry_of !== undefined).length
  if (retries > 0) parts.push(`${retries} ${retries === 1 ? "retry" : "retries"}`)
  if (ran > 0) parts.push(`workers ran ${duration(ran)}`)
  if (tokens > 0) parts.push(`${tokens.toLocaleString("en-US")} tokens`)
  return parts.join("; ")
}

export const budget = () => ({ left: resultBudget })
type Budget = ReturnType<typeof budget>

function timing(step: RunStep) {
  if (step.started_at === undefined) {
    return finished(step.status) ? undefined : `queued ${duration(seconds(step.created_at))}`
  }
  const queued = seconds(step.created_at, step.started_at)
  const ran = `ran ${duration(seconds(step.started_at, step.completed_at))}`
  return queued >= 1 ? `${ran} after ${duration(queued)} queued` : ran
}

function result(step: RunStep, room: Budget | undefined) {
  const text = step.result
  if (text === undefined) return undefined
  if (room === undefined) return text
  const more = `use get_steps with step_ids ["${step.id}"] and detail`
  if (room.left <= 0) return `(not shown: ${more})`
  const shown =
    text.length > resultPreview ? `${text.slice(0, resultPreview)}... (truncated: ${more})` : text
  room.left -= shown.length
  return shown
}

function indent(text: string) {
  return text.replace(/^/gm, "    ")
}

/**
 * One attempt: its id, status and facts, then lineage, inputs, outputs and result. room bounds the
 * result previews of a list, and detail adds the exact definition.
 */
export function renderStep(step: RunStep, room?: Budget, detail = false) {
  const facts = [
    step.kind === "subagent" ? `agent${step.model ? ` ${step.model}` : ""}` : undefined,
    finished(step.status) && step.exit_code !== undefined ? `exit ${step.exit_code}` : undefined,
    timing(step),
    step.queue_position === undefined ? undefined : `queue position ${step.queue_position}`,
    step.tokens ? `${step.tokens.toLocaleString("en-US")} tokens` : undefined,
  ].filter(Boolean)
  const lines = [
    `- ${step.id} [${step.status}]` +
      (facts.length > 0 ? ` ${facts.join(", ")}` : "") +
      (step.reason ? `: ${step.reason}` : ""),
  ]
  const lineage = [
    step.retry_of === undefined ? undefined : `retries ${step.retry_of}`,
    step.retried_by?.length ? `superseded by ${step.retried_by.join(", ")}` : undefined,
  ].filter(Boolean)
  if (lineage.length > 0) lines.push(`  ${lineage.join("; ")}`)
  if (step.disposition !== undefined) lines.push(`  not run: ${step.disposition}`)
  if (step.depends_on.length > 0) lines.push(`  after: ${step.depends_on.join(", ")}`)
  if (step.inputs?.length) {
    lines.push(
      `  inputs: ${step.inputs.map(({ name, from }) => `${name} <- ${refText(from)}`).join(", ")}`
    )
  }
  if (step.outputs.length > 0) {
    lines.push(
      `  outputs: ${step.outputs.map((o) => (o.type === "directory" ? `${o.name}/` : o.name)).join(", ")}`
    )
  }
  if (detail) {
    if (step.node_name) lines.push(`  node: ${step.node_name}`)
    if (step.environment) lines.push(`  environment: ${step.environment}`)
    lines.push(`  timeout: ${duration(step.timeout_seconds)}`)
    if (step.script) lines.push(`  ${step.script.interpreter} script:`, indent(step.script.source))
    if (step.subagent) lines.push("  prompt:", indent(step.subagent.prompt))
  }
  const shown = result(step, detail ? undefined : room)
  if (shown !== undefined) lines.push(`  result: ${shown}`)
  return lines.join("\n")
}

/** Attempts grouped under the batch that started them, with its rationale. */
export function renderBatches(
  batches: RunBatch[],
  steps: RunStep[],
  room?: Budget,
  detail = false
) {
  const groups = new Map<string, RunStep[]>()
  for (const step of steps) {
    const members = groups.get(step.batch_id)
    if (members) members.push(step)
    else groups.set(step.batch_id, [step])
  }
  const byID = new Map(batches.map((batch) => [batch.id, batch]))
  return [...groups]
    .map(([id, members]) => {
      const batch = byID.get(id)
      const head = batch ? `Batch ${id}, ${batch.created_at}: ${batch.rationale}` : `Batch ${id}`
      return [head, ...members.map((step) => renderStep(step, room, detail))].join("\n")
    })
    .join("\n\n")
}

/** The summary, then each attempt of ids in order, from what receive returned. */
export function renderReceived(
  summary: string,
  ids: string[],
  { steps, notified }: Pick<Awaited<ReturnType<typeof receive>>, "steps" | "notified">
) {
  const room = budget()
  const byID = new Map(steps.map((step) => [step.id, step]))
  const lines = ids.map((id) => {
    const step = byID.get(id)
    if (step === undefined) return `- ${id} [Accepted]`
    const also = notified.has(id) ? "\n  (also reported in a <step-results> message)" : ""
    return renderStep(step, room) + also
  })
  return [summary, ...lines].join("\n")
}
