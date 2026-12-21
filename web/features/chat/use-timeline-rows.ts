import { type PromptInputMessage } from "@/components/ai-elements/prompt-input"
import { projectTimeline } from "@/features/transcript/timeline"
import { authClient } from "@/lib/auth-client"
import type { ChatBackground } from "@/lib/gateway/client"
import { type ChatInput } from "@/lib/gateway/client"
import { describeMessageError } from "@/lib/opencode/errors"
import { queryOptions, useQuery } from "@tanstack/react-query"
import { useEffect, useMemo, useRef, type Dispatch, type SetStateAction } from "react"
import { z } from "zod"
import type { ChatHistory, HistoryPaging } from "./use-chat-session"
import type { PendingSubmission } from "./use-opencode-send"

export type PendingTimelineRow = {
  author?: typeof authClient.$Infer.Session.user | ChatInput["author"]
  files: PromptInputMessage["files"] | ChatInput["content"]["attachments"]
  key: string
  progress?: string
  text: PromptInputMessage["text"]
  type: "pending"
}

const messageActorProfilesSchema = z
  .object({
    profiles: z.array(
      z
        .object({ id: z.string().min(1), image: z.string().nullable(), name: z.string().min(1) })
        .strict()
    ),
  })
  .strict()
export type MessageActorProfile = z.infer<typeof messageActorProfilesSchema>["profiles"][number]

type TranscriptSource = ChatHistory & {
  background?: ChatBackground[]
  coding: boolean
  showWork: boolean
  isBusy: boolean
}
type Recovery = HistoryPaging & {
  sessionId?: string
  isRefreshingHistory: boolean
  loadError: boolean
  revertPending: boolean
  recoverRejection: (id: string) => void
}
type PendingInputs = {
  user?: typeof authClient.$Infer.Session.user
  queue: ChatInput[]
  pendingMessages: PendingSubmission[]
  setPending: Dispatch<SetStateAction<PendingSubmission[]>>
  hasSession: boolean
  isStopping: boolean
  isPending: boolean
}

