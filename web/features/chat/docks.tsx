"use client"

import { z } from "zod"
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
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import { Textarea } from "@/components/ui/textarea"
import type {
  FileDiffInfo,
  FormInfo,
  PermissionReply,
  PermissionRequest,
  SessionFormReplyInput,
} from "@opencode/client"
import { useQueryClient } from "@tanstack/react-query"
import { useEffect, useId, useMemo, useRef, useState, type ReactNode } from "react"
import { sessionInfoQueryOptions } from "./use-opencode-chat"

const requestCard =
  "mx-auto mb-2 flex min-h-0 w-full max-w-3xl flex-col overflow-clip rounded-xl border bg-card shadow-xs"
const requestBody = "max-h-[min(24rem,40dvh)] min-h-0 overflow-y-auto overscroll-contain px-3 pb-3"
const requestFooter = "flex shrink-0 items-center justify-between gap-2 border-t px-3 py-2"

function QuestionHeader({
  title,
  summary,
  children,
}: {
  title: string
  summary: ReactNode
  children?: ReactNode
}) {
  return (
    <CollapsibleTrigger className="group/question flex w-full shrink-0 items-center gap-2 px-3.5 py-2.5 text-left text-xs text-muted-foreground outline-none hover:bg-muted/40 focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-inset">
      <MessageCircleQuestionIcon aria-hidden="true" className="size-3.5 shrink-0" />
      <span className="mr-auto min-w-0 truncate font-medium">{title}</span>
      {summary && <span className="min-w-0 flex-1 truncate">{summary}</span>}
      {children}
      <ChevronDownIcon
        aria-hidden="true"
        className="size-3.5 shrink-0 transition-transform group-data-[state=open]/question:rotate-180"
      />
    </CollapsibleTrigger>
  )
}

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
      let next = [value]
      if (question.multiple)
        next = selected.includes(value)
          ? selected.filter((item) => item !== value)
          : [...selected, value]
      return { ...current, answers: { ...current.answers, [tab]: next } }
    })
  }
  let submitLabel = "Continue"
  if (isLast) submitLabel = allAnswered ? "Submit answers" : "Next unanswered"
  if (questions.length === 1) submitLabel = "Submit answer"

  return (
    <Collapsible open={open} onOpenChange={setOpen} className={requestCard}>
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
        <QuestionHeader title={question.header || "Question"} summary={!open && question.question}>
          {questions.length > 1 && (
            <span className="shrink-0 tabular-nums">
              {tab + 1} of {questions.length}
            </span>
          )}
        </QuestionHeader>
        <CollapsibleContent className="flex min-h-0 flex-col">
          {questions.length > 1 ? (
            <nav aria-label="Questions" className="flex gap-1 overflow-x-auto border-t px-3 py-2">
              {questions.map((item, index) => (
                <button
                  aria-current={index === tab ? "step" : undefined}
                  className={cn(
                    "flex shrink-0 items-center gap-1.5 rounded-md px-2 py-1 text-xs outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-1 focus-visible:ring-offset-background disabled:opacity-50",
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
          <div className={requestBody}>
            <p id={`${id}-question`} className="px-0.5 pb-2 text-sm leading-relaxed wrap-anywhere">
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
                let marker: ReactNode = null
                if (checked)
                  marker = <CheckIcon aria-hidden="true" className="size-4 shrink-0 text-primary" />
                else if (custom)
                  marker = (
                    <PencilIcon
                      aria-hidden="true"
                      className="size-3.5 shrink-0 text-muted-foreground"
                    />
                  )
                else if (index < 9)
                  marker = (
                    <kbd
                      aria-hidden="true"
                      className="w-4 shrink-0 text-center font-sans text-[11px] text-muted-foreground tabular-nums"
                    >
                      {index + 1}
                    </kbd>
                  )
                return (
                  <div
                    key={`${tab}:${option.value}`}
                    className={cn(
                      "rounded-lg transition-colors has-focus-visible:ring-2 has-focus-visible:ring-ring has-focus-visible:ring-inset",
                      checked ? "bg-primary/5" : "hover:bg-muted/50",
                      pending && "text-muted-foreground"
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
                          <span className="mt-0.5 block text-xs leading-relaxed wrap-anywhere text-muted-foreground">
                            {option.description}
                          </span>
                        ) : null}
                      </span>
                      {marker}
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
          <div className={requestFooter}>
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
                {submitLabel}
              </LoadingButton>
            </div>
          </div>
        </CollapsibleContent>
      </section>
    </Collapsible>
  )
}

const toolQuestions = new Map([
  ["edit", "Can I make these edits?"],
  ["read", "Can I read this file?"],
  ["glob", "Can I look for matching files?"],
  ["grep", "Can I search inside these files?"],
  ["shell", "Can I run this command?"],
  ["subagent", "Can I delegate this task to another agent?"],
  ["webfetch", "Can I open this page?"],
  ["websearch", "Can I search the web?"],
  ["external_directory", "Can I access files outside the workspace?"],
])

const browserTerms = z.object({
  effect: z.string(),
  details: z.array(z.string()),
})

function permissionQuestion({ action, resources, message, metadata }: PermissionRequest) {
  const multiple = resources.length > 1
  const name =
    resources.length === 1 && resources[0] !== "*" ? (
      <strong className="font-medium">
        <bdi>{resources[0]}</bdi>
      </strong>
    ) : null
  switch (action) {
    case "browser.submit": {
      const { effect, details } = browserTerms.parse(metadata)
      return {
        title: "Confirm browser action",
        question: (
          <>
            {effect} on {name}?
            {details.map((detail, index) => (
              <bdi key={index} className="mt-1 block text-muted-foreground">
                {detail}
              </bdi>
            ))}
          </>
        ),
        confirm: "Confirm",
      }
    }
    case "dashboard.update":
      return {
        title: "Dashboard",
        question: (
          <>
            Should I update {name ?? "this dashboard"}? Removed or redefined widgets lose their
            data.
          </>
        ),
        confirm: "Update dashboard",
      }
    case "dashboard.delete":
      return {
        title: "Dashboard",
        question: <>Should I delete {name ?? "this dashboard"} and all its data?</>,
        confirm: "Delete dashboard",
      }
    case "delete_workflow_schedule":
      return {
        title: "Workflow schedule",
        question: <>Should I delete {name ?? "this schedule"} and stop future runs?</>,
        confirm: "Delete schedule",
      }
    case "delete_workflows":
      return {
        title: multiple ? "Saved workflows" : "Saved workflow",
        question: multiple ? (
          `Should I delete these ${resources.length} workflows?`
        ) : (
          <>Should I delete {name ?? "this workflow"}?</>
        ),
        confirm: multiple ? "Delete workflows" : "Delete workflow",
      }
    default: {
      const label = action.replace(/^gateway_/, "").replaceAll("_", " ")
      const title = label.charAt(0).toUpperCase() + label.slice(1)
      if (message?.trim().endsWith("?")) return { title, question: message }
      const prompt =
        action === "read" && multiple ? "Can I read these files?" : toolQuestions.get(action)
      return {
        title: action.startsWith("gateway_") ? "Connected app" : "Tool access",
        question: prompt ?? (
          <>
            Can I run{" "}
            <strong className="font-medium" title={action}>
              {title}
            </strong>
            ?
          </>
        ),
      }
    }
  }
}

export function PermissionDock({
  onDecide,
  failed,
  pending,
  request,
}: {
  failed: boolean
  onDecide: (reply: PermissionReply) => void
  pending?: PermissionReply
  request: PermissionRequest
}) {
  const [open, setOpen] = useState(true)
  const { title, question, confirm } = permissionQuestion(request)
  const canRemember = !confirm && request.save?.length !== 0
  const showTargets =
    request.resources.length > 1 || (!confirm && request.resources.some((value) => value !== "*"))

  function decisionButton(value: PermissionReply, label: string) {
    return (
      <LoadingButton
        className={canRemember ? "@max-sm/chat:px-1.5" : undefined}
        pending={pending === value}
        disabled={Boolean(pending)}
        onClick={() => onDecide(value)}
        type="button"
        size="sm"
        variant={
          value === "once"
            ? confirm && request.action !== "browser.submit"
              ? "destructive"
              : "default"
            : "ghost"
        }
      >
        {label}
      </LoadingButton>
    )
  }
  return (
    <Collapsible open={open} onOpenChange={setOpen} className={requestCard}>
      <section aria-label={title} aria-busy={Boolean(pending)} className="flex min-h-0 flex-col">
        <QuestionHeader title={title} summary={!open && question} />
        <CollapsibleContent className="flex min-h-0 flex-col">
          <div
            className={cn(requestBody, "space-y-2 px-3.5 text-sm leading-relaxed wrap-anywhere")}
          >
            <p>{question}</p>
            {request.message && request.message !== question && (
              <p className="text-xs whitespace-pre-wrap text-muted-foreground">{request.message}</p>
            )}
            {showTargets && (
              <ul
                className={cn(
                  "space-y-1",
                  confirm && "list-disc pl-5 marker:text-muted-foreground"
                )}
              >
                {request.resources.map((value, index) => (
                  <li
                    key={index}
                    dir="auto"
                    className={
                      confirm
                        ? "font-medium"
                        : "rounded-md bg-muted/50 px-2 py-1.5 font-mono text-xs whitespace-pre-wrap"
                    }
                  >
                    {value}
                  </li>
                ))}
              </ul>
            )}
          </div>
          {failed && (
            <p role="alert" className="px-3.5 pb-2 text-sm text-destructive">
              Couldn’t send your decision. Try again.
            </p>
          )}
          <div
            className={cn(
              requestFooter,
              "flex-wrap",
              canRemember && "@max-sm/chat:gap-1 @max-sm/chat:px-1.5"
            )}
          >
            {decisionButton("reject", confirm ? "Cancel" : "Deny")}
            <div className="ml-auto flex flex-wrap justify-end gap-1.5">
              {canRemember && decisionButton("always", "Always allow")}
              {decisionButton("once", confirm ?? "Allow once")}
            </div>
          </div>
        </CollapsibleContent>
      </section>
    </Collapsible>
  )
}

export function RevertDock({
  items,
  onRestore,
  pending,
  restoringId,
  files = [],
  waitingFor,
}: {
  items: { id: string; text: string }[]
  onRestore: (id: string) => void
  pending: boolean
  restoringId?: string
  files?: FileDiffInfo[]
  waitingFor?: string
}) {
  const [open, setOpen] = useState(false)
  if (items.length === 0) return null

  const preview = items[0]?.text
  const additions = files.reduce((total, file) => total + file.additions, 0)
  const deletions = files.reduce((total, file) => total + file.deletions, 0)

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
          <span className="ml-1 min-w-0 truncate text-sm text-muted-foreground">{preview}</span>
        ) : null}
        {files.length > 0 ? (
          <span className="ml-auto shrink-0 font-mono text-xs text-muted-foreground">
            {files.length} {files.length === 1 ? "file" : "files"}
            {additions > 0 ? <span className="text-success-foreground"> +{additions}</span> : null}
            {deletions > 0 ? <span className="text-destructive"> -{deletions}</span> : null}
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
