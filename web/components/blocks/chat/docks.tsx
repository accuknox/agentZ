"use client"

import { TaskSteps } from "@/components/interior/task-steps"
import { LoadingButton } from "@/components/interior/loading-button"
import {
  CheckIcon,
  ChevronDownIcon,
  MessageCircleQuestionIcon,
  PencilIcon,
  ChevronRightIcon,
  Redo2Icon,
} from "lucide-react"
import { cn } from "@/lib/utils"
import { Button } from "@/components/ui/button"
import { DisabledReason } from "@/components/ui/tooltip"
import { FieldSet, FieldLegend } from "@/components/ui/field"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import { Textarea } from "@/components/ui/textarea"
import type { FormInfo, PermissionRequest, SessionFormReplyInput } from "@opencode/client"
import type { Todo } from "@/components/blocks/transcript/timeline"
import { useQueryClient } from "@tanstack/react-query"
import { useCallback, useEffect, useId, useMemo, useRef, useState } from "react"
import { sessionInfoQueryOptions } from "./use-opencode-chat"

const CUSTOM_ANSWER_KEY = "__custom__"

// In-flight question answers survive navigation away and back within the same
// request id. Cleared on reply/reject so a future identical-looking request
// doesn't accidentally reuse a stale choice.
type QuestionDraft = {
  answers: Record<number, string[]>
  custom: Record<number, string>
  tab: number
}

