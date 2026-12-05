"use client"

import * as React from "react"
import {
  Handle,
  Position,
  type Edge,
  type EdgeTypes,
  type Node,
  type NodeProps,
  type NodeTypes,
  type Viewport,
  useReactFlow,
} from "@xyflow/react"
import { useReducedMotion } from "motion/react"
import { Canvas } from "@/components/ai-elements/canvas"
import { Controls } from "@/components/ai-elements/controls"
import { GraphEdge } from "@/components/ai-elements/edge"
import type { BatchView, RunView } from "@/components/blocks/workflow/run-view"
import { Status, statuses } from "@/components/status"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import type { RunStep, StepStatus, WorkflowEdge } from "@/lib/gateway/client"
import {
  card,
  edgeCounts,
  edgeStyle,
  RoleIcon,
  stepRole,
  type Role,
} from "@/components/blocks/workflow/graph"
import { cn } from "@/lib/utils"
import { stageStatus } from "./run-steps"

type StepCardData = {
  name: string
  status: StepStatus
  reason?: string
  superseded: boolean
  selected: boolean
  entering: boolean
}
type StepNode = Node<StepCardData, "step">
type StageNode = Node<
  {
    name: string
    role: Role
    status: ReturnType<typeof stageStatus>
    steps: number
    width: number
    selected: boolean
  },
  "stage"
>
type BatchNode = Node<{ label: string; rationale: string; width: number }, "batch">
type GraphNode = StepNode | StageNode | BatchNode

const nodeWidth = 176
const nodeHeight = 44
const rowGap = 8
const columnGap = 24
const batchGap = 40
const maxRows = 16
const stageWidth = 232
const stageHeight = 64
const batchTop = stageHeight + 16
const stepsTop = batchTop + 24
const stageGap = 40
// Branch labels sit at edge midpoints, so labelled workflows spread their ranks.
const rankGap = { plain: 96, labelled: 176 }

const nodeTypes = { step: StepCard, stage: StageCard, batch: BatchLabel } satisfies NodeTypes
const edgeTypes = { stage: GraphEdge } satisfies EdgeTypes
const fit = { minZoom: 0.6, maxZoom: 1, padding: "4.5%" } as const

function stepColumns({ rows }: BatchView) {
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
    const level = columns.filter((column) => depth.get(column[0]?.id ?? "") === depth.get(step.id))
    const last = level.at(-1)
    if (last && last.length < maxRows) last.push(step)
    else columns.push([step])
  }
  return { byName, columns }
}

