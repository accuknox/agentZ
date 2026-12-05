import type {
  CancelStepBatchResponse,
  GetStepsResponse,
  ReceiveStepsResponse,
  RunStep,
  StepStatus,
} from "./gateway/client/types.gen"

const finished: Record<StepStatus, boolean> = {
  Queued: false,
  Running: false,
  Succeeded: true,
  Failed: true,
  Canceled: true,
}

export const isFinished = (step: RunStep) => finished[step.status]

export function renderSteps({ batches, steps }: GetStepsResponse) {
  if (steps.length === 0) {
    return "This run has no steps yet."
  }
  return batches
    .flatMap((batch) => {
      const own = steps.filter((step) => step.batch_id === batch.id)
      if (own.length === 0) {
        return []
      }
      return [
        `Batch ${batch.id} (batch_key ${batch.batch_key}): ${batch.rationale}`,
        ...own.map((step) => renderStep(step)),
      ]
    })
    .join("\n")
}

function renderStep(step: RunStep, note = "") {
  const details = [
    step.reason,
    step.queue_position === undefined ? undefined : `queue position ${step.queue_position}`,
    step.retry_of === undefined ? undefined : `retry of ${step.retry_of}`,
    step.retried_by === undefined ? undefined : `retried by ${step.retried_by.join(", ")}`,
  ].filter((detail) => detail !== undefined)
  const exit = step.exit_code === undefined ? "" : `, exit code ${step.exit_code}`
  const lines = [
    `- ${step.id} [${step.status}] node ${step.node_name}${exit}` +
      (details.length > 0 ? `: ${details.join(", ")}` : "") +
      note,
  ]
  if (step.model !== undefined) {
    const tokens = step.tokens === undefined ? "" : `, ${step.tokens} tokens`
    lines.push(`  sub-agent: model ${step.model}${tokens}`)
  }
  if (step.outputs.length > 0) {
    lines.push(`  outputs: ${step.outputs.map(({ name, type }) => `${name} (${type})`).join(", ")}`)
  }
  if (step.result !== undefined) {
    lines.push(`  result: ${step.result}`)
  }
  return lines.join("\n")
}

export function renderReceived({ steps, notified }: ReceiveStepsResponse) {
  const running = steps.filter((step) => !isFinished(step)).length
  const summary =
    running === 0
      ? `All ${steps.length} steps finished.`
      : `Still running: ${running} of ${steps.length} steps. Wait again, or end your turn and a <step-results> message will report them when they finish.`
  return [
    summary,
    ...steps.map((step) =>
      renderStep(
        step,
        notified.includes(step.id) ? " (also reported in a <step-results> message)" : ""
      )
    ),
  ].join("\n")
}

export function renderCancel({ batch_id, steps }: CancelStepBatchResponse, confirmed: boolean) {
  if (!confirmed) {
    return `Batch ${batch_id} is canceled, but its cleanup is still under way. Call cancel_steps again to confirm. Stopping steps: ${steps.join(", ")}.`
  }
  const stopped =
    steps.length === 0 ? "Every step had already finished." : `Stopped steps: ${steps.join(", ")}.`
  return `Canceled batch ${batch_id}. None of its steps runs or holds quota any more. ${stopped}`
}
