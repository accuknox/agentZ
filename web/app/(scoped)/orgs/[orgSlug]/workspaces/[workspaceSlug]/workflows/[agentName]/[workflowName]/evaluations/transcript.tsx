"use client"

import { useState, type ReactNode } from "react"
import { Brain, CircleAlert, User, Wrench } from "lucide-react"
import type {
  EvaluationEvidenceReference,
  EvaluationTranscriptSession,
  SessionMessageAssistantTool,
  SessionMessageInfo,
} from "@/lib/gateway/client"
import { projectTimeline } from "@/components/blocks/transcript/timeline"
import { Transcript } from "@/components/blocks/transcript/transcript"
import { Alert, AlertDescription } from "@/components/ui/alert"
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { TablePagination } from "@/components/table-pagination"
import {
  TraceInspectorLayout,
  TraceInspectorRow,
  TraceInspectorDetail,
  TraceTokenMeter,
} from "@/components/trace-inspector"
import { formatDurationMs, formatRecentTimestamp } from "@/lib/format"

type TranscriptStep = {
  id: string
  // The conversation's key for this step, matched by the transcript renderer.
  key: string
  message: SessionMessageInfo
  tool?: SessionMessageAssistantTool
  label: string
  icon: ReactNode
  start: number
  end: number
  tokens: number
}

const pageSize = 25

// Steps follow what the conversation shows: inputs, model calls, their tools
// and compactions.
const kinds: Partial<Record<SessionMessageInfo["type"], { label: string; icon: ReactNode }>> = {
  user: { label: "Input", icon: <User /> },
  synthetic: { label: "Synthetic input", icon: <User /> },
  assistant: { label: "Model call", icon: <Brain /> },
  compaction: { label: "Compaction", icon: <User /> },
}

