"use client"

import * as React from "react"
import dagre from "@dagrejs/dagre"
import type { GraphLabel as DagreGraphLabel, NodeLabel as DagreNodeLabel } from "@dagrejs/dagre"
import { HammerIcon, ScrollTextIcon, XIcon } from "lucide-react"
import {
  Handle,
  Panel,
  Position,
  type EdgeTypes,
  type NodeTypes,
  useNodesInitialized,
  useNodesState,
  useReactFlow,
  type Edge as FlowEdge,
  type Node as FlowNode,
  type NodeProps as FlowNodeProps,
} from "@xyflow/react"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Canvas } from "@/components/ai-elements/canvas"
import { Controls } from "@/components/ai-elements/controls"
import { GraphEdge } from "@/components/ai-elements/edge"
import { Card, CardContent } from "@/components/ui/card"
import { cn } from "@/lib/utils"
import type { Workflow as WorkflowDefinition, WorkflowNode } from "@/lib/gateway/client"

type WorkflowNodeData = {
  handles: {
    source: boolean
    target: boolean
  }
  node: WorkflowNode
}

type WorkflowCanvasNode = FlowNode<WorkflowNodeData, "workflow">

type WorkflowCanvasEdge = FlowEdge<Record<string, never>, "static">

type DagrePositionedNode = DagreNodeLabel & { x: number; y: number }

const fallbackNodeWidth = 304
const fallbackNodeHeight = 112
const nodeMarginX = 28
const nodeMarginY = 28
const rankSep = 136
const nodeSep = 88
const fitViewPadding = 0.05
// Branch labels sit at edge midpoints, so ranks spread to fit the label's max width (12rem).
const labeledRankSep = 232

const workflowEdgeTypes = {
  static: GraphEdge,
} satisfies EdgeTypes

const workflowNodeTypes = {
  workflow: WorkflowCanvasNodeCard,
} satisfies NodeTypes

export default function Workflow({ workflow }: { workflow: WorkflowDefinition }) {
  const edges = React.useMemo(() => toCanvasEdges(workflow), [workflow])
  const initialNodes = React.useMemo(() => toCanvasNodes(workflow), [workflow])
  const [nodes, setNodes, onNodesChange] = useNodesState(initialNodes)
  const [selectedNodeId, setSelectedNodeId] = React.useState<string | null>(null)

  const selectedNode = React.useMemo(() => {
    return nodes.find((node) => node.id === selectedNodeId) ?? null
  }, [nodes, selectedNodeId])
  const selectedWorkflowNode = selectedNode?.data.node ?? null

  return (
    <div className="relative flex min-h-0 flex-1 overflow-hidden border-t bg-sidebar">
      <div className="pointer-events-none absolute inset-0">
        <div className="absolute inset-0 bg-[radial-gradient(circle,var(--color-sidebar-border)_1px,transparent_1px)] bg-size-[14px_14px] opacity-35" />
        <div className="absolute inset-x-0 top-0 h-32 bg-linear-to-b from-background/22 to-transparent" />
      </div>
      <Canvas
        className="bg-transparent"
        edges={edges}
        edgeTypes={workflowEdgeTypes}
        fitViewOptions={{ padding: fitViewPadding }}
        maxZoom={2}
        minZoom={0.2}
        nodes={nodes}
        nodesDraggable
        nodeTypes={workflowNodeTypes}
        onPaneClick={() => {
          setSelectedNodeId(null)
        }}
        onNodeClick={(_, node) => {
          setSelectedNodeId(node.id)
        }}
        onNodesChange={onNodesChange}
        zoomOnPinch
        zoomOnScroll
      >
        <WorkflowAutoLayout setNodes={setNodes} workflow={workflow} />
        <Controls position="bottom-left" showInteractive={false} />
        {selectedWorkflowNode ? (
          <Panel
            position="top-right"
            className="m-4 max-h-[calc(100%-2rem)] w-[min(24rem,calc(100vw-2rem))] animate-in overflow-x-hidden overflow-y-auto rounded-lg border border-border/70 bg-card/90 p-4 shadow-xl shadow-black/10 backdrop-blur-md duration-200 fade-in slide-in-from-right-2 supports-backdrop-filter:bg-card/76"
          >
            <div className="flex flex-col gap-4">
              <div className="flex items-start justify-between gap-3">
                <div className="flex min-w-0 flex-col gap-1">
                  <h3 className="text-sm font-medium">{selectedWorkflowNode.name}</h3>
                  <p className="text-sm text-muted-foreground">{selectedWorkflowNode.goal}</p>
                </div>
                <Button
                  aria-label="Close workflow node details"
                  type="button"
                  variant="ghost"
                  size="sm"
                  onClick={() => {
                    setSelectedNodeId(null)
                  }}
                >
                  <XIcon />
                </Button>
              </div>
              <Section title="Instructions" value={selectedWorkflowNode.instructions} />
              <Section title="Done criteria" value={selectedWorkflowNode.done_criteria} />
              <PreferenceList
                emptyLabel="No preferred skills"
                icon={<ScrollTextIcon className="size-3.5" />}
                items={selectedWorkflowNode.preferred_skills}
                title="Preferred skills"
              />
              <PreferenceList
                emptyLabel="No preferred tools"
                icon={<HammerIcon className="size-3.5" />}
                items={selectedWorkflowNode.preferred_tools}
                title="Preferred tools"
              />
            </div>
          </Panel>
        ) : null}
      </Canvas>
    </div>
  )
}

