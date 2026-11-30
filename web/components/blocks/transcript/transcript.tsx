"use client"

import { useEffect, useRef, type ReactNode } from "react"
import { useQuery } from "@tanstack/react-query"
import { BookmarkIcon, CheckIcon, ChevronRightIcon, CircleAlert, InboxIcon } from "lucide-react"
import {
  Attachment,
  AttachmentPreview,
  Attachments,
  getAttachmentMediaCategory,
} from "@/components/ai-elements/attachments"
import { ChatMessage, MessageResponse } from "@/components/ai-elements/message"
import { CopyButton } from "@/components/interior/copy-button"
import { RelativeDateTime } from "@/components/relative-date-time"
import { Status, statuses } from "@/components/status"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import { Separator } from "@/components/ui/separator"
import type { ChatAttachment } from "@/components/blocks/chat/attachments"
import { useObjectURL } from "@/hooks/use-object-url"
import { readAgentFileRawOptions } from "@/lib/gateway/client/@tanstack/react-query.gen"
import { cn } from "@/lib/utils"
import type { TimelineRow } from "./timeline"
import { isSelected, selectedClass, WorkGroup } from "./work"

// Files are readable only where the transcript belongs to a reachable agent.
export type TranscriptAgent = {
  name: string
  workspaceId: string
  openFile: (path: string, name: string) => void
}

type RowProps = {
  // Namespaces remembered expansion state; each embedded transcript needs its own.
  scope: string
  active?: boolean
  selected?: string
  agent?: TranscriptAgent
}

export function Transcript({
  rows,
  actions,
  ...props
}: RowProps & { rows: TimelineRow[]; actions?: (row: TimelineRow) => ReactNode }) {
  const ref = useRef<HTMLDivElement>(null)
  useEffect(() => {
    ref.current?.querySelector("[data-selected]")?.scrollIntoView({ block: "nearest" })
  }, [props.selected])
  return (
    <div ref={ref} className="flex min-w-0 flex-col">
      {rows.map((row) => (
        <div key={row.key} className={row.type === "checkpoint" ? "pb-1.5" : "pb-4"}>
          <TranscriptRow row={row} actions={actions?.(row)} {...props} />
        </div>
      ))}
    </div>
  )
}