export function QuestionDock({
  agentName,
  workspaceId,
  userID,
  onReject,
  onSubmit,
  pending,
  request,
}: {
  agentName: string
  workspaceId: string
  userID: string
  onReject: () => Promise<void>
  onSubmit: (answer: SessionFormReplyInput["answer"]) => Promise<void>
  pending: boolean
  request: FormInfo
}) {
  const queryClient = useQueryClient()
  const draftKey = useMemo(
    () =>
      ["chatQuestionDraft", workspaceId, agentName, request.sessionID, userID, request.id] as const,
    [workspaceId, agentName, request.sessionID, userID, request.id]
  )
  const [entry, setEntry] = useState<QuestionDraft>(
    () => queryClient.getQueryData<QuestionDraft>(draftKey) ?? { answers: {}, custom: {}, tab: 0 }
  )
  const [open, setOpen] = useState(true)
  const replied = useRef(false)
  const customOption = useRef<HTMLInputElement>(null)
  const customText = useRef<HTMLTextAreaElement>(null)
  const id = useId()
  // The question tool asks through a form with one choice field per question.
  const questions = request.fields.flatMap((field) =>
    field.type === "string" || field.type === "multiselect"
      ? [
          {
            key: field.key,
            header: field.title ?? "",
            question: field.description ?? field.title ?? "",
            options: field.options ?? [],
            multiple: field.type === "multiselect",
            custom: field.custom,
          },
        ]
      : []
  )
  const tab = Math.min(entry.tab, questions.length - 1)
  const question = questions[tab]
  const selected = entry.answers[tab] ?? []
  const answers = questions.map((_, index) => {
    const selected = entry.answers[index] ?? []
    const answers = selected.filter((value) => value !== CUSTOM_ANSWER_KEY)
    const custom = entry.custom[index]?.trim()
    if (selected.includes(CUSTOM_ANSWER_KEY) && custom) answers.push(custom)
    return answers
  })
  const complete = questions.map((_, index) => {
    const selected = entry.answers[index] ?? []
    return (
      selected.length > 0 &&
      (!selected.includes(CUSTOM_ANSWER_KEY) || Boolean(entry.custom[index]?.trim()))
    )
  })
  const allAnswered = complete.every(Boolean)
  const isLast = tab === questions.length - 1

  // Keep drafts through navigation and failed requests. Only an accepted reply
  // or dismissal clears them. Query owns expiry and identity-boundary cleanup.
  useEffect(
    () => () => {
      if (replied.current) return
      const session = sessionInfoQueryOptions(agentName, workspaceId, request.sessionID)
      if (!queryClient.getQueryData(session.queryKey)) return
      queryClient.setQueryData(draftKey, entry)
    },
    [agentName, draftKey, entry, queryClient, request.sessionID, workspaceId]
  )

  const advance = async () => {
    if (pending || !complete[tab]) return
    if (!isLast || !allAnswered) {
      setEntry((current) => ({ ...current, tab: isLast ? complete.indexOf(false) : tab + 1 }))
      return
    }
    try {
      await onSubmit(
        Object.fromEntries(
          questions.map((item, index) => [
            item.key,
            item.multiple ? (answers[index] ?? []) : (answers[index]?.[0] ?? ""),
          ])
        )
      )
      replied.current = true
      queryClient.removeQueries({ queryKey: draftKey, exact: true })
    } catch {
      // The mutation reports the error. Keep the selected answers for retry.
    }
  }
  const reject = async () => {
    if (pending) return
    try {
      await onReject()
      replied.current = true
      queryClient.removeQueries({ queryKey: draftKey, exact: true })
    } catch {
      // Dismissal failures retain the same draft as submission failures.
    }
  }
  if (!question) return null
  const options =
    question.custom !== false
      ? [...question.options, { value: CUSTOM_ANSWER_KEY, label: "", description: "" }]
      : question.options
  const select = (value: string) => {
    if (pending) return
    setEntry((current) => {
      const selected = current.answers[tab] ?? []
      return {
        ...current,
        answers: {
          ...current.answers,
          [tab]: question.multiple
            ? selected.includes(value)
              ? selected.filter((item) => item !== value)
              : [...selected, value]
            : [value],
        },
      }
    })
  }

  return (
    <Collapsible
      open={open}
      onOpenChange={setOpen}
      className="mx-auto mb-2 flex min-h-0 w-full max-w-3xl flex-col overflow-clip rounded-xl border bg-card shadow-xs"
    >
      <section
        aria-label="Agent questions"
        aria-busy={pending}
        className="flex min-h-0 flex-col"
        onKeyDown={(event) => {
          if (event.defaultPrevented || event.nativeEvent.isComposing || event.repeat || pending)
            return
          if ((event.metaKey || event.ctrlKey) && !event.altKey && event.key === "Enter") {
            event.preventDefault()
            if (open) void advance()
            return
          }
          if (event.target === customText.current) return
          if (event.key === "Escape") {
            event.preventDefault()
            void reject()
            return
          }
          if (!open || event.metaKey || event.ctrlKey || event.altKey) return
          const option = options.find((_, index) => index < 9 && event.key === `${index + 1}`)
          if (option) {
            event.preventDefault()
            select(option.value)
          }
        }}
      >
        <CollapsibleTrigger className="flex w-full shrink-0 items-center gap-2 px-3.5 py-2.5 text-left text-xs text-muted-foreground outline-none hover:bg-muted/40 focus-visible:ring-2 focus-visible:ring-ring/50 focus-visible:ring-inset">
          <MessageCircleQuestionIcon aria-hidden="true" className="size-3.5 shrink-0" />
          <span className="mr-auto min-w-0 truncate font-medium">{question.header}</span>
          {!open ? <span className="min-w-0 flex-1 truncate">{question.question}</span> : null}
          {questions.length > 1 ? (
            <span className="shrink-0 tabular-nums">
              {tab + 1} of {questions.length}
            </span>
          ) : null}
          <ChevronDownIcon
            aria-hidden="true"
            className={cn("size-3.5 shrink-0 transition-transform", open && "rotate-180")}
          />
        </CollapsibleTrigger>
        <CollapsibleContent className="flex min-h-0 flex-col">
          {questions.length > 1 ? (
            <nav aria-label="Questions" className="flex gap-1 overflow-x-auto border-t px-3 py-2">
              {questions.map((item, index) => (
                <button
                  aria-current={index === tab ? "step" : undefined}
                  className={cn(
                    "flex shrink-0 items-center gap-1.5 rounded-md px-2 py-1 text-xs outline-none focus-visible:ring-2 focus-visible:ring-ring/50 disabled:opacity-50",
                    index === tab
                      ? "bg-muted font-medium text-foreground"
                      : "text-muted-foreground hover:bg-muted/50"
                  )}
                  disabled={pending}
                  key={index}
                  type="button"
                  onClick={() => setEntry((current) => ({ ...current, tab: index }))}
                >
                  {complete[index] ? (
                    <CheckIcon aria-hidden="true" className="size-3" />
                  ) : (
                    <span className="tabular-nums">{index + 1}</span>
                  )}
                  <span>{item.header}</span>
                </button>
              ))}
            </nav>
          ) : null}
          <div className="max-h-[min(24rem,40dvh)] min-h-0 overflow-y-auto overscroll-contain px-3 pb-3">
            <p
              id={`${id}-question`}
              className="px-0.5 pb-2 text-sm leading-relaxed wrap-break-word"
            >
              {question.question}
            </p>
            {question.multiple ? (
              <p className="px-0.5 pb-2 text-xs text-muted-foreground">Select all that apply.</p>
            ) : null}
            <fieldset
              aria-labelledby={`${id}-question`}
              disabled={pending}
              className="min-w-0 space-y-1"
            >
              {options.map((option, index) => {
                const custom = option.value === CUSTOM_ANSWER_KEY
                const checked = selected.includes(option.value)
                return (
                  <div
                    key={`${tab}:${option.value}`}
                    className={cn(
                      "rounded-lg transition-colors has-focus-visible:ring-1 has-focus-visible:ring-primary/30 has-focus-visible:ring-inset",
                      checked ? "bg-primary/5" : "hover:bg-muted/50",
                      pending && "opacity-50"
                    )}
                  >
                    <label
                      className={cn(
                        "relative flex min-h-10 cursor-pointer items-center gap-3 rounded-lg px-2.5 py-2",
                        pending && "cursor-default"
                      )}
                    >
                      <input
                        className="sr-only"
                        name={`${id}-${tab}`}
                        type={question.multiple ? "checkbox" : "radio"}
                        checked={checked}
                        onChange={() => select(option.value)}
                        ref={custom ? customOption : undefined}
                        value={option.value}
                      />
                      <span className="min-w-0 flex-1">
                        <span className={cn("block text-sm", checked && "font-medium")}>
                          {custom ? "Write your own answer" : option.label}
                        </span>
                        {!custom && option.description && option.description !== option.label ? (
                          <span className="mt-0.5 block text-xs leading-relaxed wrap-break-word text-muted-foreground">
                            {option.description}
                          </span>
                        ) : null}
                      </span>
                      {checked ? (
                        <CheckIcon aria-hidden="true" className="size-4 shrink-0 text-primary" />
                      ) : custom ? (
                        <PencilIcon
                          aria-hidden="true"
                          className="size-3.5 shrink-0 text-muted-foreground"
                        />
                      ) : index < 9 ? (
                        <kbd
                          aria-hidden="true"
                          className="w-4 shrink-0 text-center font-sans text-[11px] text-muted-foreground tabular-nums"
                        >
                          {index + 1}
                        </kbd>
                      ) : null}
                    </label>
                    {custom && checked ? (
                      <Textarea
                        autoFocus
                        ref={customText}
                        aria-label="Custom answer"
                        className="field-sizing-content max-h-32 min-h-9 resize-none scroll-mb-3 rounded-none border-0 pt-0 pb-2.5 focus-visible:ring-0 dark:bg-transparent"
                        disabled={pending}
                        rows={1}
                        placeholder="Your answer..."
                        value={entry.custom[tab] ?? ""}
                        onFocus={(event) =>
                          event.currentTarget.scrollIntoView({ block: "nearest" })
                        }
                        onChange={(event) =>
                          setEntry((current) => ({
                            ...current,
                            custom: { ...current.custom, [tab]: event.target.value },
                          }))
                        }
                        onKeyDown={(event) => {
                          if (event.nativeEvent.isComposing) return
                          if (event.key === "Escape") {
                            event.preventDefault()
                            event.stopPropagation()
                            customOption.current?.focus()
                          }
                        }}
                      />
                    ) : null}
                  </div>
                )
              })}
            </fieldset>
          </div>
          <div className="flex shrink-0 items-center justify-between gap-2 border-t px-3 py-2">
            <Button disabled={pending} onClick={() => void reject()} size="sm" variant="ghost">
              Dismiss
            </Button>
            <div className="flex items-center gap-1.5">
              {tab > 0 ? (
                <Button
                  disabled={pending}
                  onClick={() => setEntry((current) => ({ ...current, tab: tab - 1 }))}
                  size="sm"
                  variant="ghost"
                >
                  Back
                </Button>
              ) : null}
              <LoadingButton
                pending={pending}
                disabled={pending || !complete[tab]}
                onClick={() => void advance()}
                size="sm"
              >
                {questions.length === 1
                  ? "Submit answer"
                  : isLast
                    ? allAnswered
                      ? "Submit answers"
                      : "Next unanswered"
                    : "Continue"}
              </LoadingButton>
            </div>
          </div>
        </CollapsibleContent>
      </section>
    </Collapsible>
  )
}

