"use client"

import { useAgentReadiness } from "@/components/agent-readiness"
import { useUnsupported } from "@/components/cluster-features"
import { type PromptInputMessage } from "@/components/ai-elements/prompt-input"
import { type ChatSessionPreference, type CodingTextRequest } from "@/lib/gateway/client"
import type { SessionInfo } from "@opencode/client"
import { useContext, useImperativeHandle, useLayoutEffect, useState, type ReactNode } from "react"
import { createPortal } from "react-dom"
import { AgentPresence } from "@/components/interior/agent-presence"
import { turnPresence } from "./session-activity"
import { AgentStatusRow } from "./agent-wake"
import { ApprovalRequests } from "./approval-requests"
import { DelegatedBrowser } from "./browser-card"
import type { BrowserActivity } from "./browser-session"
import { AgentPicker, type ChatAgent } from "./agent-picker"
import { ChatComposer, ChatControls } from "./chat-composer"
import { ChatContext } from "./chat-context"
import { chatActivityRow, ChatTimeline } from "./chat-timeline"
import {
  createReadyGate,
  createSubmitHandler,
  followUpDelivery,
  remoteChatNotice,
  useReadyGate,
} from "./delivery"
import { ChatActivityContext, ChatFollowUpContext, useRegisterVisibleChat } from "./display"
import { RevertDock } from "./docks"
import { ModelSelector } from "./model-selector"
import { NewSessionGreeting } from "./new-session-greeting"
import { ChatQueue } from "./queue"
import { useQueueEdits, useTurnRevert } from "./use-chat-edits"
import { useChatModels } from "./use-chat-models"
import {
  useBackgroundTasks,
  useChatDraft,
  useChatHistory,
  useRememberAgent,
} from "./use-chat-session"
import { useOpencodeSend, type CreateSession, type SessionStarter } from "./use-opencode-send"
import { useTimelineRows } from "./use-timeline-rows"
import { useTimelineScroll } from "./use-timeline-scroll"

export type ChatProps = {
  presenceSlot?: HTMLDivElement | null
  coding?: boolean
  draftId?: string
  draftMode?: SessionInfo["agent"]
  onDraftModeChange?: (mode: string) => void
  draftModel?: CodingTextRequest["model"]
  onDraftModelChange?: (model: NonNullable<CodingTextRequest["model"]>) => void
  revertDisabled?: boolean
  createSession?: CreateSession
  composerContext?: (disabled: boolean) => ReactNode
  agentName: string
  agents: ChatAgent[]
  chatPreferences?: ChatSessionPreference
  initialMessage?: PromptInputMessage
  projectName?: string
  firstName?: string
  greetingIndex?: number
  promptMobile?: boolean
  navigationPending?: boolean
  sessionId?: string
  workspaceId: string
  onAgentChange: (agentName: string) => void
  onSessionCreated: (sessionId: string) => void
  sessionStarter: SessionStarter
  onBrowserActivity: (activity: BrowserActivity | undefined) => void
}

