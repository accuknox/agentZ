import { createHash } from "node:crypto"
import { setTimeout } from "node:timers/promises"

import { z } from "zod"

import { gatewayError, getSteps, receiveSteps, zStepFileName, zStepName } from "./gateway"
import type {
  ArtifactRef,
  GetStepsResponse,
  RunStep,
  StepDefinition,
  StepStatus,
  SubmitStepsRequest,
} from "./gateway/client/types.gen"
import type { runRequest } from "./workflow"

export const MAX_STEPS_PER_CALL = 50
export const MAX_WAIT_SECONDS = 120
export const DEFAULT_TIMEOUT = 600
const pollMilliseconds = 3000
// The gateway's limit on ids per receive.
const receiveLimit = 100

export const zName = zStepName.describe("Lowercase letters, digits and '-', at most 63 characters.")
export const zRef = z.string().min(1)
export const zUntil = z.enum(["all", "any"])
type Until = z.infer<typeof zUntil>

export const zStep = z.object({
  name: zStepName.describe(
    "Identifies the step for the whole run: other steps take its outputs by this name, and you wait for, inspect, retry and cancel it by name. Lowercase letters, digits and '-', at most 63 characters."
  ),
  bash: z.string().min(1).max(16384).optional().describe("Bash script to run."),
  python: z.string().min(1).max(16384).optional().describe("Python 3 script to run."),
  agent: z
    .string()
    .min(1)
    .max(16384)
    .optional()
    .describe(
      "Prompt for a headless sub-agent with your MCP tools and the sandbox's skills, but no workflow tools or skills you wrote. Its final answer is the step's result, and its transcript is output \"transcript\"."
    ),
  model: z
    .string()
    .min(1)
    .max(256)
    .optional()
    .describe(
      "Sub-agent model: one of your sandbox's models as provider/model. Default the sandbox's default model."
    ),
  inputs: z
    .record(zStepFileName, zRef)
    .refine((inputs) => Object.keys(inputs).length <= 20, "at most 20 inputs")
    .optional()
    .describe(
      'Files the step reads, as local file name -> "<step>/<output>", "<step>/log" or "upload:<name>". The step finds each at $AGENTZ_INPUTS/<local name>. Naming another step\'s output makes this step wait for that step to succeed, also when both are in this call.'
    ),
  outputs: z
    .array(z.string().regex(/^[A-Za-z0-9_][-A-Za-z0-9_.]{0,62}\/?$/))
    .max(20)
    .optional()
    .describe(
      'Files the step must write to $AGENTZ_OUTPUTS/<name>. End a name with "/" for a directory. Others refer to an output as "<step>/<name>", without the "/".'
    ),
  after: z
    .array(zName)
    .max(50)
    .optional()
    .describe(
      "Steps that must succeed before this one starts, when no input already says so. Rarely needed."
    ),
  timeout: z
    .number()
    .int()
    .min(1)
    .max(86400)
    .optional()
    .describe(
      `Running-time limit in seconds; time spent queued does not count. Default ${DEFAULT_TIMEOUT}.`
    ),
  retry: z
    .boolean()
    .optional()
    .describe(
      "Start a new attempt of the finished step with this name. Give the full new definition, or only name and retry to rerun the latest attempt unchanged."
    ),
})

export type StepCall = z.infer<typeof zStep>
export type Run = Awaited<ReturnType<typeof runRequest>>

const quote = JSON.stringify
const finished: Record<StepStatus, boolean> = {
  Queued: false,
  Running: false,
  Succeeded: true,
  Failed: true,
  Canceled: true,
}

const isFinished = (step: RunStep) => finished[step.status]
const done = (step: RunStep | undefined) => step !== undefined && isFinished(step)

/**
 * A run's steps by name. A name's attempts are the steps retry_of links, and
 * refs, waits and cancels use the latest one.
 */
export function index({ batches, steps }: GetStepsResponse) {
  const byId = new Map(steps.map((step) => [step.id, step]))
  const attempts = new Map<string, number>()
  const attemptOf = (step: RunStep): number => {
    let n = attempts.get(step.id)
    if (n === undefined) {
      const prev = step.retry_of === undefined ? undefined : byId.get(step.retry_of)
      n = prev?.name === step.name ? attemptOf(prev) + 1 : 1
      attempts.set(step.id, n)
    }
    return n
  }
  const latest = new Map<string, RunStep>()
  for (const step of steps) {
    const current = latest.get(step.name)
    if (!current || attemptOf(step) >= attemptOf(current)) {
      latest.set(step.name, step)
    }
  }
  return { batches, byId, latest, attemptOf }
}

