import type * as React from "react"
import { Moon, type LucideIcon } from "lucide-react"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import type {
  AgentStatus,
  EvaluationExecution,
  GuardrailStatus,
  InferencePoolState,
  InferenceProvider,
  McpConnectionLifecycle,
  ResourceLifecycle,
  SandboxEnvironment,
  SecretState,
  StepStatus,
  WorkflowEvaluationState,
  WorkflowRunNodePhase,
  WorkflowRunStatus,
  WorkflowRunSummary,
  WorkspaceState,
} from "@/lib/gateway/client"
import { cn } from "@/lib/utils"

const ring = <circle cx="8" cy="8" r="6" />
const disc = <circle cx="8" cy="8" r="7" fill="currentColor" stroke="none" />

// Each shape stays distinct in grayscale, so colour is never the only signal.
const kinds = {
  pending: { className: "text-muted-foreground", shape: ring },
  sleeping: { className: "text-muted-foreground", icon: Moon },
  queued: {
    className: "text-muted-foreground",
    shape: <circle cx="8" cy="8" r="6" strokeDasharray="4 2.28" />,
  },
  running: {
    className: "[&>svg]:text-primary motion-safe:[&>svg]:animate-spin",
    shape: (
      <>
        <circle cx="8" cy="8" r="6" opacity={0.25} />
        <path d="M8 2a6 6 0 0 1 6 6" />
      </>
    ),
  },
  succeeded: {
    className: "[&>svg]:text-success",
    shape: (
      <>
        {disc}
        <path className="stroke-background" d="m5 8.25 2 2 4-4.5" />
      </>
    ),
  },
  failed: {
    className: "[&>svg]:text-destructive",
    shape: (
      <>
        {disc}
        <path className="stroke-background" d="m5.75 5.75 4.5 4.5m0-4.5-4.5 4.5" />
      </>
    ),
  },
  canceled: {
    className: "text-muted-foreground",
    shape: (
      <>
        {ring}
        <path d="m3.75 12.25 8.5-8.5" />
      </>
    ),
  },
  skipped: { className: "text-muted-foreground", shape: <path d="M4.5 8h7" /> },
  unacked: {
    className: "[&>svg]:text-warning-foreground",
    shape: <circle cx="8" cy="8" r="6" strokeDasharray="0 3.77" strokeWidth={2} />,
  },
} satisfies Record<
  string,
  { className: string } & ({ shape: React.ReactNode } | { icon: LucideIcon })
>

type StatusEntry = { status: keyof typeof kinds; label: string; hint?: string }

