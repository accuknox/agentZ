"use client"

import * as React from "react"
import dagre from "@dagrejs/dagre"
import {
  BotIcon,
  FlagIcon,
  HammerIcon,
  MergeIcon,
  PlayIcon,
  ScrollTextIcon,
  SplitIcon,
  XIcon,
  type LucideIcon,
} from "lucide-react"
import {
  Handle,
  MarkerType,
  Panel,
  Position,
  useReactFlow,
  useViewportStore,
  type Edge as FlowEdge,
  type EdgeTypes,
  type Node as FlowNode,
  type NodeProps as FlowNodeProps,
  type NodeTypes,
} from "@xyflow/react"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Canvas } from "@/components/ai-elements/canvas"
import { Controls } from "@/components/ai-elements/controls"
import { GraphEdge } from "@/components/ai-elements/edge"
import { cn } from "@/lib/utils"
import type {
  Workflow as WorkflowDefinition,
  WorkflowEdge,
  WorkflowNode,
} from "@/lib/gateway/client"

type Role = keyof typeof roles
type StepData = { node: WorkflowNode; role: Role; incoming: boolean; outgoing: boolean }
type StepNode = FlowNode<StepData, "step">
type Layout = { nodes: StepNode[]; edges: FlowEdge[]; width: number; height: number }

// Every node has the same box, so dagre lays the graph out once, before the first paint.
const nodeWidth = 240
const nodeHeight = 60
const padding = 32
// Below this zoom step names stop being readable, so a wide graph opens at its entry instead.
const readableZoom = 0.8
const labelWidth = 160
const edgeColor = "color-mix(in oklab, var(--muted-foreground) 50%, transparent)"

const roles = {
  start: { icon: PlayIcon, label: "Start", tone: "bg-success/12 text-success" },
  branch: { icon: SplitIcon, label: "Branch", tone: "bg-warning/14 text-warning-foreground" },
  join: { icon: MergeIcon, label: "Join", tone: "bg-chart-4/12 text-chart-4" },
  end: { icon: FlagIcon, label: "End", tone: "bg-chart-5/12 text-chart-5" },
  step: { icon: BotIcon, label: "Step", tone: "bg-primary/10 text-primary" },
} satisfies Record<string, { icon: LucideIcon; label: string; tone: string }>

const nodeTypes = { step: StepCard } satisfies NodeTypes
const edgeTypes = { static: GraphEdge } satisfies EdgeTypes

export default function Workflow({ workflow }: { workflow: WorkflowDefinition }) {
  const layout = React.useMemo(() => layoutWorkflow(workflow), [workflow])
  const [selected, setSelected] = React.useState<string>()
  const [positioned, setPositioned] = React.useState(false)
  const nodes = React.useMemo(
    () => layout.nodes.map((node) => (node.id === selected ? { ...node, selected: true } : node)),
    [layout, selected]
  )
  const step = layout.nodes.find((node) => node.id === selected)?.data

  return (
    <div className="relative flex min-h-0 flex-1 overflow-hidden border-t bg-sidebar">
      <div className="pointer-events-none absolute inset-0 bg-[radial-gradient(circle,var(--color-sidebar-border)_1px,transparent_1px)] bg-size-[14px_14px] opacity-35" />
      <Canvas
        aria-label="Workflow graph"
        className={cn(
          "bg-transparent transition-opacity duration-200",
          positioned ? "opacity-100" : "opacity-0"
        )}
        edges={layout.edges}
        edgeTypes={edgeTypes}
        fitView={false}
        maxZoom={1.5}
        minZoom={0.2}
        nodes={nodes}
        nodesConnectable={false}
        nodesDraggable={false}
        nodeTypes={nodeTypes}
        onNodeClick={(_, node) => setSelected(node.id)}
        onPaneClick={() => setSelected(undefined)}
      >
        <InitialViewport layout={layout} onPositioned={() => setPositioned(true)} />
        <Controls position="bottom-left" showInteractive={false} />
        {step ? (
          <StepPanel
            step={step}
            branches={workflow.edges.filter((edge) => edge.source === step.node.name)}
            onClose={() => setSelected(undefined)}
          />
        ) : null}
      </Canvas>
    </div>
  )
}

