"use client"

import * as React from "react"
import dagre from "@dagrejs/dagre"
import { HammerIcon, ScrollTextIcon, XIcon, type LucideIcon } from "lucide-react"
import {
  BaseEdge,
  EdgeLabelRenderer,
  Handle,
  Panel,
  Position,
  useReactFlow,
  useViewportStore,
  type Edge as FlowEdge,
  type EdgeProps,
  type XYPosition,
  type EdgeTypes,
  type Node as FlowNode,
  type NodeProps as FlowNodeProps,
  type NodeTypes,
} from "@xyflow/react"
import { InlineArrow } from "@/components/inline-arrow"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Canvas } from "@/components/ai-elements/canvas"
import { Controls } from "@/components/ai-elements/controls"
import { cn } from "@/lib/utils"
import type {
  Workflow as WorkflowDefinition,
  WorkflowEdge,
  WorkflowNode,
} from "@/lib/gateway/client"
import { card, edgeCounts, edgeStyle, RoleIcon, roles, stepRole, type Role } from "./graph"

type Direction = "LR" | "TB"
type StepData = {
  node: WorkflowNode
  role: Role
  incoming: boolean
  outgoing: boolean
  direction: Direction
}
type StepNode = FlowNode<StepData, "step">
type RouteData = { route: XYPosition[]; vertical: boolean; labelAt?: XYPosition }
type RouteEdge = FlowEdge<RouteData, "route">
type Layout = { nodes: StepNode[]; edges: RouteEdge[]; width: number; height: number }

// Every node has the same box, so dagre lays the graph out before the first paint.
const nodeWidth = 232
const nodeHeight = 64
const padding = 32
// Step names are unreadable below this zoom, so a large graph opens at its entry instead.
const readableZoom = 0.7
const labelWidth = 160

const nodeTypes = { step: StepCard } satisfies NodeTypes
const edgeTypes = { route: Route } satisfies EdgeTypes