export const statuses = {
  run: {
    Pending: { status: "pending", label: "Pending" },
    Running: { status: "running", label: "Running" },
    Succeeded: { status: "succeeded", label: "Succeeded" },
    Failed: { status: "failed", label: "Failed" },
    Canceled: { status: "canceled", label: "Canceled" },
    Unacked: {
      status: "unacked",
      label: "Unacked",
      hint: "The agent stopped without reporting how the run ended. Its session shows what happened.",
    },
  } satisfies Record<WorkflowRunStatus, StatusEntry>,
  node: {
    Skipped: { status: "skipped", label: "Skipped" },
    Running: { status: "running", label: "Running" },
    Succeeded: { status: "succeeded", label: "Succeeded" },
    Failed: { status: "failed", label: "Failed" },
    Canceled: { status: "canceled", label: "Canceled" },
    Unacked: {
      status: "unacked",
      label: "Unacked",
      hint: "The agent moved on without reporting how this stage went.",
    },
  } satisfies Record<WorkflowRunNodePhase, StatusEntry>,
  evaluation: {
    queued: { status: "queued", label: "Queued" },
    running: { status: "running", label: "Running" },
    completed: { status: "succeeded", label: "Succeeded" },
    cancelled: { status: "canceled", label: "Canceled" },
  } satisfies Record<WorkflowEvaluationState, StatusEntry>,
  execution: {
    queued: { status: "queued", label: "Queued" },
    running: { status: "running", label: "Running" },
    judging: { status: "running", label: "Judging" },
    completed: { status: "succeeded", label: "Succeeded" },
    error: { status: "failed", label: "Failed" },
    cancelled: { status: "canceled", label: "Canceled" },
  } satisfies Record<EvaluationExecution["state"], StatusEntry>,
  delivery: {
    failed: { status: "failed", label: "Workflow update failed" },
    steps: { status: "failed", label: "Step results not delivered" },
  },
  agent: {
    UNSPECIFIED: { status: "pending", label: "Unknown" },
    PROGRESSING: { status: "running", label: "Getting ready" },
    IDLE: { status: "succeeded", label: "Idle" },
    SLEEPING: { status: "sleeping", label: "Sleeping" },
    WAKING: { status: "running", label: "Waking up" },
    DEGRADED: { status: "failed", label: "Couldn't wake" },
    DELETED: { status: "canceled", label: "Deleted" },
  } satisfies Record<AgentStatus, StatusEntry>,
  workspace: {
    provisioning: { status: "running", label: "Provisioning" },
    ready: { status: "succeeded", label: "Ready" },
    failed: { status: "failed", label: "Failed" },
    deleting: { status: "running", label: "Deleting" },
  } satisfies Record<WorkspaceState, StatusEntry>,
  guardrail: {
    Pending: { status: "pending", label: "Applying" },
    Ready: { status: "succeeded", label: "Configured" },
    Error: { status: "failed", label: "Error" },
  } satisfies Record<GuardrailStatus["state"], StatusEntry>,
  mcp: {
    Accepted: { status: "pending", label: "Accepted" },
    Ready: { status: "succeeded", label: "Ready" },
    Error: { status: "failed", label: "Error" },
  } satisfies Record<McpConnectionLifecycle, StatusEntry>,
  provider: {
    Accepted: { status: "pending", label: "Accepted" },
    Ready: { status: "succeeded", label: "Ready" },
    Degraded: { status: "failed", label: "Degraded" },
  } satisfies Record<InferenceProvider["state"], StatusEntry>,
  pool: {
    Accepted: { status: "pending", label: "Accepted" },
    Ready: { status: "succeeded", label: "Ready" },
    PartiallyDegraded: { status: "failed", label: "Partially degraded" },
    Degraded: { status: "failed", label: "Degraded" },
  } satisfies Record<InferencePoolState, StatusEntry>,
  secret: {
    accepted: { status: "pending", label: "Accepted" },
    ready: { status: "succeeded", label: "Ready" },
    degraded: { status: "failed", label: "Degraded" },
  } satisfies Record<SecretState, StatusEntry>,
  sandboxEnvironment: {
    building: { status: "running", label: "Building" },
    ready: { status: "succeeded", label: "Ready" },
    failed: { status: "failed", label: "Failed" },
  } satisfies Record<SandboxEnvironment["state"], StatusEntry>,
  resource: {
    Accepted: { status: "pending", label: "Accepted" },
    Ready: { status: "succeeded", label: "Ready" },
    NotReady: { status: "pending", label: "Not ready" },
    Degraded: { status: "failed", label: "Degraded" },
    Error: { status: "failed", label: "Error" },
  } satisfies Record<ResourceLifecycle, StatusEntry>,
  step: {
    Queued: { status: "queued", label: "Queued" },
    Running: { status: "running", label: "Running" },
    Succeeded: { status: "succeeded", label: "Succeeded" },
    Failed: { status: "failed", label: "Failed" },
    Canceled: { status: "canceled", label: "Canceled" },
  } satisfies Record<StepStatus, StatusEntry>,
  externalAgent: {
    awaitingLogin: { status: "pending", label: "Awaiting login" },
    disconnected: { status: "pending", label: "Disconnected" },
    connected: { status: "succeeded", label: "Connected" },
    paused: { status: "canceled", label: "Paused" },
  },
  environment: {
    awaitingValidation: { status: "pending", label: "Awaiting validation" },
    connected: { status: "succeeded", label: "Connected" },
    failing: { status: "failed", label: "Needs attention" },
    paused: { status: "canceled", label: "Paused" },
  },
  schedule: {
    paused: {
      status: "canceled",
      label: "Paused",
      hint: "A paused schedule starts no runs on its own. You can still start one with Run.",
    },
  },
  apiKey: {
    expired: { status: "canceled", label: "Expired" },
  },
} satisfies Record<string, Record<string, StatusEntry>>

export function Status({
  status,
  label,
  hint,
  message,
  className,
}: StatusEntry & { message?: string; className?: string }) {
  const kind = kinds[status]
  const detail = message?.trim()
  const body = (
    <span
      className={cn(
        "inline-flex w-fit shrink-0 items-center gap-1.5 text-xs font-medium whitespace-nowrap",
        kind.className,
        className
      )}
      data-status={status}
      tabIndex={detail || hint ? 0 : undefined}
    >
      {"icon" in kind ? (
        <kind.icon aria-hidden className="size-[1.15em] shrink-0" />
      ) : (
        <svg
          aria-hidden
          className="size-[1.15em] shrink-0"
          fill="none"
          stroke="currentColor"
          strokeLinecap="round"
          strokeLinejoin="round"
          strokeWidth={1.5}
          viewBox="0 0 16 16"
        >
          {kind.shape}
        </svg>
      )}
      {label}
    </span>
  )
  if (!detail && !hint) return body
  return (
    <Tooltip>
      <TooltipTrigger asChild>{body}</TooltipTrigger>
      <TooltipContent className="flex-col items-start wrap-break-word whitespace-pre-line">
        {hint ? <p>{hint}</p> : null}
        {detail ? <p>{detail}</p> : null}
      </TooltipContent>
    </Tooltip>
  )
}

/** runStatus names the two ways a scheduled run ends that its phase alone hides. */
export function runStatus(
  run: Pick<WorkflowRunSummary, "status" | "reason" | "quiet">
): StatusEntry {
  if (run.reason === "Skipped") {
    return { status: "failed", label: "Skipped", hint: "The run never started." }
  }
  if (run.quiet) {
    return {
      status: "succeeded",
      label: "No change",
      hint: "The run found nothing new, so it posted nothing.",
    }
  }
  return statuses.run[run.status]
}
