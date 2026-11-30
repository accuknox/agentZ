import type {
  RunBatch,
  RunSnapshot,
  RunStep,
  RunUpdate,
  StepKind,
} from "@/components/blocks/workflow/run-view"
import type { Workflow, WorkflowRunDetail, WorkflowRunNodePhase } from "@/lib/gateway/client"

export const workflow: Workflow = {
  lock: { locked: false, version: 3 },
  agent_name: "researcher",
  workflow_name: "daily-digest",
  title: "Daily research digest",
  summary: "Collect sources, summarize each one, and write the digest.",
  nodes: [
    ["collect", "Find and fetch every source for today's topics."],
    ["summarize", "Summarize each source in under 200 words."],
    ["report", "Merge summaries into one digest."],
    ["notify", "Escalate to on-call when the digest has critical findings."],
  ].map(([name = "", goal = ""]) => ({ name, goal, instructions: goal, done_criteria: "" })),
  edges: [
    { source: "collect", target: "summarize", branch_label: "", condition_summary: "" },
    { source: "summarize", target: "report", branch_label: "", condition_summary: "" },
    { source: "report", target: "notify", branch_label: "critical", condition_summary: "" },
  ],
  created_at: "2026-11-01T09:00:00Z",
  updated_at: "2026-11-20T09:00:00Z",
}

type PlannedStep = {
  name: string
  kind: StepKind
  depends_on?: string[]
  retry_of?: string
  fails?: string
}

type Fate = { durationMs: number; fails?: string }

const planningMs = 1400
const cancelMs = 1200