function WorkflowAutoLayout({
  setNodes,
  workflow,
}: {
  setNodes: ReturnType<typeof useNodesState<WorkflowCanvasNode>>[1]
  workflow: WorkflowDefinition
}) {
  const nodesInitialized = useNodesInitialized()
  const reactFlow = useReactFlow<WorkflowCanvasNode, WorkflowCanvasEdge>()
  const lastMeasuredLayoutSignatureRef = React.useRef<string | null>(null)
  const fitViewport = React.useEffectEvent(async () => {
    await reactFlow.fitView({
      duration: 200,
      maxZoom: 0.9,
      padding: fitViewPadding,
    })
  })

  React.useEffect(() => {
    lastMeasuredLayoutSignatureRef.current = null
  }, [workflow])

  React.useEffect(() => {
    if (!nodesInitialized) {
      return
    }

    const measuredNodes = reactFlow.getNodes()
    const measuredLayoutSignature = getMeasuredLayoutSignature(measuredNodes)
    if (measuredLayoutSignature === null) {
      return
    }
    if (lastMeasuredLayoutSignatureRef.current === measuredLayoutSignature) {
      return
    }

    const layoutedNodes = applyWorkflowLayout(workflow, measuredNodes)
    lastMeasuredLayoutSignatureRef.current = measuredLayoutSignature
    setNodes(layoutedNodes)
    requestAnimationFrame(() => {
      void fitViewport()
    })
  }, [nodesInitialized, reactFlow, setNodes, workflow])

  return null
}

function WorkflowCanvasNodeCard({ data, selected }: FlowNodeProps<WorkflowCanvasNode>) {
  const skillCount = data.node.preferred_skills?.length ?? 0
  const toolCount = data.node.preferred_tools?.length ?? 0

  return (
    <Card
      className={cn(
        "node-container relative size-full h-auto w-[19rem] gap-0 rounded-xl border-border/80 bg-secondary p-0 shadow-none transition-[background-color,border-color,box-shadow,transform,opacity] duration-200 ease-out",
        "hover:-translate-y-0.5 hover:border-primary/35",
        selected && "border-2 border-primary/65"
      )}
    >
      {data.handles.target ? <Handle position={Position.Left} type="target" /> : null}
      {data.handles.source ? <Handle position={Position.Right} type="source" /> : null}
      <CardContent className="flex flex-col gap-2.5 px-4 py-3.5">
        <p className="truncate text-sm font-semibold tracking-normal">{data.node.name}</p>
        <div className="flex items-center gap-4 text-sm font-medium text-muted-foreground">
          <span
            className="inline-flex items-center gap-1.5"
            aria-label={`Preferred skills: ${skillCount}`}
          >
            <ScrollTextIcon className="size-4 text-chart-1" />
            <span className="font-mono text-foreground/90">x{skillCount}</span>
          </span>
          <span
            className="inline-flex items-center gap-1.5"
            aria-label={`Preferred tools: ${toolCount}`}
          >
            <HammerIcon className="size-4 text-chart-2" />
            <span className="font-mono text-foreground/90">x{toolCount}</span>
          </span>
        </div>
      </CardContent>
    </Card>
  )
}

function Section({
  title,
  value,
  clamp = false,
}: {
  title: string
  value: string
  clamp?: boolean
}) {
  return (
    <div className="flex flex-col gap-1">
      <p className="text-xs font-medium tracking-wide text-muted-foreground">{title}</p>
      <p className={clamp ? "line-clamp-3 text-sm" : "text-sm"}>{value}</p>
    </div>
  )
}