/** Fits a graph that stays readable; otherwise opens at readable zoom on its entry. */
function InitialViewport({ layout, onPositioned }: { layout: Layout; onPositioned: () => void }) {
  const width = useViewportStore((state) => state.width)
  const height = useViewportStore((state) => state.height)
  const { setViewport } = useReactFlow()
  const done = React.useRef(false)

  React.useEffect(() => {
    if (done.current || !width || !height) return
    done.current = true
    const fit = Math.min(
      (width - 2 * padding) / layout.width,
      (height - 2 * padding) / layout.height,
      1
    )
    const zoom = Math.max(fit, readableZoom)
    void setViewport({
      x: fit >= readableZoom ? (width - layout.width * zoom) / 2 : padding,
      y: Math.max((height - layout.height * zoom) / 2, padding),
      zoom,
    })
    onPositioned()
  }, [height, layout, onPositioned, setViewport, width])

  return null
}

function StepCard({ data, selected }: FlowNodeProps<StepNode>) {
  const role = roles[data.role]
  const skills = data.node.preferred_skills?.length ?? 0
  const tools = data.node.preferred_tools?.length ?? 0

  return (
    <div
      className={cn(
        "flex items-center gap-3 rounded-lg border bg-background px-3 shadow-xs transition-[border-color,box-shadow] duration-150 hover:border-foreground/25 dark:bg-card",
        selected && "border-primary ring-3 ring-primary/20 hover:border-primary"
      )}
      style={{ width: nodeWidth, height: nodeHeight }}
    >
      {data.incoming ? (
        <Handle position={Position.Left} type="target" className="opacity-0" />
      ) : null}
      {data.outgoing ? (
        <Handle position={Position.Right} type="source" className="opacity-0" />
      ) : null}
      <span
        aria-label={role.label}
        className={cn("flex size-8 shrink-0 items-center justify-center rounded-md", role.tone)}
        role="img"
      >
        <role.icon aria-hidden className="size-4" />
      </span>
      <span className="flex min-w-0 flex-1 flex-col">
        <span className="flex items-center gap-2">
          <span className="truncate text-sm font-medium">{data.node.name}</span>
          <span className="ml-auto flex shrink-0 items-center gap-1.5 text-[11px] text-muted-foreground tabular-nums">
            {skills ? (
              <span className="flex items-center gap-0.5" aria-label={`${skills} preferred skills`}>
                <ScrollTextIcon aria-hidden className="size-3" />
                {skills}
              </span>
            ) : null}
            {tools ? (
              <span className="flex items-center gap-0.5" aria-label={`${tools} preferred tools`}>
                <HammerIcon aria-hidden className="size-3" />
                {tools}
              </span>
            ) : null}
          </span>
        </span>
        <span className="truncate text-xs text-muted-foreground">{data.node.goal}</span>
      </span>
    </div>
  )
}

function StepPanel({
  step,
  branches,
  onClose,
}: {
  step: StepData
  branches: WorkflowEdge[]
  onClose: () => void
}) {
  const role = roles[step.role]
  const { node } = step

  return (
    <Panel
      position="top-right"
      className="m-4 max-h-[calc(100%-2rem)] w-[min(24rem,calc(100vw-2rem))] animate-in overflow-x-hidden overflow-y-auto rounded-lg border border-border/70 bg-card/90 p-4 shadow-xl shadow-black/10 backdrop-blur-md duration-200 fade-in slide-in-from-right-2 supports-backdrop-filter:bg-card/76"
    >
      <div className="flex flex-col gap-4">
        <div className="flex items-start gap-3">
          <span
            className={cn("flex size-8 shrink-0 items-center justify-center rounded-md", role.tone)}
          >
            <role.icon aria-hidden className="size-4" />
          </span>
          <div className="flex min-w-0 flex-1 flex-col gap-0.5">
            <h3 className="truncate text-sm font-medium">{node.name}</h3>
            <p className="text-xs text-muted-foreground">{role.label}</p>
          </div>
          <Button
            aria-label="Close step details"
            type="button"
            variant="ghost"
            size="icon-sm"
            onClick={onClose}
          >
            <XIcon />
          </Button>
        </div>
        <Section title="Goal">{node.goal}</Section>
        <Section title="Instructions">{node.instructions}</Section>
        <Section title="Done criteria">{node.done_criteria}</Section>
        {branches.length > 1 ? (
          <Section title="Branches">
            <ul className="flex flex-col gap-2">
              {branches.map((edge) => (
                <li key={edge.target} className="flex flex-col gap-0.5">
                  <span className="font-medium">
                    {edge.branch_label || edge.target}
                    <span className="font-normal text-muted-foreground"> → {edge.target}</span>
                  </span>
                  {edge.condition_summary ? (
                    <span className="text-muted-foreground">{edge.condition_summary}</span>
                  ) : null}
                </li>
              ))}
            </ul>
          </Section>
        ) : null}
        <Preferences icon={ScrollTextIcon} items={node.preferred_skills} title="Preferred skills" />
        <Preferences icon={HammerIcon} items={node.preferred_tools} title="Preferred tools" />
      </div>
    </Panel>
  )
}