// Scripted orchestrator: the run grows batch by batch, informed by results.
export function createSimulation({
  fanout,
  speed,
  capacity = 24,
  start = Date.now(),
}: {
  fanout: number
  speed: number
  capacity?: number
  start?: number
}) {
  let seed = 7
  const random = () => {
    seed = (seed + 0x6d2b79f5) | 0
    let t = Math.imul(seed ^ (seed >>> 15), 1 | seed)
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296
  }
  const iso = (ms: number) => new Date(ms).toISOString()

  let revision = 1
  let run: WorkflowRunDetail = {
    name: "daily-digest-x7k2p",
    agent_name: workflow.agent_name,
    workflow_name: workflow.workflow_name,
    trigger_type: "Schedule",
    schedule_name: "weekday-mornings",
    inputs: { topics: ["kubernetes", "ai agents"], sources: fanout },
    timeout_seconds: 3600,
    status: "Running",
    reason: "SessionRunning",
    message: "",
    session_id: "ses_demo",
    created_at: iso(start),
    started_at: iso(start),
    node_statuses: [],
    step_counts: { total: 0, running: 0, succeeded: 0, failed: 0 },
  }
  const batches: RunBatch[] = []
  const steps = new Map<string, RunStep>()
  const fates = new Map<string, Fate>()
  const listeners = new Set<(updates: RunUpdate[]) => void>()
  let pending: RunUpdate[] = []
  let planningSince: number | undefined
  let cursor = 0
  let redoRounds = 0
  // Other runs hold the tenant's quota for a while, so the fan-out waits for capacity.
  let quotaFreeAt = 0
  const cancels: { at: number; batch?: string }[] = []

  const emitRun = (patch: Partial<WorkflowRunDetail>) => {
    run = { ...run, ...patch }
    pending.push({ type: "run", revision: ++revision, run })
  }
  const putStep = (step: RunStep) => {
    steps.set(step.id, step)
    pending.push({ type: "step", revision: ++revision, step })
  }
  const setNode = (name: string, phase: WorkflowRunNodePhase, now: number, message = "") => {
    const previous = run.node_statuses.find((status) => status.name === name)
    const next = {
      name,
      phase,
      message,
      started_at: previous?.started_at ?? iso(now),
      completed_at: phase === "Running" ? undefined : iso(now),
    }
    emitRun({
      node_statuses: previous
        ? run.node_statuses.map((status) => (status.name === name ? next : status))
        : [...run.node_statuses, next],
    })
  }

  const submit = (node: string, rationale: string, planned: PlannedStep[], now: number) => {
    const id = `b${batches.length + 1}-${Math.floor(random() * 0xfffff).toString(16)}`
    const batch = { id, rationale, created_at: iso(now) }
    batches.push(batch)
    pending.push({ type: "batch", revision: ++revision, batch })
    planned.forEach(({ fails, ...step }, index) => {
      const subagent = step.kind === "subagent"
      const durationMs = ((subagent ? 3000 : 1200) + random() * (subagent ? 6000 : 2500)) / speed
      fates.set(`${id}.${step.name}`, { durationMs, fails })
      putStep({
        ...step,
        id: `${id}.${step.name}`,
        batch_id: id,
        index,
        node_name: node,
        status: "Queued",
        depends_on: step.depends_on ?? [],
        model: subagent ? (step.retry_of ? "claude-sonnet-4-5" : "claude-haiku-4-5") : undefined,
        created_at: iso(now),
      })
    })
  }

  const outstanding = () =>
    [...steps.values()].filter((step) => step.status === "Queued" || step.status === "Running")
  const unrepairedFailures = (node: string) => {
    const redone = new Set([...steps.values()].map((step) => step.retry_of))
    return [...steps.values()].filter(
      (step) => step.node_name === node && step.status === "Failed" && !redone.has(step.id)
    )
  }

  const script: ((now: number) => void)[] = [
    (now) => {
      setNode("collect", "Running", now)
      submit(
        "collect",
        "List today's sources, fetch them, then drop duplicates before summarizing.",
        [
          { name: "list-sources", kind: "script" },
          { name: "fetch-feeds", kind: "script", depends_on: ["list-sources"] },
          { name: "dedupe", kind: "script", depends_on: ["fetch-feeds"] },
        ],
        now
      )
    },
    (now) => {
      setNode("collect", "Succeeded", now)
      setNode("summarize", "Running", now)
      quotaFreeAt = now + 4000 / speed
      submit(
        "summarize",
        `Summarize each of the ${fanout} sources in parallel; they are independent.`,
        Array.from({ length: fanout }, (_, index) => ({
          name: `summarize-${String(index + 1).padStart(3, "0")}`,
          kind: "subagent",
          fails:
            index === 4 || random() < 0.03
              ? "Context window exceeded: source is 212k tokens, model limit is 200k."
              : undefined,
        })),
        now
      )
    },
    (now) => {
      const failed = unrepairedFailures("summarize")
      if (failed.length && redoRounds < 3) {
        redoRounds++
        submit(
          "summarize",
          redoRounds === 1
            ? `Redo the ${failed.length} oversized sources with a larger context model.`
            : `Retry ${failed.map((step) => step.name).join(", ")} after chunking the source first.`,
          failed.map((step, index) => ({
            name: step.name,
            kind: step.kind,
            retry_of: step.id,
            fails:
              redoRounds === 1 && index === 0
                ? "Source still exceeds the context window after truncation."
                : undefined,
          })),
          now
        )
        cursor--
        return
      }
      setNode("summarize", failed.length ? "Failed" : "Succeeded", now)
      setNode("report", "Running", now)
      submit(
        "report",
        "Merge the summaries, then write the digest from the merged notes.",
        [
          { name: "merge-summaries", kind: "script" },
          { name: "write-digest", kind: "subagent", depends_on: ["merge-summaries"] },
        ],
        now
      )
    },
    (now) => {
      setNode("report", "Succeeded", now)
      setNode("notify", "Disabled", now, "No critical findings today.")
      emitRun({
        status: "Succeeded",
        reason: "Succeeded",
        message: "Digest written from all sources.",
        completed_at: iso(now),
      })
    },
  ]

  const settle = (step: RunStep, status: RunStep["status"], now: number, reason?: string) => {
    const subagent = step.kind === "subagent"
    putStep({
      ...step,
      status,
      reason,
      queue_position: undefined,
      completed_at: iso(now),
      tokens: subagent && status !== "Canceled" ? Math.round(2000 + random() * 38000) : undefined,
      result:
        status === "Succeeded"
          ? subagent
            ? { summary: `Key points from ${step.name.replace("summarize-", "source #")}.` }
            : { items: Math.round(random() * 400) }
          : undefined,
    })
  }

  function advance(now: number) {
    if (run.status !== "Running") return flush()

    for (const cancel of cancels.filter(({ at }) => at <= now)) {
      cancels.splice(cancels.indexOf(cancel), 1)
      for (const step of outstanding()) {
        if (!cancel.batch || step.batch_id === cancel.batch) {
          settle(step, "Canceled", now, cancel.batch ? "Batch canceled" : "Run canceled")
        }
      }
      if (!cancel.batch) {
        const current = run.node_statuses.find((status) => status.phase === "Running")
        if (current) setNode(current.name, "Failed", now, "Run canceled")
        emitRun({
          status: "Failed",
          reason: "Canceled",
          message: "Canceled from the run page.",
          completed_at: iso(now),
        })
        return flush()
      }
    }

    for (const step of steps.values()) {
      const fate = fates.get(step.id)
      if (step.status !== "Running" || !fate || !step.started_at) continue
      if (Date.parse(step.started_at) + fate.durationMs <= now) {
        settle(step, fate.fails ? "Failed" : "Succeeded", now, fate.fails)
      }
    }

    const ready: RunStep[] = []
    let running = 0
    for (const step of steps.values()) {
      if (step.status === "Running") running++
      if (step.status !== "Queued") continue
      const deps = step.depends_on.map((name) => steps.get(`${step.batch_id}.${name}`)?.status)
      if (deps.some((status) => status === "Failed" || status === "Canceled")) {
        settle(step, "Canceled", now, "A dependency did not succeed")
      } else if (deps.every((status) => status === "Succeeded")) {
        ready.push(step)
      }
    }
    let position = 0
    for (const step of ready) {
      if (now >= quotaFreeAt && running < capacity) {
        running++
        putStep({ ...step, status: "Running", queue_position: undefined, started_at: iso(now) })
      } else if (step.queue_position !== ++position) {
        putStep({ ...step, queue_position: position })
      }
    }

    if (outstanding().length || cancels.length) {
      planningSince = undefined
    } else if (planningSince === undefined) {
      planningSince = now
    } else if (now - planningSince >= planningMs / speed) {
      planningSince = undefined
      script[cursor++]?.(now)
    }
    flush()
  }

  function flush() {
    if (!pending.length) return
    const updates = pending
    pending = []
    for (const listener of listeners) listener(updates)
  }

  return {
    advance,
    snapshot: (): RunSnapshot => ({ revision, run, batches, steps: [...steps.values()] }),
    subscribe(listener: (updates: RunUpdate[]) => void) {
      listeners.add(listener)
      return () => listeners.delete(listener)
    },
    cancelRun: (now: number) => cancels.push({ at: now + cancelMs / speed }),
    cancelBatch: (batch: string, now: number) =>
      cancels.push({ at: now + cancelMs / speed, batch }),
    get finished() {
      return run.status !== "Running"
    },
  }
}

export type Simulation = ReturnType<typeof createSimulation>