export default function Chat(props: ChatProps) {
  const { agentName, workspaceId, sessionId, draftId, coding = false, promptMobile = false } = props
  const showWork = useContext(ChatActivityContext)
  useRegisterVisibleChat()
  const followUpBehavior = useContext(ChatFollowUpContext)
  const { agent, readiness, wake, wakePending } = useAgentReadiness(agentName, workspaceId, {
    initial: props.agents.find((agent) => agent.name === agentName)?.status,
    wakeOnOpen: Boolean(sessionId),
  })
  const { draft, user, promoteDraft } = useChatDraft(props)
  const { composerRef, draftKey } = draft
  const userID = user?.id
  const identity = { agentName, workspaceId, sessionId, coding, userID }
  const [agentReady] = useState(createReadyGate)
  const send = useOpencodeSend(
    agentName,
    workspaceId,
    sessionId,
    promoteDraft,
    props.createSession,
    agentReady.wait
  )
  const {
    queue,
    queueError,
    updateInput,
    canSubmit,
    isStopping,
    hasSession,
    sendState,
    pending: pendingMessages,
  } = send
  useImperativeHandle(props.sessionStarter, () => send.startSession)
  const unsupported = useUnsupported("Conversations", "Interactive", "AgentLifecycle")
  const offline =
    unsupported !== undefined || send.remote?.connected === false || Boolean(agent?.observed_at)
  const live = readiness.kind === "idle" && !offline
  const remoteMessage = remoteChatNotice(send.remote, send.stopSaved, offline, unsupported)
  const rememberAgent = useRememberAgent(workspaceId, userID, props.chatPreferences)
  const chat = useChatHistory(
    identity,
    send.resolvedSessionID,
    userID,
    readiness,
    send.stepsActive,
    offline
  )
  const { history, paging, isBusy, isPending, blocked, pane, waitingReason } = chat
  const background = useBackgroundTasks(
    workspaceId,
    agentName,
    send.resolvedSessionID,
    coding,
    history.messages,
    send.remote?.connected === false
  )
  const {
    selector,
    modelNotice,
    selection,
    modeControl,
    restoreModel,
    nudge,
    nudgeAgent,
    wakePicked,
    contextUsage,
  } = useChatModels(props, history, { readiness, wake, loaded: chat.loaded })
  useReadyGate(
    agentReady,
    agentName,
    readiness.kind,
    live && !selector.loading
      ? { model: selection.selectedModel, variant: selection.selectedReasoningVariant }
      : undefined
  )
  const { handleRevert, recoverRejection, restore, restoringId, revertPending } = useTurnRevert(
    identity,
    history,
    composerRef,
    isStopping
  )
  const { edit, beginQueueEdit, restoreInput, handleStop, clearRecoveredInput } = useQueueEdits(
    identity,
    { composerRef, draftKey, restoreModel },
    { queue, queueLoaded: send.queueLoaded, abortMessage: send.abortMessage, updateInput, blocked }
  )
  const { queueEdit } = edit
  const {
    rows,
    timelineRows,
    actorProfiles,
    activity,
    showStarter,
    showHistorySkeleton,
    recoveredError,
    queued,
    steering,
    reverted,
  } = useTimelineRows(
    { ...history, showWork, coding, background, isBusy },
    {
      ...paging,
      sessionId,
      revertPending,
      recoverRejection,
      isRefreshingHistory: chat.refreshing,
      loadError: chat.historyFailed,
    },
    { user, queue, pendingMessages, setPending: send.setPending, hasSession, isStopping, isPending }
  )
  const { onBrowserActivity } = props
  const browsing = activity?.browser
  const step = browsing?.step ?? (activity?.delegated && "Browsing")
  const progress = browsing ? browsing.progress : activity?.delegated?.task
  const stepTab = browsing?.tabId
  // Before paint, so the card never shows a step late.
  useLayoutEffect(() => {
    onBrowserActivity(step === undefined ? undefined : { step, progress, tabId: stepTab })
    return () => onBrowserActivity(undefined)
  }, [onBrowserActivity, step, progress, stepTab])
  const presence = turnPresence(
    live ? (chat.activity ?? (steering ? "Working" : null)) : null,
    activity?.phase
  )
  const motion = {
    state: presence,
    eventId: chat.activity === "Working" ? activity?.eventId : chat.completedId,
  }
  const activityNotice =
    waitingReason && !showHistorySkeleton && pane === "transcript" && !chat.historyFailed
      ? chat.notice
      : undefined
  const activityRow =
    live && presence !== "waiting" && (isBusy || steering || waitingReason)
      ? chatActivityRow({ motion, activity, showWork, waitingReason, notice: activityNotice })
      : null
  const { scroll, followSubmission } = useTimelineScroll(identity, timelineRows)

  const lockedOut = !coding && chat.lockedOut
  const inputDisabled =
    lockedOut ||
    chat.sessionUnavailable ||
    pane !== "transcript" ||
    Boolean(props.navigationPending) ||
    (!sessionId && sendState === "submitted")
  const loading = (live || coding) && isPending
  const modeMissing = coding && !modeControl.available
  const unavailable = offline || chat.sessionUnavailable || isStopping || revertPending
  const submitDisabled =
    inputDisabled ||
    unavailable ||
    selection.sendWaiting ||
    loading ||
    modeMissing ||
    (live && !selection.selectedModel) ||
    !canSubmit
  const modeDisabled =
    inputDisabled ||
    isPending ||
    revertPending ||
    sendState === "submitted" ||
    !modeControl.canToggle
  const running = isBusy || steering
  const canSteer =
    !blocked &&
    !history.messages.some(
      (message) => message.type === "compaction" && message.status === "running"
    )
  const delivery = followUpDelivery(running, canSteer, followUpBehavior)
  const handleSubmit = createSubmitHandler(
    { ...identity, draftId },
    selection,
    { live, loading, modeMissing, mode: modeControl.mode, blocked, unavailable },
    { sendMessage: send.sendMessage, followSubmission, clearRecoveredInput }
  )

  let notice = chat.notice ?? modelNotice
  if (activityNotice && activityRow) notice = undefined
  if (remoteMessage) {
    notice = {
      message: remoteMessage,
      ...(offline && hasSession && send.canStop && !isStopping
        ? { action: "Request Stop", onClick: () => void handleStop() }
        : {}),
    }
  }

  function pickAgent(name: string) {
    // Picking an Agent is intent to use it, unlike its preselection.
    wakePicked(name)
    props.onAgentChange(name)
    rememberAgent(name)
  }

  return (
    <ChatContext value={identity}>
      {props.presenceSlot &&
        createPortal(
          <AgentPresence {...(activityRow ? {} : motion)} size={32} />,
          props.presenceSlot
        )}
      <div className="absolute inset-0 flex min-h-0 flex-1 flex-col justify-end overflow-hidden">
        <ChatTimeline
          showStarter={showStarter}
          visible={pane !== "wake"}
          showHistorySkeleton={!offline && (pane === "hold" || showHistorySkeleton)}
          rows={rows}
          timelineRows={timelineRows}
          activity={
            live && !browsing && activity?.delegated ? (
              <>
                <DelegatedBrowser since={activity.delegated.since} />
                {activityRow}
              </>
            ) : (
              activityRow
            )
          }
          actorProfiles={actorProfiles}
          live={live}
          isBusy={isBusy}
          waiting={Boolean(waitingReason)}
          handleRevert={handleRevert}
          revertDisabled={Boolean(props.revertDisabled) || isBusy || isStopping || revertPending}
          paging={paging}
          scroll={scroll}
        >
          {offline && !history.messages.length && send.remote?.recent_inputs?.length ? (
            <section aria-label="Saved messages" className="space-y-4 text-sm">
              <h2 className="font-medium text-muted-foreground">Recently delivered messages</h2>
              {send.remote.recent_inputs.toReversed().map((item, index) => (
                <div key={index} className="space-y-1">
                  <p className="text-xs text-muted-foreground">
                    {item.author} · {new Date(item.created_at).toLocaleString()}
                  </p>
                  <p className="wrap-anywhere whitespace-pre-wrap">{item.prompt || "Attachment"}</p>
                </div>
              ))}
            </section>
          ) : null}
          <ChatQueue
            {...queued}
            error={queueError}
            onUpdate={updateInput}
            onRestore={restoreInput}
            editingID={queueEdit?.queueEdit?.item.id}
            editDisabled={offline || isStopping || blocked || Boolean(queueEdit)}
            sendDisabled={blocked || isStopping || !canSubmit || !live}
            asleep={!live}
            onEdit={beginQueueEdit}
          />
          <RevertDock
            items={reverted}
            onRestore={restore}
            pending={revertPending}
            restoringId={restoringId}
            files={history.session?.revert?.files}
            waitingFor={live ? undefined : agentName}
          />
        </ChatTimeline>
        <ChatComposer
          showStarter={showStarter}
          greeting={
            <NewSessionGreeting
              projectName={props.projectName}
              firstName={props.firstName}
              greetingIndex={props.greetingIndex}
            />
          }
          requests={
            !offline && (
              <ApprovalRequests
                key={chat.requests.permissionRequest?.id ?? chat.requests.formRequest?.id}
                {...chat.requests}
              />
            )
          }
          recoveredError={recoveredError}
          notice={notice}
          statusRow={
            !offline && chat.statusShown ? (
              <AgentStatusRow
                className={showStarter ? "absolute top-full left-0 mt-5" : "mb-4"}
                name={agentName}
                readiness={readiness}
                nudge={nudge}
                retrying={wakePending}
                wake={wake}
                showWakeButton={pane === "wake"}
              />
            ) : null
          }
        >
          <ChatControls
            skills={{
              attached: agent?.skills,
              live,
              directory: history.session?.location.directory,
              permissions: modeControl.permissions,
            }}
            draft={draft}
            edit={edit}
            actions={{
              inputDisabled,
              sending: sendState === "submitted",
              submitDisabled,
              busy:
                running ||
                send.remote?.active ||
                send.stepsActive ||
                isStopping ||
                queue.some((item) => item.state !== "recovered"),
              isStopping,
              canStop: send.canStop,
              handleStop,
              ...delivery,
              handleSubmit,
            }}
            modeControl={{
              mode: modeControl.mode,
              tooltip: modeControl.tooltip,
              disabled: modeDisabled,
              toggle: () => {
                if (coding && !modeDisabled) modeControl.toggle()
              },
            }}
            lockedOut={lockedOut}
            reading={scroll.reading && !showStarter}
            promptMobile={promptMobile}
            contextUsage={contextUsage}
            modelSelector={
              <ModelSelector
                {...selector}
                live={live}
                inputDisabled={inputDisabled}
                promptMobile={promptMobile}
              />
            }
            wakeup={{
              showWakeButton: pane === "wake",
              sendWaiting: selection.sendWaiting,
              wakeOnIntent: selection.wakeOnIntent,
              nudgeAgent,
            }}
          >
            <AgentPicker
              agents={props.agents}
              disabled={hasSession || send.creationStarted || sendState === "submitted"}
              onAgentChange={pickAgent}
            />
            {props.composerContext?.(inputDisabled || hasSession || sendState === "submitted")}
          </ChatControls>
        </ChatComposer>
        <span className="sr-only" role="status" aria-live="polite">
          {presence === "waiting"
            ? waitingReason
            : nudge && selection.sendWaiting
              ? "Still waking. Your message is a draft."
              : ""}
        </span>
      </div>
    </ChatContext>
  )
}