export type RunIndex = ReturnType<typeof index>

export async function readSteps(run: Run) {
  const result = await getSteps({ ...run, throwOnError: false })
  if (!result.data) {
    throw gatewayError("Reading steps", result.error)
  }
  return index(result.data)
}

function unknownName(run: RunIndex, name: string) {
  const known = [...run.latest.keys()]
  if (known.length === 0) {
    return `no step named ${quote(name)}. This run has no steps yet`
  }
  const more = known.length > 20 ? ", ..." : ""
  return `no step named ${quote(name)}. Steps in this run: ${known.slice(0, 20).join(", ")}${more}`
}

/** The latest attempts of names, or an Error naming the unknown ones. */
export function latestOf(run: RunIndex, names: string[]) {
  const unknown = names.filter((name) => !run.latest.has(name))
  if (unknown.length > 0) {
    const message = unknown.map((name) => unknownName(run, name)).join("; ")
    throw new Error(message.charAt(0).toUpperCase() + message.slice(1) + ".")
  }
  return [...new Set(names)].map((name) => run.latest.get(name)!)
}

export type Ref =
  { upload: string } | { step: string; output: string } | { step: string; log: true }

/** Parses "<step>/<output>", "<step>/log" or "upload:<name>". */
export function parseRef(ref: string): Ref | undefined {
  if (ref.startsWith("upload:")) {
    const upload = ref.slice("upload:".length)
    return zStepFileName.safeParse(upload).success ? { upload } : undefined
  }
  const slash = ref.indexOf("/")
  const step = ref.slice(0, slash)
  const rest = ref.slice(slash + 1).replace(/\/$/, "")
  if (slash <= 0 || rest === "") {
    return undefined
  }
  return rest === "log" ? { step, log: true } : { step, output: rest }
}

export const notARef = (ref: string) =>
  `${quote(ref)} is not a ref. Use "<step>/<output>", "<step>/log" or "upload:<name>"`

/** Why a step's latest attempt cannot provide output, if it cannot. */
export function missingOutput(name: string, declared: string[], output: string) {
  if (declared.includes(output)) {
    return undefined
  }
  const dir = declared.find((d) => output.startsWith(d + "/"))
  if (dir !== undefined) {
    return `${quote(`${name}/${output}`)} is a file inside the directory output ${quote(`${name}/${dir}`)}. Take ${quote(`${name}/${dir}`)} as the input and read ${output.slice(dir.length + 1)} inside it`
  }
  const outputs =
    declared.length > 0 ? `. Its outputs: ${declared.join(", ")}` : ". It declares no outputs"
  return `step ${quote(name)} declares no output ${quote(output)}${outputs}`
}

const kinds = ["bash", "python", "agent"] as const
type Kind = (typeof kinds)[number]
type Input = [name: string, ref: Ref]

interface Entry {
  index: number
  label: string
  call: StepCall
  prev?: RunStep
  /** new starts an attempt, same repeats an earlier call, existing returns the latest attempt. */
  state: "new" | "same" | "existing"
  /** The attempt a new step retries. */
  retryOf?: string
  /** Undefined reruns the latest attempt's definition unchanged. */
  kind?: Kind
  inputs: Input[]
  /** Output names other steps may read. */
  declared: string[]
  after: string[]
  /** Steps of this call, in the same state, that this one reads or waits for. */
  deps: Set<string>
}

/** One batch of the call: a connected component of its new steps. */
export interface Component {
  indexes: number[]
  request: SubmitStepsRequest
}

const compare = (a: string, b: string) => (a < b ? -1 : a > b ? 1 : 0)
const byName = <T extends { name?: string }>(a: T, b: T) => compare(a.name!, b.name!)

/**
 * Validates a run_steps call against the run and splits its new steps into one
 * batch per connected component of their inputs and after. Every batch key
 * hashes its batch, so sending the same call again returns the same steps.
 */