export default function Workflow({ workflow }: { workflow: WorkflowDefinition }) {
  const layouts = React.useMemo(
    () => ({ LR: layoutWorkflow(workflow, "LR"), TB: layoutWorkflow(workflow, "TB") }),
    [workflow]
  )
  const [direction, setDirection] = React.useState<Direction>()
  const layout = layouts[direction ?? "LR"]
  const moved = React.useRef(false)
  const [selected, setSelected] = React.useState<string>()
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
          direction ? "opacity-100" : "opacity-0"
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
        onMoveStart={(event) => {
          if (event) moved.current = true
        }}
        onNodeClick={(_, node) => setSelected(node.id)}
        onPaneClick={() => setSelected(undefined)}
      >
        <InitialViewport
          layouts={layouts}
          direction={direction}
          moved={moved}
          onDirection={setDirection}
        />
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

/**
 * Lays the graph top to bottom or left to right, whichever fits the canvas at
 * the larger zoom, then fits it. A graph too large to read whole opens on its
 * entry at readable zoom. Until someone moves the view, it refits whenever the
 * canvas resizes, as it does while the page header streams in.
 */
function InitialViewport({
  layouts,
  direction,
  moved,
  onDirection,
}: {
  layouts: Record<Direction, Layout>
  direction?: Direction
  moved: React.RefObject<boolean>
  onDirection: (direction: Direction) => void
}) {
  const width = useViewportStore((state) => state.width)
  const height = useViewportStore((state) => state.height)
  const { setViewport } = useReactFlow()

  React.useEffect(() => {
    if (moved.current || !width || !height) return
    const fit = (layout: Layout) =>
      Math.min((width - 2 * padding) / layout.width, (height - 2 * padding) / layout.height, 1)
    const chosen = direction ?? (fit(layouts.TB) > fit(layouts.LR) ? "TB" : "LR")
    const layout = layouts[chosen]
    const zoom = Math.max(fit(layout), readableZoom)
    const entry = layout.nodes.find((node) => node.data.role === "start")?.position ?? {
      x: 0,
      y: 0,
    }
    // Centers the graph along an axis it fits. Otherwise it centers the entry, kept within the graph.
    const place = (canvas: number, size: number, center: number) =>
      size * zoom <= canvas - 2 * padding
        ? (canvas - size * zoom) / 2
        : Math.min(padding, Math.max(canvas - padding - size * zoom, canvas / 2 - center * zoom))
    void setViewport({
      x: place(width, layout.width, entry.x + nodeWidth / 2),
      y: place(height, layout.height, entry.y + nodeHeight / 2),
      zoom,
    })
    onDirection(chosen)
  }, [direction, height, layouts, moved, onDirection, setViewport, width])

  return null
}

/** Route draws an edge along the path dagre laid out, so long edges pass between nodes. */
function Route({
  id,
  data,
  label,
  style,
  sourceX,
  sourceY,
  targetX,
  targetY,
}: EdgeProps<RouteEdge>) {
  if (!data) return null
  let from = { x: sourceX, y: sourceY }
  let path = `M${from.x},${from.y}`
  for (const to of [...data.route.slice(1, -1), { x: targetX, y: targetY }]) {
    const [c1, c2] = data.vertical
      ? [`${from.x},${(from.y + to.y) / 2}`, `${to.x},${(from.y + to.y) / 2}`]
      : [`${(from.x + to.x) / 2},${from.y}`, `${(from.x + to.x) / 2},${to.y}`]
    path += ` C${c1} ${c2} ${to.x},${to.y}`
    from = to
  }
  return (
    <>
      <BaseEdge id={id} path={path} style={style} />
      {label && data.labelAt ? (
        <EdgeLabelRenderer>
          <div
            className="pointer-events-none absolute rounded-md bg-background px-2 py-0.5 text-xs shadow-xs ring-1 ring-border dark:bg-card"
            style={{
              transform: `translate(-50%, -50%) translate(${data.labelAt.x}px, ${data.labelAt.y}px)`,
            }}
          >
            {label}
          </div>
        </EdgeLabelRenderer>
      ) : null}
    </>
  )
}

function StepCard({ data, selected }: FlowNodeProps<StepNode>) {
  const skills = data.node.preferred_skills?.length ?? 0
  const tools = data.node.preferred_tools?.length ?? 0

  return (
    <div
      className={cn("flex items-center gap-3 px-3", card(selected))}
      style={{ width: nodeWidth, height: nodeHeight }}
    >
      {data.incoming ? (
        <Handle
          position={data.direction === "TB" ? Position.Top : Position.Left}
          type="target"
          className="opacity-0"
        />
      ) : null}
      {data.outgoing ? (
        <Handle
          position={data.direction === "TB" ? Position.Bottom : Position.Right}
          type="source"
          className="opacity-0"
        />
      ) : null}
      <RoleIcon role={data.role} />
      <span className="flex min-w-0 flex-1 flex-col">
        <span className="flex items-center gap-2">
          <span className="truncate text-[15px] font-medium">{data.node.name}</span>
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
        <span className="truncate text-[13px] text-muted-foreground">{data.node.goal}</span>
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
        {branches.length > 1 || branches.some(branchLabel) ? (
          <Section title="Branches">
            <ul className="flex flex-col gap-2">
              {branches.map((edge) => (
                <li key={edge.target} className="flex flex-col gap-0.5">
                  <span className="font-medium">
                    {edge.branch_label || edge.target}
                    <span className="font-normal text-muted-foreground">
                      {" "}
                      <InlineArrow /> {edge.target}
                    </span>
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

function layoutWorkflow(workflow: WorkflowDefinition, direction: Direction): Layout {
  const counts = edgeCounts(workflow.edges)
  const graph = new dagre.graphlib.Graph()
  graph.setGraph(
    direction === "LR"
      ? { rankdir: direction, nodesep: 24, ranksep: 64 }
      : { rankdir: direction, nodesep: 28, ranksep: 40 }
  )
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
    const count = counts(node.name)
    return {
      id: node.name,
      type: "step",
      position: { x: x - nodeWidth / 2, y: y - nodeHeight / 2 },
      data: {
        node,
        direction,
        incoming: count.into > 0,
        outgoing: count.out > 0,
        role: stepRole(count),
      },
    }
  })
  const edges = workflow.edges.map((edge, index): RouteEdge => {
    const { points = [], x, y } = graph.edge(edge.source, edge.target)
    const label = branchLabel(edge)
    return {
      id: `${edge.source}->${edge.target}:${index}`,
      source: edge.source,
      target: edge.target,
      type: "route",
      data: {
        route: points,
        vertical: direction === "TB",
        labelAt: x === undefined || y === undefined ? undefined : { x, y },
      },
      style: edgeStyle,
      label: label ? (
        <span
          className="block truncate font-medium text-foreground"
          style={{ maxWidth: labelWidth - 16 }}
        >
          {label}
        </span>
      ) : undefined,
    }
  })
  const { width = 0, height = 0 } = graph.graph()
  return { nodes, edges, width, height }
}

const branchLabel = (edge: WorkflowEdge) => edge.branch_label || edge.condition_summary