function Section({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <div className="flex flex-col gap-1">
      <p className="text-xs font-medium text-muted-foreground">{title}</p>
      <div className="text-sm">{children}</div>
    </div>
  )
}

function Preferences({
  icon: Icon,
  items,
  title,
}: {
  icon: LucideIcon
  items?: string[]
  title: string
}) {
  if (!items?.length) return null
  return (
    <Section title={title}>
      <div className="flex flex-wrap gap-1.5">
        {items.map((item) => (
          <Badge key={item} variant="secondary">
            <Icon aria-hidden />
            {item}
          </Badge>
        ))}
      </div>
    </Section>
  )
}

function layoutWorkflow(workflow: WorkflowDefinition): Layout {
  const incoming = new Map<string, number>()
  const outgoing = new Map<string, number>()
  for (const edge of workflow.edges) {
    incoming.set(edge.target, (incoming.get(edge.target) ?? 0) + 1)
    outgoing.set(edge.source, (outgoing.get(edge.source) ?? 0) + 1)
  }
  const graph = new dagre.graphlib.Graph()
  graph.setGraph({ rankdir: "LR", nodesep: 24, ranksep: 64 })
  for (const node of workflow.nodes) {
    graph.setNode(node.name, { width: nodeWidth, height: nodeHeight })
  }
  // Sized labels make dagre widen only the gaps that carry a branch label.
  for (const edge of workflow.edges) {
    const label = branchLabel(edge)
    graph.setEdge(
      edge.source,
      edge.target,
      label ? { width: Math.min(labelWidth, label.length * 7 + 24), height: 24 } : {}
    )
  }
  dagre.layout(graph)

  const nodes = workflow.nodes.map((node): StepNode => {
    const { x, y } = graph.node(node.name)
    const into = incoming.get(node.name) ?? 0
    const out = outgoing.get(node.name) ?? 0
    return {
      id: node.name,
      type: "step",
      position: { x: x - nodeWidth / 2, y: y - nodeHeight / 2 },
      data: {
        node,
        incoming: into > 0,
        outgoing: out > 0,
        role:
          into === 0
            ? "start"
            : out > 1
              ? "branch"
              : into > 1
                ? "join"
                : out === 0
                  ? "end"
                  : "step",
      },
    }
  })
  const edges = workflow.edges.map((edge, index): FlowEdge => ({
    id: `${edge.source}->${edge.target}:${index}`,
    source: edge.source,
    target: edge.target,
    type: "static",
    markerEnd: { type: MarkerType.ArrowClosed, width: 16, height: 16, color: edgeColor },
    style: { stroke: edgeColor, strokeWidth: 1.5 },
    label: branchLabel(edge) ? (
      <span
        className="block truncate font-medium text-foreground"
        style={{ maxWidth: labelWidth - 16 }}
      >
        {branchLabel(edge)}
      </span>
    ) : undefined,
  }))
  const { width = 0, height = 0 } = graph.graph()
  return { nodes, edges, width, height }
}

const branchLabel = (edge: WorkflowEdge) => edge.branch_label || edge.condition_summary