export function TranscriptRow({
  row,
  scope,
  active = false,
  selected,
  agent,
  avatar,
  actions,
}: RowProps & { row: TimelineRow; avatar?: ReactNode; actions?: ReactNode }) {
  switch (row.type) {
    case "user": {
      const marked = isSelected(row.key, selected) || row.messageID === selected
      return (
        <ChatMessage
          from="user"
          data-selected={marked || undefined}
          className={cn(marked && selectedClass)}
          avatar={avatar}
          footer={
            <>
              {row.isWaiting ? (
                <div
                  role="status"
                  className={cn("text-xs text-muted-foreground", avatar && "pe-11")}
                >
                  Waiting for the current step...
                </div>
              ) : null}
              <div
                className={cn(
                  "flex w-full max-w-[80%] items-center justify-end gap-2 text-xs tabular-nums opacity-0 transition-opacity duration-200 group-hover:opacity-100 focus-within:opacity-100",
                  avatar && "pe-11"
                )}
              >
                <RelativeDateTime value={row.createdAt} />
                <div className="flex items-center gap-0.5">
                  {row.text ? <CopyButton content={row.text} /> : null}
                  {actions}
                </div>
              </div>
            </>
          }
        >
          {row.attachments.length > 0 ? (
            <Attachments className="gap-[6px]" variant="composer">
              {row.attachments.map((attachment) => (
                <StoredAttachment key={attachment.id} attachment={attachment} agent={agent} />
              ))}
            </Attachments>
          ) : null}
          {row.text.length > 0 ? <MessageResponse>{row.text}</MessageResponse> : null}
          {row.context?.length ? (
            <Collapsible className="group/context mt-2">
              <CollapsibleTrigger className="inline-flex items-center gap-1.5 text-xs text-muted-foreground hover:text-foreground">
                <ChevronRightIcon className="size-3 group-data-[state=open]/context:rotate-90" />
                Client context
              </CollapsibleTrigger>
              <CollapsibleContent>
                <div className="mt-2 flex flex-col gap-3">
                  {row.context.map((text, index) => (
                    <pre
                      key={index}
                      className="max-h-64 overflow-auto font-mono text-xs leading-5 wrap-break-word whitespace-pre-wrap"
                    >
                      {text}
                    </pre>
                  ))}
                </div>
              </CollapsibleContent>
            </Collapsible>
          ) : null}
        </ChatMessage>
      )
    }

    case "assistant": {
      const copyText = row.entries
        .filter((entry) => entry.type === "text")
        .map((entry) => entry.content)
        .join("\n\n")
      return (
        <ChatMessage
          from="assistant"
          footer={
            <div className="mt-1.5 flex min-h-6 items-center gap-1 px-1 opacity-0 transition-opacity duration-200 group-hover:opacity-100 focus-within:opacity-100">
              {row.isStreaming ? null : (
                <>
                  <RelativeDateTime className="text-xs" value={row.createdAt} />
                  {copyText.length > 0 ? <CopyButton content={copyText} /> : null}
                  {actions}
                </>
              )}
            </div>
          }
        >
          {row.entries.map((entry) => {
            if (entry.type === "work")
              return (
                <WorkGroup
                  key={entry.key}
                  parts={entry.parts}
                  active={active && row.isStreaming && row.entries.at(-1) === entry}
                  scope={`${scope}:${row.key}`}
                  selected={selected}
                  onAgentFileOpen={agent?.openFile}
                />
              )
            const marked = isSelected(entry.key, selected)
            const mark = {
              "data-selected": marked || undefined,
              className: cn(marked && selectedClass),
            }
            if (entry.type === "text")
              return (
                <MessageResponse
                  key={entry.key}
                  agentName={agent?.name}
                  workspaceId={agent?.workspaceId}
                  onAgentFileOpen={agent?.openFile}
                  {...mark}
                >
                  {entry.content}
                </MessageResponse>
              )
            if (entry.type === "question")
              return (
                <div
                  key={entry.key}
                  {...mark}
                  className={cn("my-4 space-y-3 text-sm", mark.className)}
                >
                  {entry.questions.map(({ question }, index) => (
                    <div className="space-y-1" key={index}>
                      <p className="text-muted-foreground">{question}</p>
                      <p className="flex items-start gap-2">
                        {!entry.dismissed && entry.answers[index]?.length ? (
                          <CheckIcon
                            aria-hidden="true"
                            className="mt-0.5 size-4 shrink-0 text-muted-foreground"
                          />
                        ) : null}
                        <span>
                          {entry.dismissed
                            ? "Question dismissed"
                            : entry.answers[index]?.length
                              ? `User answered: ${entry.answers[index].join(", ")}`
                              : "Question skipped"}
                        </span>
                      </p>
                    </div>
                  ))}
                </div>
              )
            return (
              <Attachments key={entry.key} variant="grid" {...mark}>
                {entry.files.map((file, index) => {
                  const name = typeof file.name === "string" ? file.name : "File"
                  return (
                    <Attachment
                      key={index}
                      data={{
                        id: `${entry.key}:${index}`,
                        type: "file",
                        filename: name,
                        mediaType: file.mime,
                        url: file.uri,
                      }}
                      onOpen={() => {
                        if (!file.uri.startsWith("file://"))
                          window.open(file.uri, "_blank", "noopener,noreferrer")
                        else agent?.openFile(decodeURIComponent(new URL(file.uri).pathname), name)
                      }}
                    >
                      <AttachmentPreview />
                    </Attachment>
                  )
                })}
              </Attachments>
            )
          })}
        </ChatMessage>
      )
    }

    case "checkpoint": {
      const marked = isSelected(row.key, selected)
      return (
        <div
          data-selected={marked || undefined}
          className={cn("flex flex-col gap-2 text-muted-foreground", marked && selectedClass)}
        >
          <div className="flex items-center gap-0.5">
            <BookmarkIcon className="size-4 shrink-0" />
            <span className="text-xs">
              {row.variant === "compaction" ? "Context compacted" : "Interrupted"}
            </span>
          </div>
          <Separator />
        </div>
      )
    }

    case "assistant-error": {
      const marked = isSelected(row.key, selected)
      return (
        <Alert
          className={cn("mx-auto w-fit max-w-full", marked && selectedClass)}
          data-selected={marked || undefined}
          variant="destructive"
        >
          <CircleAlert aria-hidden="true" />
          <AlertTitle>{row.label}</AlertTitle>
          {row.body || row.partialOutput ? (
            <AlertDescription>
              <p>
                {row.body}
                {row.partialOutput ? " The response above is incomplete." : null}
              </p>
            </AlertDescription>
          ) : null}
        </Alert>
      )
    }

    case "synthetic": {
      const marked = row.messageID === selected
      return (
        <Collapsible
          className={cn("group/synthetic text-sm", marked && selectedClass)}
          data-selected={marked || undefined}
        >
          <CollapsibleTrigger className="flex min-h-6 items-center gap-1.5 text-muted-foreground hover:text-foreground">
            <InboxIcon aria-hidden="true" className="size-4 shrink-0" />
            {row.label}
            <ChevronRightIcon
              aria-hidden="true"
              className="size-3 group-data-[state=open]/synthetic:rotate-90"
            />
          </CollapsibleTrigger>
          <CollapsibleContent>
            <pre className="ms-6 max-h-96 overflow-auto py-1 font-mono text-xs leading-relaxed wrap-break-word whitespace-pre-wrap text-muted-foreground">
              {row.text}
            </pre>
          </CollapsibleContent>
        </Collapsible>
      )
    }

    case "failed-delivery":
      return (
        <p className="mx-auto flex max-w-full flex-wrap items-center gap-x-2 gap-y-1 text-sm">
          <Status {...statuses.delivery.failed} className="text-sm" />
          <span className="text-muted-foreground">{row.error}</span>
        </p>
      )
  }
}

function StoredAttachment({
  attachment,
  agent,
}: {
  attachment: ChatAttachment
  agent?: TranscriptAgent
}) {
  const data = { ...attachment, type: "file" as const }
  const isImage = getAttachmentMediaCategory(data) === "image"
  const previewQuery = useQuery({
    ...readAgentFileRawOptions({
      headers: { "X-AgentZ-Workspace-ID": agent?.workspaceId ?? "" },
      parseAs: "blob",
      path: { agentName: agent?.name ?? "" },
      query: { path: attachment.path },
    }),
    enabled: isImage && agent !== undefined,
    gcTime: 0,
  })
  const previewURL = useObjectURL(isImage ? previewQuery.data : undefined)

  return (
    <Attachment
      data={previewURL ? { ...data, url: previewURL } : data}
      onOpen={() => agent?.openFile(attachment.path, attachment.filename)}
      title={`Preview ${attachment.filename}`}
    >
      <AttachmentPreview />
    </Attachment>
  )
}