const permissions: Record<string, { title: string; description: string }> = {
  edit: { title: "Edit files", description: "Modify files" },
  read: { title: "Read files", description: "Read a file" },
  glob: { title: "Match files", description: "Match files by glob" },
  grep: { title: "Search file contents", description: "Search file contents" },
  shell: { title: "Run a command", description: "Run a shell command" },
  subagent: { title: "Start a sub-agent", description: "Delegate work to a sub-agent" },
  webfetch: { title: "Fetch web page", description: "Fetch a web page" },
  websearch: { title: "Search the web", description: "Search the web" },
  external_directory: {
    title: "Access external directory",
    description: "Access a directory outside the workspace",
  },
}

export type PermissionDecision = "always" | "once" | "reject"

export function PermissionDock({
  onDecide,
  pending,
  request,
}: {
  onDecide: (reply: PermissionDecision) => void
  pending: boolean
  request: PermissionRequest
}) {
  const decide = useCallback(
    (reply: PermissionDecision) => {
      if (pending) return
      onDecide(reply)
    },
    [onDecide, pending]
  )

  return (
    <div className="mx-auto w-full px-4 @xl/chat:w-4/5 @xl/chat:px-0">
      <div className="py-3">
        <div className="flex flex-col gap-4">
          <div className="flex flex-col gap-1">
            <div className="text-sm font-medium text-foreground">
              {permissions[request.action]?.title ?? `Call tool ${request.action}`}
            </div>
            <div className="text-sm text-muted-foreground">
              {request.message ??
                permissions[request.action]?.description ??
                `Permission: ${request.action}`}
            </div>
          </div>
          {request.resources.some((resource) => resource !== "*") ? (
            <FieldSet>
              <FieldLegend>Resources</FieldLegend>
              <div className="flex flex-col gap-1">
                {request.resources.map((pattern) => (
                  <code
                    className="w-fit max-w-full rounded border-border bg-muted/40 px-1.5 py-0.5 font-mono text-xs wrap-break-word"
                    key={pattern}
                  >
                    {pattern}
                  </code>
                ))}
              </div>
            </FieldSet>
          ) : null}
          <div className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
            <Button
              disabled={pending}
              onClick={() => decide("reject")}
              type="button"
              variant="destructive"
            >
              Deny
            </Button>
            <div className="flex items-center gap-2 self-end">
              <Button
                disabled={pending}
                onClick={() => decide("always")}
                type="button"
                variant="secondary"
              >
                Always allow
              </Button>
              <LoadingButton pending={pending} onClick={() => decide("once")} type="button">
                Allow once
              </LoadingButton>
            </div>
          </div>
        </div>
      </div>
    </div>
  )
}

