"use client"

import * as React from "react"
import {
  Handle,
  Position,
  type Edge,
  type Node,
  type NodeProps,
  type NodeTypes,
  type Viewport,
  useReactFlow,
} from "@xyflow/react"
import { useReducedMotion } from "motion/react"
import { Canvas } from "@/components/ai-elements/canvas"
import { Controls } from "@/components/ai-elements/controls"
import type { RunView, StepView } from "@/components/blocks/workflow/run-view"
import { Status, statuses } from "@/components/status"
import { cn } from "@/lib/utils"

type StepCardData = {
  name: string
  status: StepView["status"]
  reason?: string
  superseded: boolean
  selected: boolean
  entering: boolean
}
type StepNode = Node<StepCardData, "step">
type LabelNode = Node<{ title: string; detail: string }, "label">

const nodeWidth = 176
const nodeHeight = 44
const rowGap = 8
const columnGap = 24
const batchGap = 64
const maxRows = 16
const top = 64

const nodeTypes = { step: StepCard, label: Label } satisfies NodeTypes

// Model-order layout: columns follow batch creation order, so a node's position
// depends only on batches before it and never moves when the run grows.
// Unchanged steps keep their node object, so xyflow re-renders only the frontier.
function layout(
  view: RunView,
  entering: ReadonlySet<string>,
  selected: string | undefined,
  cache: Map<string, { key: string; node: StepNode }>
) {
  const nodes: (StepNode | LabelNode)[] = []
  const edges: Edge[] = []
  const batches = view.stages
    .flatMap((stage) => stage.batches.map((batch) => ({ stage: stage.node.name, ...batch })))
    .sort((a, b) => a.batch.created_at.localeCompare(b.batch.created_at))
  let x = 0
  let previousStage: string | undefined
  batches.forEach(({ stage, batch, rows }, number) => {
    const steps = rows.flatMap((row) => (row.type === "step" ? [row.step] : row.steps))
    const byName = new Map(steps.map((step) => [step.name, step]))
    const depth = new Map<string, number>()
    for (const step of steps) {
      depth.set(
        step.id,
        Math.max(
          0,
          ...step.depends_on.map((name) => (depth.get(byName.get(name)?.id ?? "") ?? -1) + 1)
        )
      )
    }
    const columns: StepView[][] = []
    for (const step of steps) {
      const level = columns.filter(
        (column) => depth.get(column[0]?.id ?? "") === depth.get(step.id)
      )
      const last = level.at(-1)
      if (last && last.length < maxRows) last.push(step)
      else columns.push([step])
    }
    nodes.push({
      id: `label:${batch.id}:${stage}`,
      type: "label",
      position: { x, y: 0 },
      data: {
        title: stage === previousStage ? "" : stage,
        detail: `Batch ${number + 1}`,
      },
      selectable: false,
    })
    previousStage = stage
    columns.forEach((column, index) =>
      column.forEach((step, row) => {
        const data: StepCardData = {
          name: step.name,
          status: step.status,
          reason: step.reason,
          superseded: step.retriedBy.length > 0,
          selected: step.id === selected,
          entering: entering.has(step.id),
        }
        const key = JSON.stringify(data)
        let cached = cache.get(step.id)
        if (cached?.key !== key) {
          const position = {
            x: x + index * (nodeWidth + columnGap),
            y: top + row * (nodeHeight + rowGap),
          }
          cached = { key, node: { id: step.id, type: "step", position, data } }
          cache.set(step.id, cached)
        }
        nodes.push(cached.node)
        for (const name of step.depends_on) {
          const source = byName.get(name)
          if (source)
            edges.push({ id: `${source.id}>${step.id}`, source: source.id, target: step.id })
        }
        if (step.retry_of) {
          edges.push({
            id: `${step.retry_of}~${step.id}`,
            source: step.retry_of,
            target: step.id,
            style: { strokeDasharray: "4 3" },
          })
        }
      })
    )
    x += columns.length * (nodeWidth + columnGap) - columnGap + batchGap
  })
  return { nodes, edges }
}

export default function RunGraph({
  view,
  entering,
  selected,
  onSelect,
}: {
  view: RunView
  entering: ReadonlySet<string>
  selected?: string
  onSelect: (step: string) => void
}) {
  const [cache] = React.useState(() => new Map<string, { key: string; node: StepNode }>())
  const { nodes, edges } = React.useMemo(
    () => layout(view, entering, selected, cache),
    [view, entering, selected, cache]
  )
  const [following, setFollowing] = React.useState(true)
  const moveStart = React.useRef<Viewport>({ x: 0, y: 0, zoom: 1 })
  const batches = view.stages.reduce((sum, stage) => sum + stage.batches.length, 0)
  return (
    <div className="h-full min-h-[32rem]" data-testid="run-graph">
      <Canvas
        nodes={nodes}
        edges={edges}
        nodeTypes={nodeTypes}
        deleteKeyCode={null}
        nodesDraggable={false}
        nodesConnectable={false}
        onlyRenderVisibleElements
        minZoom={0.1}
        maxZoom={1.5}
        fitViewOptions={{ maxZoom: 1, padding: 0.08 }}
        defaultEdgeOptions={{ style: { stroke: "var(--muted-foreground)", strokeOpacity: 0.5 } }}
        onNodeClick={(_, node) => {
          if (node.type === "step") onSelect(node.id)
        }}
        onMoveStart={(_, viewport) => {
          moveStart.current = viewport
        }}
        onMoveEnd={(event, { x, y, zoom }) => {
          const start = moveStart.current
          // A click also starts a move; only a real pan or zoom stops following.
          if (event && (start.x !== x || start.y !== y || start.zoom !== zoom)) {
            setFollowing(false)
          }
        }}
      >
        {following ? <FollowNewBatches batches={batches} /> : null}
        <Controls position="bottom-left" showInteractive={false} />
      </Canvas>
    </div>
  )
}

// Until the user pans or zooms, the viewport widens to include each new batch.
function FollowNewBatches({ batches }: { batches: number }) {
  const flow = useReactFlow()
  const reduced = useReducedMotion()
  React.useEffect(() => {
    const frame = requestAnimationFrame(() => {
      void flow.fitView({ duration: reduced ? 0 : 200, maxZoom: 1, padding: 0.08 })
    })
    return () => cancelAnimationFrame(frame)
  }, [batches, flow, reduced])
  return null
}

function StepCard({
  data: { name, status, reason, superseded, selected, entering },
}: NodeProps<StepNode>) {
  return (
    <div
      className={cn(
        "flex h-[44px] w-[176px] flex-col justify-center gap-0.5 rounded-md border bg-background px-2.5",
        selected && "border-primary ring-1 ring-primary/40",
        superseded && "opacity-50",
        entering &&
          "duration-180 motion-safe:animate-in motion-safe:fade-in motion-safe:slide-in-from-bottom-1"
      )}
    >
      <Handle type="target" position={Position.Left} className="opacity-0!" isConnectable={false} />
      <span className="truncate font-mono text-[11px] leading-none">{name}</span>
      <Status {...statuses.step[status]} message={reason} className="text-[11px]" />
      <Handle
        type="source"
        position={Position.Right}
        className="opacity-0!"
        isConnectable={false}
      />
    </div>
  )
}

function Label({ data }: NodeProps<LabelNode>) {
  return (
    <div className="pointer-events-none w-[176px] text-xs">
      <p className="h-4 font-semibold">{data.title}</p>
      <p className="text-muted-foreground">{data.detail}</p>
    </div>
  )
}