export function plan(steps: StepCall[], rationale: string | undefined, run: RunIndex) {
  const errors: string[] = []
  const entries = new Map<string, Entry>()
  steps.forEach((call, index) => {
    const label = `steps[${index}] (${call.name})`
    const fail = (message: string) => errors.push(`${label}: ${message}`)
    if (entries.has(call.name)) {
      return fail("the name appears twice in this call")
    }
    const entry = parse(call, index, label, run, fail)
    if (entry) entries.set(call.name, entry)
  })

  const fresh = [...entries.values()].filter((e) => e.state === "new")
  for (const entry of fresh) {
    resolve(entry, entries, run, (message) => errors.push(`${entry.label}: ${message}`))
  }
  const cyclic = cycle(fresh, entries)
  if (cyclic) {
    errors.push(`the steps' inputs and after form a cycle through ${quote(cyclic)}`)
  }

  const existing = new Map<number, RunStep>()
  for (const e of entries.values()) {
    if (e.state === "existing") existing.set(e.index, e.prev!)
  }
  const same = [...entries.values()].filter((e) => e.state === "same")
  for (const e of same) {
    const producers = e.inputs.flatMap(([, ref]) => ("step" in ref ? [ref.step] : []))
    for (const name of [...producers, ...e.after]) {
      if (name !== e.call.name && entries.get(name)?.state === "same") e.deps.add(name)
    }
  }
  for (const group of connected(same, entries)) {
    const attempts = original(group, run)
    if (attempts) {
      group.forEach((e, i) => existing.set(e.index, attempts[i]!))
    } else {
      errors.push(...different(group, run))
    }
  }

  if (errors.length > 0) {
    const order = (e: string) => Number(e.match(/^steps\[(\d+)\]/)?.[1] ?? Infinity)
    errors.sort((a, b) => order(a) - order(b))
    throw new Error(
      `No steps were started. Fix these and call run_steps again:\n${errors.join("\n")}`
    )
  }
  return { components: components(fresh, entries, rationale, run), existing }
}

/** Checks one step of a call on its own, or undefined when it has no usable kind. */
function parse(
  call: StepCall,
  index: number,
  label: string,
  run: RunIndex,
  fail: (message: string) => void
): Entry | undefined {
  const prev = run.latest.get(call.name)
  const given = kinds.filter((k) => call[k] !== undefined)
  if (given.length > 1 || (given.length === 0 && !(call.retry && prev))) {
    fail(
      given.length === 0 && prev
        ? "give bash, python or agent, or set retry: true to rerun the step unchanged"
        : "give exactly one of bash, python or agent"
    )
    return undefined
  }
  if (call.model !== undefined && call.agent === undefined) {
    fail("model applies only to agent steps")
  }
  const outputs = (call.outputs ?? []).map((o) => o.replace(/\/$/, ""))
  outputs.forEach((o, j) => {
    if (outputs.indexOf(o) !== j) fail(`output ${quote(o)} is declared twice`)
    if (o === "log") fail(`"${call.name}/log" is the step's log. Choose another output name`)
    if (o === "transcript" && call.agent !== undefined) {
      fail('a sub-agent stores its transcript as output "transcript". Choose another name')
    }
  })
  const inputs: Input[] = []
  for (const [name, value] of Object.entries(call.inputs ?? {})) {
    const ref = parseRef(value)
    if (ref) inputs.push([name, ref])
    else fail(`input ${quote(name)}: ${notARef(value)}`)
  }
  let state: Entry["state"] = "new"
  if (prev && !call.retry) {
    state = "same"
  } else if (prev && !isFinished(prev)) {
    state = "existing"
  }
  const entry: Entry = {
    index,
    label,
    call,
    prev,
    state,
    retryOf: state === "new" ? prev?.id : undefined,
    kind: given[0],
    inputs: inputs.sort(([a], [b]) => compare(a, b)),
    declared: call.agent !== undefined ? [...outputs, "transcript"] : outputs,
    after: [...new Set(call.after ?? [])].sort(),
    deps: new Set(),
  }
  if (state === "new" && entry.kind === undefined) {
    rerun(entry, run, fail)
  }
  return entry
}