export function ExecutionTranscript({
  sessions,
  reference,
}: {
  sessions: EvaluationTranscriptSession[]
  reference?: EvaluationEvidenceReference
}) {
  const [selection, setSelection] = useState(() => ({
    sessionId: reference?.session_id ?? sessions[0]?.session_id,
    stepId: reference?.part_id ?? reference?.message_id,
  }))
  const session = sessions.find((item) => item.session_id === selection.sessionId) ?? sessions[0]
  if (!session) return <p className="p-6 text-sm text-muted-foreground">No transcript available.</p>

  const steps = session.messages.flatMap<TranscriptStep>((message) => {
    const kind = kinds[message.type]
    if (!kind) return []
    const start = message.time.created
    const step = {
      ...kind,
      id: message.id,
      key: message.id,
      message,
      start,
      end: start,
      tokens: 0,
    }
    if (message.type !== "assistant") return [step]
    const end = message.time.completed ?? start
    const tokens = message.tokens
    return [
      {
        ...step,
        end,
        tokens: tokens
          ? tokens.input + tokens.output + tokens.reasoning + tokens.cache.read + tokens.cache.write
          : 0,
      },
      ...message.content.flatMap((item, index) =>
        item.type === "tool"
          ? [
              {
                id: item.id,
                key: `${message.id}:${index}`,
                message,
                tool: item,
                label: item.name,
                icon: <Wrench />,
                tokens: 0,
                start: item.time.ran ?? item.time.created,
                end: item.time.completed ?? end,
              },
            ]
          : []
      ),
    ]
  })
  const { rows } = projectTimeline({
    messages: session.messages,
    isBusy: false,
    showWork: true,
    showSynthetic: true,
  })
  const selected =
    steps.find((step) => step.id === selection.stepId) ??
    steps.find((step) => step.message.type === "assistant") ??
    steps[0]
  const index = selected ? steps.indexOf(selected) : 0
  const page = Math.floor(index / pageSize)
  const start = steps.reduce(
    (start, step) => Math.min(start, step.start),
    session.session.time.created
  )
  const end = steps.reduce((end, step) => Math.max(end, step.end), start)
  const duration = Math.max(end - start, 1)
  const assistant = selected?.message.type === "assistant" ? selected.message : undefined
  const missingReference =
    reference &&
    !sessions.some(
      (item) =>
        item.session_id === reference.session_id &&
        item.messages.some(
          (message) =>
            message.id === reference.message_id &&
            (!reference.part_id ||
              (message.type === "assistant" &&
                message.content.some(
                  (content) => content.type === "tool" && content.id === reference.part_id
                )))
        )
    )

  return (
    <TraceInspectorLayout
      title={
        sessions.length > 1 ? (
          <Select
            value={session.session_id}
            onValueChange={(sessionId) => setSelection({ sessionId, stepId: undefined })}
          >
            <SelectTrigger
              aria-label="Transcript session"
              size="sm"
              className="max-w-48 border-0 bg-transparent shadow-none"
            >
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectGroup>
                {sessions.map((item, index) => (
                  <SelectItem key={item.session_id} value={item.session_id}>
                    {index === 0 ? "Execution" : `Session ${index + 1}`}
                  </SelectItem>
                ))}
              </SelectGroup>
            </SelectContent>
          </Select>
        ) : (
          "Execution"
        )
      }
      pagination={
        <TablePagination
          canGoPrevious={page > 0}
          canGoNext={(page + 1) * pageSize < steps.length}
          goPrevious={() =>
            setSelection({ ...selection, stepId: steps[(page - 1) * pageSize]?.id })
          }
          goNext={() => setSelection({ ...selection, stepId: steps[(page + 1) * pageSize]?.id })}
        />
      }
      navigation={
        steps.length ? (
          steps
            .slice(page * pageSize, (page + 1) * pageSize)
            .map((step) => (
              <TraceInspectorRow
                key={step.id}
                id={step.id}
                label={step.label}
                icon={step.icon}
                selected={selected?.id === step.id}
                onClick={() => setSelection({ ...selection, stepId: step.id })}
                depth={0}
                duration={formatDurationMs(Math.max(step.end - step.start, 0))}
                tokens={step.tokens}
                hasError={
                  step.tool
                    ? step.tool.state.status === "error"
                    : (step.message.type === "assistant" && !!step.message.error) ||
                      (step.message.type === "compaction" && step.message.status === "failed")
                }
                timelineClass={step.tool ? "bg-chart-4" : "bg-chart-1"}
                durationPercent={(Math.max(step.end - step.start, 0) / duration) * 100}
                offsetPercent={((step.start - start) / duration) * 100}
              />
            ))
        ) : (
          <p className="px-5 py-10 text-sm text-muted-foreground">No messages recorded.</p>
        )
      }
    >
      <TraceInspectorDetail
        title={selected?.label ?? "Execution"}
        started={
          selected ? formatRecentTimestamp(new Date(selected.start).toISOString()) : undefined
        }
        duration={
          selected ? formatDurationMs(Math.max(selected.end - selected.start, 0)) : undefined
        }
        tokens={selected?.tokens}
      >
        {missingReference ? (
          <Alert variant="destructive" className="mb-5">
            <CircleAlert />
            <AlertDescription>The cited step is not in the retained transcript.</AlertDescription>
          </Alert>
        ) : null}
        {assistant?.tokens && !selected?.tool ? (
          <TraceTokenMeter
            segments={[
              { label: "Input", value: assistant.tokens.input, colorClass: "bg-chart-1" },
              { label: "Cache read", value: assistant.tokens.cache.read, colorClass: "bg-chart-3" },
              {
                label: "Cache write",
                value: assistant.tokens.cache.write,
                colorClass: "bg-chart-2",
              },
              { label: "Output", value: assistant.tokens.output, colorClass: "bg-chart-4" },
              { label: "Reasoning", value: assistant.tokens.reasoning, colorClass: "bg-chart-5" },
            ]}
          />
        ) : null}
        <Transcript
          rows={rows}
          scope={`evaluation:${session.session_id}`}
          selected={selected?.key}
        />
      </TraceInspectorDetail>
    </TraceInspectorLayout>
  )
}