export function useTimelineRows(
  {
    background,
    coding,
    showWork,
    isBusy,
    messages,
    session,
    undelivered,
    textByPart,
  }: TranscriptSource,
  {
    sessionId,
    hasEarlierMessages,
    isLoadingEarlier,
    loadEarlier,
    isRefreshingHistory,
    loadError,
    revertPending,
    recoverRejection,
  }: Recovery,
  { user, queue, pendingMessages, setPending, hasSession, isStopping, isPending }: PendingInputs
) {
  const sending = pendingMessages.some((item) => !item.accepted)
  const { activity, guardrailMessageID, reverted, rows } = useMemo(
    () =>
      projectTimeline({
        background,
        classifyBackground: !coding,
        showWork,
        isBusy,
        messages,
        pending: undelivered,
        revertMessageID: session?.revert?.messageID,
        textByPart,
      }),
    [
      showWork,
      background,
      coding,
      isBusy,
      messages,
      undelivered,
      session?.revert?.messageID,
      textByPart,
    ]
  )
  // The first loaded rejection may itself include an older blocked prompt.
  // Find its preceding turn so automatic recovery removes the original cause.
  const guardrailHistoryPending =
    guardrailMessageID !== undefined &&
    hasEarlierMessages &&
    guardrailMessageID === messages.find((message) => message.type === "user")?.id
  useEffect(() => {
    if (guardrailHistoryPending && !isLoadingEarlier && !loadError) void loadEarlier()
  }, [guardrailHistoryPending, isLoadingEarlier, loadError, loadEarlier])
  const revertedTurn = messages.slice(
    messages.findIndex((message) => message.id === session?.revert?.messageID) + 1
  )
  const revertedEnd = revertedTurn.findIndex((message) => message.type === "user")
  const revertedAssistant = session?.revert
    ? revertedTurn
        .slice(0, revertedEnd < 0 ? undefined : revertedEnd)
        .find((message) => message.type === "assistant" && message.error)
    : undefined
  const revertedError =
    revertedAssistant?.type === "assistant" && revertedAssistant.error
      ? describeMessageError(revertedAssistant.error)
      : undefined
  const recoveredError = revertedError?.guardrail ? revertedError : undefined
  const handledGuardrail = useRef<string | undefined>(undefined)
  useEffect(() => {
    if (
      !sessionId ||
      !guardrailMessageID ||
      guardrailHistoryPending ||
      isRefreshingHistory ||
      isBusy ||
      isStopping ||
      revertPending ||
      sending
    )
      return
    const error = rows.findLast(
      (row) => row.type === "assistant-error" && row.revertMessageID === guardrailMessageID
    )
    if (!error) return
    const key = `${sessionId}:${error.key}`
    if (handledGuardrail.current === key) return
    // Restore each rejected turn once. An explicit restore in the revert dock
    // must not be immediately undone by another render of the same error.
    handledGuardrail.current = key
    recoverRejection(guardrailMessageID)
  }, [
    sessionId,
    guardrailMessageID,
    guardrailHistoryPending,
    isRefreshingHistory,
    isBusy,
    isStopping,
    revertPending,
    sending,
    rows,
    recoverRejection,
  ])
  // SSE can render a prompt before either its submission or queue response.
  // Reconcile against visible rows so a header arriving before its parts does
  // not remove the pending bubble before the server bubble can replace it.
  const renderedInputs = new Set<string>()
  const renderedMessages = new Set<string>()
  for (const row of rows) {
    if (row.type !== "user") continue
    renderedInputs.add(row.key)
    renderedMessages.add(row.messageID)
  }
  // Delivered steers leave the gateway queue before OpenCode's event may arrive.
  // Keep the bubble until the transcript or an explicit failure takes its place.
  const submissions = pendingMessages.filter(
    ({ id }) =>
      !renderedInputs.has(`input:${id}`) &&
      !queue.some(
        (item) =>
          item.id === id && (item.error || item.state === "failed" || item.state === "recovered")
      )
  )
  const last = messages.at(-1)
  const starting =
    !isBusy &&
    last?.type === "user" &&
    pendingMessages.some(({ id }) => rows.at(-1)?.key === `input:${id}`)
  useEffect(() => {
    if (starting || !pendingMessages.length || submissions.length === pendingMessages.length) return
    const done = pendingMessages.filter((item) => item.accepted && !submissions.includes(item))
    if (done.length) setPending((items) => items.filter((item) => !done.includes(item)))
  }, [pendingMessages, setPending, starting, submissions])
  const inputs = queue.filter(
    (item) =>
      item.state === "failed" ||
      item.state === "recovered" ||
      (!renderedInputs.has(`input:${item.id}`) && !renderedMessages.has(item.message_id ?? ""))
  )
  const activeSteers = inputs.filter(
    (item) =>
      item.delivery === "steer" &&
      !item.error &&
      (item.state === "queued" || item.state === "sending")
  )
  const pendingInputs = [
    ...submissions
      .filter(({ input }) => input.delivery === "steer")
      .map(({ id, input, progress }) => ({
        id,
        text: input.text.trim(),
        files: input.files,
        progress,
        author: user,
      })),
    ...activeSteers
      .filter((item) => !submissions.some((pending) => pending.id === item.id))
      .map((item) => ({
        id: item.id,
        text: item.content.text,
        files: item.content.attachments,
        progress: undefined,
        author: item.author,
      })),
  ]
  const timelineRows = [
    ...rows,
    ...pendingInputs.map((input) => ({
      ...input,
      key: `input:${input.id}`,
      type: "pending" as const,
    })),
  ]

  const actorUserIDs = useMemo(
    () =>
      [
        ...new Set(
          rows.flatMap((row) =>
            row.type === "user" && row.actor?.type === "user" ? [row.actor.id] : []
          )
        ),
      ].sort(),
    [rows]
  )
  const actorProfilesQuery = useQuery(
    queryOptions({
      enabled: actorUserIDs.length > 0,
      queryKey: ["message-actors", ...actorUserIDs],
      queryFn: async () => {
        const response = await fetch("/api/message-actors", {
          body: JSON.stringify({ userIds: actorUserIDs }),
          headers: { "Content-Type": "application/json" },
          method: "POST",
        })
        if (!response.ok) throw new Error("Failed to load message senders")
        return messageActorProfilesSchema.parse(await response.json())
      },
      staleTime: 60_000,
    })
  )
  const actorProfiles = useMemo(() => {
    const profiles = new Map(
      actorProfilesQuery.data?.profiles.map((profile) => [profile.id, profile]) ?? []
    )
    // Queue acknowledgements omit photos, so keep our known profile during delivery.
    if (user && !profiles.has(user.id))
      profiles.set(user.id, { id: user.id, name: user.name, image: user.image ?? null })
    return profiles
  }, [actorProfilesQuery.data, user])
  const showStarter =
    !hasSession && !isPending && rows.length === 0 && !sending && pendingInputs.length === 0

  const showHistorySkeleton = isPending && rows.length === 0 && pendingInputs.length === 0
  return {
    activity,
    reverted,
    rows,
    recoveredError,
    queued: {
      items: inputs.filter((item) => !activeSteers.includes(item)),
      submissions: submissions.filter(({ input }) => input.delivery === "queue"),
    },
    steering:
      starting ||
      activeSteers.length > 0 ||
      submissions.some(({ input }) => input.delivery === "steer"),
    timelineRows,
    actorProfiles,
    showStarter,
    showHistorySkeleton,
  }
}