/** Links a new step to the new steps it reads or waits for, and checks the others. */
function resolve(
  entry: Entry,
  entries: Map<string, Entry>,
  run: RunIndex,
  fail: (message: string) => void
) {
  // A name refers to the attempt this call starts, else to the latest one.
  const external = (name: string, what: string): RunStep | undefined => {
    const step = run.latest.get(name)
    if (!step) {
      fail(`${what}: ${unknownName(run, name)}`)
      return undefined
    }
    const attempt = `attempt ${run.attemptOf(step)}`
    if (step.status === "Failed" || step.status === "Canceled") {
      const drop = what.startsWith("after") ? "dependency" : "input"
      const ended = step.status === "Failed" ? "failed" : "was canceled"
      fail(
        `${what}: step ${quote(name)} ${ended} (${attempt}). Retry it in this call with retry: true, or drop this ${drop}`
      )
      return undefined
    }
    if (step.status !== "Succeeded") {
      fail(
        `${what}: step ${quote(name)} is ${step.status} (${attempt}). A step from an earlier call must have succeeded first: wait for it, then send this step`
      )
      return undefined
    }
    return step
  }
  for (const [name, ref] of entry.inputs) {
    if ("upload" in ref) {
      continue
    }
    const what = `input ${quote(name)}`
    if (ref.step === entry.call.name) {
      fail(`${what}: a step cannot take its own output`)
      continue
    }
    const sibling = entries.get(ref.step)
    let declared: string[]
    if (sibling?.state === "new") {
      entry.deps.add(ref.step)
      declared = sibling.declared
    } else {
      const step = external(ref.step, what)
      if (!step) {
        continue
      }
      declared = step.outputs.map((o) => o.name)
    }
    const missing = "output" in ref ? missingOutput(ref.step, declared, ref.output) : undefined
    if (missing) {
      fail(`${what}: ${missing}`)
    }
  }
  for (const name of entry.after) {
    if (name === entry.call.name) {
      fail("after: a step cannot wait for itself")
    } else if (entries.get(name)?.state === "new") {
      entry.deps.add(name)
    } else {
      external(name, `after ${quote(name)}`)
    }
  }
}

/** Fills a rerun's inputs and after from its latest attempt, unless the call gives them. */
function rerun(entry: Entry, run: RunIndex, fail: (message: string) => void) {
  const prev = entry.prev!
  const inherited: Input[] = []
  const read = new Set<string>()
  for (const { name, from } of prev.inputs ?? []) {
    if (from.upload !== undefined) {
      inherited.push([name, { upload: from.upload }])
      continue
    }
    const producer = from.step_id === undefined ? undefined : run.byId.get(from.step_id)
    const output = from.log ? "log" : from.output
    if (!producer || output === undefined) {
      return fail(
        "its latest attempt reads a file this run no longer has. Give its full definition"
      )
    }
    const step = producer.name
    const ref: Ref = output === "log" ? { step, log: true } : { step, output }
    inherited.push([name, ref])
    read.add(step)
  }
  if (entry.call.inputs === undefined) {
    entry.inputs = inherited
  }
  if (entry.call.after === undefined) {
    entry.after = prev.depends_on.filter((name) => !read.has(name)).sort()
  }
  if (entry.call.outputs === undefined) {
    entry.declared = prev.outputs.map((o) => o.name)
  }
}

/**
 * The attempts an earlier call started for group, if that call was identical:
 * a batch holding an attempt of each name whose key is the group's hash.
 */
function original(group: Entry[], run: RunIndex) {
  const names = new Set(group.map((e) => e.call.name))
  const all = [...run.byId.values()]
  for (const first of all.filter((s) => s.name === group[0]!.call.name)) {
    const inBatch = all.filter((s) => s.batch_id === first.batch_id)
    const attempts = group.map((e) => inBatch.find((s) => s.name === e.call.name))
    if (!attempts.every((s) => s !== undefined)) {
      continue
    }
    const key = run.batches.find((b) => b.id === first.batch_id)?.batch_key
    if (batchKey(group.map((e, i) => definition(e, names, run, attempts[i]))) === key) {
      return attempts
    }
  }
  return undefined
}

function different(group: Entry[], run: RunIndex) {
  const names = new Set(group.map((e) => e.call.name))
  const batches = new Set(group.map((e) => e.prev!.batch_id))
  const others = [...run.latest.values()]
    .filter((s) => batches.has(s.batch_id) && !names.has(s.name))
    .map((s) => s.name)
  const together =
    others.length > 0
      ? ` It started together with ${others.join(", ")}: to repeat that call, send them all unchanged.`
      : ""
  return group.map(
    (e) =>
      `${e.label}: a step named ${quote(e.call.name)} already exists (attempt ${run.attemptOf(e.prev!)}, ${e.prev!.status}) with a different definition. Set retry: true to start a new attempt with this definition, or choose a new name.${together}`
  )
}

