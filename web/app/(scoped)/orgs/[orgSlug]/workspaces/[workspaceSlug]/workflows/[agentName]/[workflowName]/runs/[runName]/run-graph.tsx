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
import type { RunView } from "@/components/blocks/workflow/run-view"
import { Status, statuses } from "@/components/status"
import type { RunStep, StepStatus } from "@/lib/gateway/client"
import { cn } from "@/lib/utils"

type StepCardData = {
  name: string
  status: StepStatus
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
  cache: Map<string, { key: string; node: StepNode | LabelNode }>,
  edgeCache: Map<string, Edge>
) {
  const cached = <T extends StepNode | LabelNode>(key: string, node: T) => {
    const hit = cache.get(node.id)
    if (hit?.key === key) return hit.node
    cache.set(node.id, { key, node })
    return node
  }
  const edge = (id: string, source: string, target: string, dashed = false) => {
    let hit = edgeCache.get(id)
    if (!hit) {
      hit = { id, source, target, ...(dashed ? { style: { strokeDasharray: "4 3" } } : {}) }
      edgeCache.set(id, hit)
    }
    edges.push(hit)
  }
  const nodes: (StepNode | LabelNode)[] = []
  const edges: Edge[] = []
  const batches = view.stages
    .flatMap((stage) => stage.batches.map((batch) => ({ stage: stage.node.name, ...batch })))
    .sort((a, b) => a.number - b.number)
  let x = 0
  let previousStage: string | undefined
  for (const { stage, batch, number, rows } of batches) {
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
    const columns: RunStep[][] = []
    for (const step of steps) {
      const level = columns.filter(
        (column) => depth.get(column[0]?.id ?? "") === depth.get(step.id)
      )
      const last = level.at(-1)
      if (last && last.length < maxRows) last.push(step)
      else columns.push([step])
    }
    const title = stage === previousStage ? "" : stage
    nodes.push(
      cached(`${x}:${title}`, {
        id: `label:${batch.id}:${stage}`,
        type: "label",
        position: { x, y: 0 },
        data: { title, detail: `Batch ${number}` },
        selectable: false,
      })
    )
    previousStage = stage
    columns.forEach((column, index) =>
      column.forEach((step, row) => {
        const data: StepCardData = {
          name: step.name,
          status: step.status,
          reason: step.reason,
          superseded: view.supersededBy.has(step.id),
          selected: step.id === selected,
          entering: entering.has(step.id),
        }
        const position = {
          x: x + index * (nodeWidth + columnGap),
          y: top + row * (nodeHeight + rowGap),
        }
        nodes.push(cached(JSON.stringify(data), { id: step.id, type: "step", position, data }))
        for (const name of step.depends_on) {
          const source = byName.get(name)
          if (source) edge(`${source.id}>${step.id}`, source.id, step.id)
        }
        if (step.retry_of) edge(`${step.retry_of}~${step.id}`, step.retry_of, step.id, true)
      })
    )
    x += columns.length * (nodeWidth + columnGap) - columnGap + batchGap
  }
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
  const [cache] = React.useState(
    () => new Map<string, { key: string; node: StepNode | LabelNode }>()
  )
  const [edgeCache] = React.useState(() => new Map<string, Edge>())
  const { nodes, edges } = React.useMemo(
    () => layout(view, entering, selected, cache, edgeCache),
    [view, entering, selected, cache, edgeCache]
  )
  // A step selected before the graph opened keeps the viewport; otherwise it follows the run.
  const [focus] = React.useState(selected)
  const [following, setFollowing] = React.useState(!focus)
  const moveStart = React.useRef<Viewport>({ x: 0, y: 0, zoom: 1 })
  const frontier = view.stages
    .flatMap((stage) => stage.batches)
    .sort((a, b) => a.number - b.number)
    .slice(-2)
    .flatMap(({ rows }) => rows.flatMap((row) => (row.type === "step" ? [row.step] : row.steps)))
    .map((step) => step.id)
    .join(" ")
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
        fitViewOptions={{
          nodes: focus ? [{ id: focus }] : undefined,
          minZoom: 0.6,
          maxZoom: 1,
          padding: 0.1,
        }}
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
        {following ? <FollowFrontier frontier={frontier} /> : null}
        <Controls position="bottom-left" showInteractive={false} />
      </Canvas>
    </div>
  )
}

// Until the user pans or zooms, the viewport follows the two newest batches at a readable zoom.
function FollowFrontier({ frontier }: { frontier: string }) {
  const flow = useReactFlow()
  const reduced = useReducedMotion()
  React.useEffect(() => {
    const frame = requestAnimationFrame(() => {
      void flow.fitView({
        nodes: frontier.split(" ").map((id) => ({ id })),
        duration: reduced ? 0 : 200,
        minZoom: 0.6,
        maxZoom: 1,
        padding: 0.1,
      })
    })
    return () => cancelAnimationFrame(frame)
  }, [frontier, flow, reduced])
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
