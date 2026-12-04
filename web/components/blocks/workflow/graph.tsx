import { BotIcon, FlagIcon, MergeIcon, PlayIcon, SplitIcon, type LucideIcon } from "lucide-react"
import type { WorkflowEdge } from "@/lib/gateway/client"
import { cn } from "@/lib/utils"

export type Role = keyof typeof roles

export const roles = {
  start: { icon: PlayIcon, label: "Start", tone: "bg-success/12 text-success" },
  branch: { icon: SplitIcon, label: "Branch", tone: "bg-warning/14 text-warning-foreground" },
  join: { icon: MergeIcon, label: "Join", tone: "bg-chart-4/12 text-chart-4" },
  end: { icon: FlagIcon, label: "End", tone: "bg-chart-5/12 text-chart-5" },
  step: { icon: BotIcon, label: "Step", tone: "bg-primary/10 text-primary" },
} satisfies Record<string, { icon: LucideIcon; label: string; tone: string }>

export function edgeCounts(edges: readonly WorkflowEdge[]) {
  const incoming = new Map<string, number>()
  const outgoing = new Map<string, number>()
  for (const edge of edges) {
    incoming.set(edge.target, (incoming.get(edge.target) ?? 0) + 1)
    outgoing.set(edge.source, (outgoing.get(edge.source) ?? 0) + 1)
  }
  return (name: string) => ({ into: incoming.get(name) ?? 0, out: outgoing.get(name) ?? 0 })
}

export function stepRole({ into, out }: { into: number; out: number }): Role {
  if (into === 0) return "start"
  if (out > 1) return "branch"
  if (into > 1) return "join"
  if (out === 0) return "end"
  return "step"
}

export function RoleIcon({ role }: { role: Role }) {
  const { icon: Icon, label, tone } = roles[role]
  return (
    <span
      aria-label={label}
      className={cn("flex size-8 shrink-0 items-center justify-center rounded-md", tone)}
      role="img"
    >
      <Icon aria-hidden className="size-4" />
    </span>
  )
}

export const card = (selected: boolean) =>
  cn(
    "rounded-lg border bg-background shadow-xs transition-[border-color,box-shadow] duration-150 hover:border-foreground/25 dark:bg-card",
    selected && "border-primary ring-3 ring-primary/20 hover:border-primary"
  )

export const edgeStyle = { stroke: "var(--muted-foreground)", strokeOpacity: 0.5 }