function cycle(fresh: Entry[], entries: Map<string, Entry>) {
  const state = new Map<Entry, "visiting" | "done">()
  const visit = (e: Entry): string | undefined => {
    state.set(e, "visiting")
    for (const name of e.deps) {
      const next = entries.get(name)!
      if (state.get(next) === "visiting") return name
      const found = state.has(next) ? undefined : visit(next)
      if (found) return found
    }
    state.set(e, "done")
  }
  for (const e of fresh) {
    const found = state.has(e) ? undefined : visit(e)
    if (found) return found
  }
}

/** Splits group into the connected components of its steps' deps. */
function connected(group: Entry[], entries: Map<string, Entry>) {
  const parent = new Map(group.map((e) => [e, e]))
  const root = (e: Entry): Entry => (parent.get(e) === e ? e : root(parent.get(e)!))
  for (const e of group) {
    for (const name of e.deps) parent.set(root(e), root(entries.get(name)!))
  }
  const parts = new Map<Entry, Entry[]>()
  for (const e of group) {
    const part = parts.get(root(e))
    if (part) part.push(e)
    else parts.set(root(e), [e])
  }
  return [...parts.values()]
}

function components(
  fresh: Entry[],
  entries: Map<string, Entry>,
  rationale: string | undefined,
  run: RunIndex
) {
  return connected(fresh, entries).map((group): Component => {
    const names = new Set(group.map((e) => e.call.name))
    const steps = group.map((e) => definition(e, names, run))
    const why = rationale ?? `Run ${[...names].join(", ")}`
    return {
      indexes: group.map((e) => e.index).sort((a, b) => a - b),
      request: {
        batch_key: batchKey(steps),
        rationale: why.slice(0, 500),
        steps: steps.sort(byName),
      },
    }
  })
}

/**
 * The gateway definition of a step whose component holds local. Checked
 * against an earlier attempt, it reads the attempts that attempt read.
 */
function definition(e: Entry, local: Set<string>, run: RunIndex, earlier?: RunStep) {
  const read = new Map<string, string>()
  for (const { from } of earlier?.inputs ?? []) {
    const producer = from.step_id === undefined ? undefined : run.byId.get(from.step_id)
    if (producer) read.set(producer.name, producer.id)
  }
  const from = (ref: Ref): ArtifactRef => {
    if ("upload" in ref) return { upload: ref.upload }
    const step = local.has(ref.step)
      ? { step: ref.step }
      : { step_id: read.get(ref.step) ?? run.latest.get(ref.step)?.id ?? ref.step }
    return "log" in ref ? { ...step, log: true } : { ...step, output: ref.output }
  }
  const retryOf = earlier ? earlier.retry_of : e.retryOf
  const def: StepDefinition = {
    name: e.call.name,
    ...(retryOf === undefined ? {} : { retry_of: retryOf }),
    inputs: e.inputs.map(([name, ref]) => ({ name, from: from(ref) })),
    depends_on: e.after.filter((name) => local.has(name)),
  }
  const source = e.kind === undefined ? undefined : e.call[e.kind]!
  switch (e.kind) {
    case "bash":
    case "python":
      def.kind = "script"
      def.script = { interpreter: e.kind === "bash" ? "bash" : "python3", source: source! }
      break
    case "agent":
      def.kind = "subagent"
      def.subagent = {
        prompt: source!,
        ...(e.call.model === undefined ? {} : { model: e.call.model }),
      }
      break
  }
  if (e.kind !== undefined || e.call.outputs !== undefined) {
    def.outputs = (e.call.outputs ?? [])
      .map((o) =>
        o.endsWith("/")
          ? { name: o.slice(0, -1), type: "directory" as const }
          : { name: o, type: "file" as const }
      )
      .sort(byName)
  }
  if (e.kind !== undefined || e.call.timeout !== undefined) {
    def.timeout_seconds = e.call.timeout ?? DEFAULT_TIMEOUT
  }
  return def
}

/** Hashes a batch independent of step order, so the same call gets the same key. */
export function batchKey(steps: StepDefinition[]) {
  const canonical = JSON.stringify([...steps].sort(byName))
  return "rs-" + createHash("sha256").update(canonical).digest("hex")
}

