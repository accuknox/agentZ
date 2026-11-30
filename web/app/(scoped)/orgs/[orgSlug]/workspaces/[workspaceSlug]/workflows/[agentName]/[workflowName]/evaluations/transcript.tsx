"use client"

import { useState } from "react"
import { Brain, CircleAlert, User, Wrench } from "lucide-react"
import type {
  EvaluationEvidenceReference,
  EvaluationTranscriptSession,
  SessionMessageAssistantTool,
  SessionMessageInfo,
  SessionStructuredError,
} from "@/lib/gateway/client"
import { describeMessageError } from "@/components/blocks/chat/errors"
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
  TraceContentPanel,
} from "@/components/trace-inspector"
import { formatDurationMs, formatRecentTimestamp } from "@/lib/format"

type TranscriptStep = {
  id: string
  message: SessionMessageInfo
  tool?: SessionMessageAssistantTool
  label: string
  start: number
  end: number
  tokens: number
}

// Session markers (idle, agent and model switches, instruction updates) carry
// no evidence; the inspector shows inputs, model calls and their tools.
const labels: Partial<Record<SessionMessageInfo["type"], string>> = {
  user: "Input",
  synthetic: "Synthetic input",
  skill: "Skill",
  shell: "Shell",
  assistant: "Model call",
  compaction: "Compaction",
}