// Stages sit in columns by their depth in the workflow, each above its batches.
// Batches and steps keep model order, so a node moves only when a stage before
// it gains batches. Finished stages keep their place.
// Unchanged nodes keep their object, so xyflow re-renders only changed nodes.
function layout(
  view: RunView,
  workflowEdges: readonly WorkflowEdge[],
  entering: ReadonlySet<string>,
  selectedStage: string | undefined,
  selectedStep: string | undefined,
  cache: Map<string, { key: string; node: GraphNode }>,
  edgeCache: Map<string, { key: string; edge: Edge }>
) {
  const cached = <T extends GraphNode>(node: T, key = JSON.stringify(node)) => {
    const hit = cache.get(node.id)
    if (hit?.key === key) return hit.node
    cache.set(node.id, { key, node })
    return node
  }
  const nodes: GraphNode[] = []
  const edges: Edge[] = []
  const edge = (next: Edge) => {
    const key = JSON.stringify(next)
    let hit = edgeCache.get(next.id)
    if (hit?.key !== key) {
      hit = { key, edge: next }
      edgeCache.set(next.id, hit)
    }
    edges.push(hit.edge)
  }

  // A stage's depth is its longest path from an entry stage. One relaxation
  // pass per stage is exact for an acyclic workflow and bounds a cyclic one.
  const rank = new Map(view.stages.map((stage) => [stage.node.name, 0]))
  for (const _ of view.stages) {
    for (const { source, target } of workflowEdges) {
      const next = (rank.get(source) ?? 0) + 1
      if (next > (rank.get(target) ?? next)) rank.set(target, next)
    }
  }
  const counts = edgeCounts(workflowEdges)
  const blocks = view.stages.map((stage) => {
    let width = 0
    let rows = 0
    const batches = stage.batches.map((batch) => {
      const { byName, columns } = stepColumns(batch)
      const placed = { batch, byName, columns, x: width ? width + batchGap : 0 }
      width = placed.x + columns.length * (nodeWidth + columnGap) - columnGap
      rows = Math.max(rows, ...columns.map((column) => column.length))
      return placed
    })
    return {
      stage,
      batches,
      width: Math.max(stageWidth, width),
      height: rows ? stepsTop + rows * (nodeHeight + rowGap) - rowGap : stageHeight,
    }
  })

  const gap = workflowEdges.some((edge) => edge.branch_label) ? rankGap.labelled : rankGap.plain
  let x = 0
  for (const level of [...new Set(rank.values())].sort((a, b) => a - b)) {
    let y = 0
    let width = 0
    for (const block of blocks.filter((block) => rank.get(block.stage.node.name) === level)) {
      const { stage } = block
      nodes.push(
        cached({
          id: `stage:${stage.node.name}`,
          type: "stage",
          position: { x, y },
          data: {
            name: stage.node.name,
            role: stepRole(counts(stage.node.name)),
            status: stageStatus(stage),
            steps: stage.steps,
            width: block.width,
            selected: stage.node.name === selectedStage && !selectedStep,
          },
        })
      )
      for (const { batch, byName, columns, x: offset } of block.batches) {
        nodes.push(
          cached({
            id: `batch:${batch.batch.id}:${stage.node.name}`,
            type: "batch",
            position: { x: x + offset, y: y + batchTop },
            data: {
              label: `Batch ${batch.number}`,
              rationale: batch.batch.rationale,
              width: columns.length * (nodeWidth + columnGap) - columnGap,
            },
            selectable: false,
          })
        )
        columns.forEach((column, index) =>
          column.forEach((step, row) => {
            const data: StepCardData = {
              name: step.name,
              status: step.status,
              reason: step.reason,
              superseded: view.supersededBy.has(step.id),
              selected: step.id === selectedStep,
              entering: entering.has(step.id),
            }
            const position = {
              x: x + offset + index * (nodeWidth + columnGap),
              y: y + stepsTop + row * (nodeHeight + rowGap),
            }
            nodes.push(
              cached(
                { id: step.id, type: "step", position, data },
                JSON.stringify([position, data])
              )
            )
            for (const name of step.depends_on) {
              const source = byName.get(name)
              if (source)
                edge({ id: `${source.id}>${step.id}`, source: source.id, target: step.id })
            }
            if (step.retry_of) {
              edge({
                id: `${step.retry_of}~${step.id}`,
                source: step.retry_of,
                target: step.id,
                style: { ...edgeStyle, strokeDasharray: "4 3" },
              })
            }
          })
        )
      }
      y += block.height + stageGap
      width = Math.max(width, block.width)
    }
    x += width + gap
  }

  const phases = new Map(view.stages.map((stage) => [stage.node.name, stage.status?.phase]))
  for (const { source, target, branch_label } of workflowEdges) {
    if (!phases.has(source) || !phases.has(target)) continue
    edge({
      id: `stage:${source}>${target}`,
      type: "stage",
      source: `stage:${source}`,
      target: `stage:${target}`,
      label: branch_label || undefined,
      ...(phases.get(target) === "Skipped" ? { style: { ...edgeStyle, strokeOpacity: 0.2 } } : {}),
    })
  }
  return { nodes, edges }
}