function PreferenceList({
  items,
  emptyLabel,
  icon,
  title,
}: {
  items?: Array<string>
  emptyLabel: string
  icon: React.ReactNode
  title: string
}) {
  const totalItems = items?.length ?? 0

  return (
    <div className="flex flex-col gap-2">
      <p className="text-xs font-medium tracking-wide text-muted-foreground">{title}</p>
      <div className="flex flex-wrap gap-2">
        {totalItems > 0 ? (
          <>
            <span className="inline-flex h-5 items-center text-muted-foreground" aria-hidden="true">
              {icon}
            </span>
            {(items ?? []).map((item) => (
              <Badge key={item} variant="secondary">
                {item}
              </Badge>
            ))}
          </>
        ) : (
          <span className="text-sm text-muted-foreground">{emptyLabel}</span>
        )}
      </div>
    </div>
  )
}

function toCanvasNodes(workflow: WorkflowDefinition): WorkflowCanvasNode[] {
  return applyWorkflowLayout(
    workflow,
    workflow.nodes.map((node) => ({
      data: {
        handles: {
          source: false,
          target: false,
        },
        node,
      },
      id: node.name,
      position: {
        x: 0,
        y: 0,
      },
      type: "workflow",
    }))
  )
}

function toCanvasEdges(workflow: WorkflowDefinition): WorkflowCanvasEdge[] {
  return workflow.edges.map((edge, index) => ({
    id: `${edge.source}->${edge.target}:${index}`,
    label:
      edge.branch_label || edge.condition_summary ? (
        <span className="flex max-w-48 flex-col gap-0.5 text-left">
          {edge.branch_label ? (
            <span className="font-medium text-foreground">{edge.branch_label}</span>
          ) : null}
          {edge.condition_summary ? (
            <span className="line-clamp-3">{edge.condition_summary}</span>
          ) : null}
        </span>
      ) : undefined,
    source: edge.source,
    target: edge.target,
    type: "static",
  }))
}

function applyWorkflowLayout(
  workflow: WorkflowDefinition,
  nodes: WorkflowCanvasNode[]
): WorkflowCanvasNode[] {
  const graph = new dagre.graphlib.Graph<DagreGraphLabel, DagrePositionedNode>()
  const outgoingCounts = new Map<string, number>()
  const incomingTargets = new Set<string>()
  const nodeById = new Map(nodes.map((node) => [node.id, node]))

  graph.setDefaultEdgeLabel(() => ({}))
  graph.setGraph({
    align: "UL",
    nodesep: nodeSep,
    rankdir: "LR",
    ranksep: workflow.edges.some((edge) => edge.branch_label || edge.condition_summary)
      ? labeledRankSep
      : rankSep,
  })

  for (const node of workflow.nodes) {
    const existingNode = nodeById.get(node.name)
    const dimensions = getNodeDimensions(existingNode)
    outgoingCounts.set(node.name, 0)
    graph.setNode(node.name, {
      width: dimensions.width + nodeMarginX,
      height: dimensions.height + nodeMarginY,
      x: 0,
      y: 0,
    })
  }

  for (const edge of workflow.edges) {
    outgoingCounts.set(edge.source, (outgoingCounts.get(edge.source) ?? 0) + 1)
    incomingTargets.add(edge.target)
    graph.setEdge(edge.source, edge.target)
  }

  dagre.layout(graph)

  return workflow.nodes.map((node) => {
    const layout = graph.node(node.name)
    const existingNode = nodeById.get(node.name)
    const { height, width } = getNodeDimensions(existingNode)

    return {
      ...existingNode,
      data: {
        handles: {
          source: (outgoingCounts.get(node.name) ?? 0) > 0,
          target: incomingTargets.has(node.name),
        },
        node,
      },
      id: node.name,
      position: {
        x: layout.x - width / 2,
        y: layout.y - height / 2,
      },
      type: "workflow",
    } satisfies WorkflowCanvasNode
  })
}

function getMeasuredLayoutSignature(nodes: WorkflowCanvasNode[]): string | null {
  if (nodes.length === 0) {
    return ""
  }

  const measuredDimensions: string[] = []
  for (const node of nodes) {
    const width = node.measured?.width
    const height = node.measured?.height
    if (typeof width !== "number" || typeof height !== "number") {
      return null
    }

    measuredDimensions.push(`${node.id}:${width}x${height}`)
  }

  return measuredDimensions.join("|")
}

function getNodeDimensions(node: WorkflowCanvasNode | undefined): {
  height: number
  width: number
} {
  return {
    height: node?.measured?.height ?? fallbackNodeHeight,
    width: node?.measured?.width ?? fallbackNodeWidth,
  }
}