export function RevertDock({
  items,
  onRestore,
  pending,
  restoringId,
  summary,
  waitingFor,
}: {
  items: { id: string; text: string }[]
  onRestore: (id: string) => void
  pending: boolean
  restoringId?: string
  summary?: { additions: number; deletions: number; files: number }
  waitingFor?: string
}) {
  const [open, setOpen] = useState(false)
  if (items.length === 0) return null

  const preview = items[0]?.text
  const hasDiff = summary !== undefined && summary.files > 0

  return (
    <div className="mx-auto w-full px-4 pb-1 @xl/chat:w-4/5 @xl/chat:px-0">
      <button
        className="flex w-full items-center gap-2 rounded-md border border-destructive/30 bg-destructive/5 px-3 py-2 text-left transition-colors hover:bg-destructive/10"
        onClick={() => setOpen((value) => !value)}
        type="button"
      >
        {open ? (
          <ChevronDownIcon className="size-3.5 shrink-0 text-muted-foreground" />
        ) : (
          <ChevronRightIcon className="size-3.5 shrink-0 text-muted-foreground" />
        )}
        <span className="shrink-0 text-sm font-medium text-foreground">
          {items.length} reverted
        </span>
        {preview && !open ? (
          <span className="ml-1 min-w-0 truncate text-sm text-muted-foreground">
            {preview || "[attachment]"}
          </span>
        ) : null}
        {hasDiff ? (
          <span className="ml-auto shrink-0 font-mono text-xs text-muted-foreground">
            {summary.files} {summary.files === 1 ? "file" : "files"}
            {summary.additions > 0 ? (
              <span className="text-emerald-600 dark:text-emerald-400"> +{summary.additions}</span>
            ) : null}
            {summary.deletions > 0 ? (
              <span className="text-destructive"> −{summary.deletions}</span>
            ) : null}
          </span>
        ) : null}
      </button>
      {open ? (
        <div className="mt-1 flex flex-col gap-1.5">
          {items.map((item) => (
            <div className="flex items-center gap-2" key={item.id}>
              <span className="min-w-0 flex-1 truncate text-sm text-foreground">
                {item.text || "[attachment]"}
              </span>
              <DisabledReason reason={waitingFor && `Restore when ${waitingFor} is awake`}>
                <LoadingButton
                  pending={restoringId === item.id}
                  aria-label="Restore message"
                  className="h-6 w-6 shrink-0"
                  disabled={pending || !!waitingFor}
                  onClick={() => onRestore(item.id)}
                  size="icon"
                  type="button"
                  variant="ghost"
                >
                  <Redo2Icon className="h-4 w-4" />
                </LoadingButton>
              </DisabledReason>
            </div>
          ))}
        </div>
      ) : null}
    </div>
  )
}