export default function RunGraph({
  view,
  edges: workflowEdges,
  entering,
  selectedStage,
  selectedStep,
  onSelectStage,
  onSelectStep,
}: {
  view: RunView
  edges: readonly WorkflowEdge[]
  entering: ReadonlySet<string>
  selectedStage?: string
  selectedStep?: string
  onSelectStage: (stage: string) => void
  onSelectStep: (step: string) => void
}) {
  const [cache] = React.useState(() => new Map<string, { key: string; node: GraphNode }>())
  const [edgeCache] = React.useState(() => new Map<string, { key: string; edge: Edge }>())
  const { nodes, edges } = React.useMemo(
    () => layout(view, workflowEdges, entering, selectedStage, selectedStep, cache, edgeCache),
    [view, workflowEdges, entering, selectedStage, selectedStep, cache, edgeCache]
  )
  // A selection made before the graph opened keeps the viewport. Otherwise it follows the run.
  const [focus] = React.useState(
    selectedStep ?? (selectedStage ? `stage:${selectedStage}` : undefined)
  )
  const [following, setFollowing] = React.useState(!focus)
  const moveStart = React.useRef<Viewport>({ x: 0, y: 0, zoom: 1 })
  const batches = view.stages
    .flatMap((stage) => stage.batches.map((batch) => ({ stage: stage.node.name, ...batch })))
    .sort((a, b) => a.number - b.number)
  // The two newest batches under their stages, else the stages at work, else the whole run.
  const frontier = (
    batches.length
      ? batches
          .slice(-2)
          .flatMap(({ stage, rows }) => [
            `stage:${stage}`,
            ...rows.flatMap((row) =>
              row.type === "step" ? [row.step.id] : row.steps.map((step) => step.id)
            ),
          ])
      : view.stages
          .filter((stage) => stage.status?.phase === "Running")
          .map((stage) => `stage:${stage.node.name}`)
  ).join(" ")
  return (
    <div className="h-full min-h-[32rem]">
      <Canvas
        nodes={nodes}
        edges={edges}
        nodeTypes={nodeTypes}
        edgeTypes={edgeTypes}
        deleteKeyCode={null}
        nodesDraggable={false}
        nodesConnectable={false}
        onlyRenderVisibleElements
        minZoom={0.1}
        maxZoom={1.5}
        fitViewOptions={{ ...fit, nodes: focus ? [{ id: focus }] : undefined }}
        defaultEdgeOptions={{ style: edgeStyle }}
        onNodeClick={(_, node) => {
          if (node.type === "step") onSelectStep(node.id)
          if (node.type === "stage") onSelectStage(node.data.name)
        }}
        onMoveStart={(_, viewport) => {
          moveStart.current = viewport
        }}
        onMoveEnd={(event, { x, y, zoom }) => {
          const start = moveStart.current
          // A click also starts a move, so only a real pan or zoom stops following.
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
        ...fit,
        nodes: frontier ? frontier.split(" ").map((id) => ({ id })) : undefined,
        duration: reduced ? 0 : 200,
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
        "flex h-[44px] w-[176px] flex-col justify-center gap-1 px-3",
        card(selected),
        superseded && "opacity-50",
        entering &&
          "duration-180 motion-safe:animate-in motion-safe:fade-in motion-safe:slide-in-from-bottom-1"
      )}
    >
      <Handle type="target" position={Position.Left} className="opacity-0!" isConnectable={false} />
      <span className="truncate text-[13px] leading-none font-medium">{name}</span>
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

function StageCard({ data: { name, role, status, steps, width, selected } }: NodeProps<StageNode>) {
  return (
    <div
      className={cn("flex cursor-pointer items-center gap-3 px-3", card(selected))}
      style={{ width, height: stageHeight }}
    >
      <Handle type="target" position={Position.Left} className="opacity-0!" isConnectable={false} />
      <RoleIcon role={role} />
      <span className="flex min-w-0 flex-1 flex-col gap-0.5">
        <span className="flex items-center gap-2">
          <span className="truncate text-[15px] font-medium">{name}</span>
          {steps ? (
            <span className="ml-auto shrink-0 text-[11px] text-muted-foreground tabular-nums">
              {steps} {steps === 1 ? "step" : "steps"}
            </span>
          ) : null}
        </span>
        <Status {...status} className="text-[13px]" />
      </span>
      <Handle
        type="source"
        position={Position.Right}
        className="opacity-0!"
        isConnectable={false}
      />
    </div>
  )
}

function BatchLabel({ data: { label, rationale, width } }: NodeProps<BatchNode>) {
  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <p className="cursor-default truncate text-xs text-muted-foreground" style={{ width }}>
          <span className="font-medium">{label}</span> · {rationale}
        </p>
      </TooltipTrigger>
      <TooltipContent>{rationale}</TooltipContent>
    </Tooltip>
  )
}