function seconds(step: RunStep) {
  if (step.started_at === undefined) return undefined
  const end = step.completed_at === undefined ? Date.now() : Date.parse(step.completed_at)
  return `${Math.max(0, Math.round((end - Date.parse(step.started_at)) / 1000))}s`
}

/** A summary line, then one entry per step with its name and attempt. */
export function renderSteps(
  summary: string,
  run: RunIndex,
  steps: RunStep[],
  notified: string[] = []
) {
  const render = (step: RunStep) => {
    const exit =
      step.exit_code === undefined || !isFinished(step) ? undefined : `exit ${step.exit_code}`
    const facts = [exit, seconds(step)].filter(Boolean)
    const reason = [
      step.reason,
      step.queue_position === undefined ? undefined : `queue position ${step.queue_position}`,
    ].filter(Boolean)
    const lines = [
      `- ${step.name} #${run.attemptOf(step)} [${step.status}]` +
        (facts.length > 0 ? ` (${facts.join(", ")})` : "") +
        (reason.length > 0 ? `: ${reason.join(", ")}` : "") +
        (notified.includes(step.id) ? " (also reported in a <step-results> message)" : ""),
    ]
    if (step.outputs.length > 0) {
      lines.push(`  outputs: ${step.outputs.map((o) => `${step.name}/${o.name}`).join(", ")}`)
    }
    if (step.result !== undefined) {
      lines.push(`  result: ${step.result}`)
    }
    return lines.join("\n")
  }
  return [summary, ...steps.map(render)].filter(Boolean).join("\n")
}

/** Whether a wait for steps is over: one finished for any, every one for all. */
export function waitOver(steps: (RunStep | undefined)[], until: Until) {
  return until === "any" ? steps.some(done) : steps.every(done)
}

export function waitSummary(steps: (RunStep | undefined)[], names: string[], until: Until) {
  const running = names.filter((_, i) => !done(steps[i]))
  if (running.length === 0) {
    return `All ${names.length} finished.`
  }
  const summary = `${names.length - running.length} of ${names.length} finished; still running: ${running.join(", ")}.`
  if (waitOver(steps, until)) {
    return summary
  }
  return `${summary} Do not wait for them again: start any other work you have, then end your turn. A <step-results> message wakes you when they finish.`
}

/**
 * Polls the steps until the wait is over or seconds pass, then receives them,
 * which keeps a <step-results> message from repeating them. Polling claims
 * nothing, so an aborted wait loses no result.
 */
export async function waitFor(run: Run, targets: Target[], until: Until, timeout: number) {
  const ids = targets.map((target) => target.id)
  const deadline = Date.now() + Math.min(timeout, MAX_WAIT_SECONDS) * 1000
  let current = await readSteps(run)
  const steps = () => ids.map((id) => current.byId.get(id))
  while (!waitOver(steps(), until) && Date.now() < deadline) {
    await setTimeout(Math.min(pollMilliseconds, deadline - Date.now()), undefined, {
      signal: run.signal,
    })
    current = await readSteps(run)
  }
  const summary = waitSummary(
    steps(),
    targets.map((target) => target.name),
    until
  )
  return { ...(await receive(run, ids)), summary, run: current }
}

interface Target {
  id: string
  name: string
}

/** A step the gateway accepted but does not show yet. */
export function accepted({ id, name }: Target, retryOf?: string): RunStep {
  return {
    id,
    name,
    batch_id: id.split(".")[0]!,
    node_name: "",
    kind: "script",
    status: "Queued",
    depends_on: [],
    outputs: [],
    timeout_seconds: 0,
    created_at: "",
    retry_of: retryOf,
  }
}

/** Claims the finished steps of ids for this session and returns them all. */
export async function receive(run: Run, ids: string[]) {
  const steps: RunStep[] = []
  const notified: string[] = []
  for (let i = 0; i < ids.length; i += receiveLimit) {
    const result = await receiveSteps({
      ...run,
      body: { step_ids: ids.slice(i, i + receiveLimit) },
      throwOnError: false,
    })
    if (!result.data) {
      throw gatewayError("Receiving steps", result.error)
    }
    steps.push(...result.data.steps)
    notified.push(...result.data.notified)
  }
  const order = new Map(ids.map((id, i) => [id, i]))
  steps.sort((a, b) => order.get(a.id)! - order.get(b.id)!)
  return { steps, notified }
}