export function TodoDock({ todos }: { todos: Todo[] }) {
  const [open, setOpen] = useState(false)
  if (todos.length === 0) return null

  const done = todos.filter((todo) => todo.status === "completed").length
  const inProgress = todos.find(
    (todo) => todo.status === "in_progress" || todo.status === "pending"
  )
  const preview = inProgress ? inProgress.content : todos[0]?.content

  return (
    <div className="mx-auto w-full px-4 pb-1 @xl/chat:w-4/5 @xl/chat:px-0">
      <button
        className="flex w-full items-center gap-2 rounded-md border border-border bg-muted/30 px-3 py-2 text-left transition-colors hover:bg-muted/60"
        onClick={() => setOpen((value) => !value)}
        type="button"
      >
        {open ? (
          <ChevronDownIcon className="size-3.5 shrink-0 text-muted-foreground" />
        ) : (
          <ChevronRightIcon className="size-3.5 shrink-0 text-muted-foreground" />
        )}
        <span className="shrink-0 text-sm font-medium text-foreground">
          {done}/{todos.length}
        </span>
        {preview && !open ? (
          <span className="ml-1 min-w-0 truncate text-sm text-muted-foreground">{preview}</span>
        ) : null}
      </button>
      {open ? <TaskSteps todos={todos} /> : null}
    </div>
  )
}