export function Transcript({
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
    const label = labels[message.type]
    if (!label) return []
    const start = message.time.created
    const step = {
      id: message.id,
      message,
      label,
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
      ...message.content
        .filter((item) => item.type === "tool")
        .map((tool) => ({
          id: tool.id,
          message,
          tool,
          label: tool.name,
          tokens: 0,
          start: tool.time.ran ?? tool.time.created,
          end: tool.time.completed ?? end,
        })),
    ]
  })
  const selected =
    steps.find((step) => step.id === selection.stepId) ??
    steps.find((step) => step.message.type === "assistant") ??
    steps[0]
  const index = selected ? steps.indexOf(selected) : 0
  const page = Math.floor(index / 25)
  const start = steps.reduce(
    (start, step) => Math.min(start, step.start),
    session.session.time.created
  )
  const end = steps.reduce((end, step) => Math.max(end, step.end), start)
  const duration = Math.max(end - start, 1)
  const assistant = selected?.message.type === "assistant" ? selected.message : undefined
  const toolCalls = assistant?.content.filter((item) => item.type === "tool") ?? []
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
          canGoNext={(page + 1) * 25 < steps.length}
          goPrevious={() => setSelection({ ...selection, stepId: steps[(page - 1) * 25]?.id })}
          goNext={() => setSelection({ ...selection, stepId: steps[(page + 1) * 25]?.id })}
        />
      }
      navigation={
        steps.length ? (
          steps
            .slice(page * 25, (page + 1) * 25)
            .map((step) => (
              <TraceInspectorRow
                key={step.id}
                id={step.id}
                label={step.label}
                icon={
                  step.tool ? <Wrench /> : step.message.type === "assistant" ? <Brain /> : <User />
                }
                selected={selected?.id === step.id}
                onClick={() => setSelection({ ...selection, stepId: step.id })}
                depth={0}
                duration={formatDurationMs(Math.max(step.end - step.start, 0))}
                tokens={step.tokens}
                hasError={
                  step.tool
                    ? step.tool.state.status === "error"
                    : (step.message.type === "assistant" && !!step.message.error) ||
                      (step.message.type === "compaction" && step.message.status === "failed") ||
                      (step.message.type === "idle" && !!step.message.error)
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
        <div className="flex flex-col gap-5">
          {selected?.tool ? (
            <TranscriptTool tool={selected.tool} />
          ) : selected ? (
            <TranscriptMessage message={selected.message} />
          ) : null}
          {!selected?.tool && toolCalls.length > 0 ? (
            <TraceContentPanel
              title="Tool calls"
              code={JSON.stringify(
                toolCalls.map((tool) => ({
                  id: tool.id,
                  name: tool.name,
                  arguments: tool.state.input,
                })),
                null,
                2
              )}
            />
          ) : null}
          {selected ? (
            <TraceContentPanel
              title="Usage"
              code={JSON.stringify(
                {
                  "session.id": session.session_id,
                  "message.id": selected.message.id,
                  "part.id": selected.tool?.id,
                  status: selected.tool?.state.status,
                  model: selected.tool ? undefined : assistant?.model,
                  finish: selected.tool ? undefined : assistant?.finish,
                  tokens: selected.tool ? undefined : assistant?.tokens,
                },
                null,
                2
              )}
            />
          ) : null}
        </div>
      </TraceInspectorDetail>
    </TraceInspectorLayout>
  )
}

function TranscriptError({ error }: { error: SessionStructuredError }) {
  const { body, label } = describeMessageError(error)
  return <TraceContentPanel title="Error" text={`${label}: ${body}`} />
}

function TranscriptMessage({ message }: { message: SessionMessageInfo }) {
  switch (message.type) {
    case "user":
      return (
        <>
          <TraceContentPanel title="Input" text={message.text} />
          {message.files?.length ? (
            <TraceContentPanel
              title="Attachments"
              code={JSON.stringify(
                message.files.map((file) => ({ name: file.name, mime: file.mime })),
                null,
                2
              )}
            />
          ) : null}
        </>
      )
    case "synthetic":
    case "system":
      return (
        <TraceContentPanel title={message.description ?? "Synthetic input"} text={message.text} />
      )
    case "skill":
      return <TraceContentPanel title={`Skill ${message.name}`} text={message.text} />
    case "shell":
      return <TraceContentPanel title={message.command} text={message.output?.output ?? ""} />
    case "assistant":
      return (
        <>
          {message.error ? <TranscriptError error={message.error} /> : null}
          {message.content.map((item, index) =>
            item.type === "tool" ? null : (
              <TraceContentPanel
                key={index}
                title={item.type === "text" ? "Output" : "Reasoning"}
                text={item.text}
              />
            )
          )}
        </>
      )
    case "compaction":
      return message.status === "failed" ? (
        <TranscriptError error={message.error} />
      ) : (
        <TraceContentPanel title="Context compacted" text={message.summary} />
      )
    case "idle":
      return message.error ? (
        <TranscriptError error={message.error} />
      ) : (
        <p className="text-sm text-muted-foreground">Run {message.outcome}.</p>
      )
    case "agent-switched":
      return <TraceContentPanel title="Agent" text={message.agent} />
    case "model-switched":
      return (
        <TraceContentPanel title="Model" text={`${message.model.providerID}/${message.model.id}`} />
      )
    case "location-switched":
      return <TraceContentPanel title="Location" text={message.location.directory} />
  }
}

function TranscriptTool({ tool: { state } }: { tool: SessionMessageAssistantTool }) {
  if (state.status === "streaming" || state.status === "running") {
    return (
      <>
        <TraceContentPanel
          title="Tool arguments"
          code={state.status === "streaming" ? state.input : JSON.stringify(state.input, null, 2)}
        />
        <p className="text-sm text-muted-foreground">Tool {state.status} when recorded.</p>
      </>
    )
  }
  const content = state.content ?? []
  const text = content.flatMap((item) => (item.type === "text" ? [item.text] : [])).join("\n")
  const files = content.filter((item) => item.type === "file")
  return (
    <>
      <TraceContentPanel title="Tool arguments" code={JSON.stringify(state.input, null, 2)} />
      {text ? <TraceContentPanel title="Tool result" text={text} /> : null}
      {files.length ? (
        <TraceContentPanel
          title="Attachments"
          code={JSON.stringify(
            files.map((file) => ({ name: file.name, mime: file.mime })),
            null,
            2
          )}
        />
      ) : null}
      {state.status === "error" ? <TranscriptError error={state.error} /> : null}
    </>
  )
}
