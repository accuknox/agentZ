"use client"

import { useAgentReadiness } from "@/components/agent-readiness"
import { type PromptInputMessage } from "@/components/ai-elements/prompt-input"
import {
  type AgentStatus,
  type ChatSessionPreference,
  type CodingTextRequest,
} from "@/lib/gateway/client"
import type { SessionInfo } from "@opencode/client"
import { useContext, useState, type ReactNode } from "react"
import { AgentStatusRow } from "./agent-wake"
import { ApprovalRequests } from "./approval-requests"
import { AgentPicker, ChatActivity, ChatComposer, ChatControls } from "./chat-composer"
import { ChatContext } from "./chat-context"
import { ChatTimeline } from "./chat-timeline"
import { createReadyGate, createSubmitHandler, followUpDelivery, useReadyGate } from "./delivery"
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
import { useOpencodeSend, type CreateSession } from "./use-opencode-send"
import { useTimelineRows } from "./use-timeline-rows"
import { useTimelineScroll } from "./use-timeline-scroll"

export type ChatProps = {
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
  agentStatus?: AgentStatus
  agentNames: string[]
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
}

export default function Chat(props: ChatProps) {
  const {
    agentName,
    workspaceId,
    sessionId,
    draftId,
    initialMessage,
    coding = false,
    promptMobile = false,
  } = props
  const showWork = useContext(ChatActivityContext)
  useRegisterVisibleChat()
  const followUpBehavior = useContext(ChatFollowUpContext)
  const { readiness, wake, wakePending } = useAgentReadiness(agentName, workspaceId, {
    initial: props.agentStatus,
    wakeOnOpen: Boolean(sessionId),
  })
  const live = readiness.kind === "idle"
  const { composerRef, user, draftKey, draftMessage, promoteDraft } = useChatDraft(props)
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
  const rememberAgent = useRememberAgent(workspaceId, userID, props.chatPreferences)
  const chat = useChatHistory(identity, send.resolvedSessionID, userID, readiness, send.stepsActive)
  const { history, paging, isBusy, isPending, blocked, pane, waitingReason } = chat
  const background = useBackgroundTasks(
    workspaceId,
    agentName,
    send.resolvedSessionID,
    coding,
    history.messages
  )
  const {
    selector,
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
    { user, queue, pendingMessages, hasSession, isStopping, isPending }
  )
  const { scroll, composerDock, followSubmission } = useTimelineScroll(
    identity,
    timelineRows,
    showStarter
  )

  const lockedOut = !coding && chat.lockedOut
  const inputDisabled =
    lockedOut ||
    chat.sessionUnavailable ||
    pane !== "transcript" ||
    Boolean(props.navigationPending) ||
    (!sessionId && sendState === "submitted")
  const loading = (live || coding) && isPending
  const modeMissing = coding && !modeControl.available
  const unavailable = chat.sessionUnavailable || isStopping || revertPending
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

  function pickAgent(name: string) {
    // Picking an Agent is intent to use it, unlike its preselection.
    wakePicked(name)
    props.onAgentChange(name)
    rememberAgent(name)
  }

  return (
    <ChatContext value={identity}>
      <div className="absolute inset-0 flex min-h-0 flex-1 flex-col justify-end overflow-hidden">
        <ChatTimeline
          showStarter={showStarter}
          visible={pane === "transcript"}
          showHistorySkeleton={showHistorySkeleton}
          rows={rows}
          timelineRows={timelineRows}
          actorProfiles={actorProfiles}
          live={live}
          isBusy={isBusy}
          waiting={Boolean(waitingReason)}
          handleRevert={handleRevert}
          revertDisabled={Boolean(props.revertDisabled) || isBusy || isStopping || revertPending}
          paging={paging}
          scroll={scroll}
        >
          <ChatQueue
            {...queued}
            error={queueError}
            onUpdate={updateInput}
            onRestore={restoreInput}
            editingID={queueEdit?.queueEdit?.item.id}
            editDisabled={blocked || Boolean(queueEdit)}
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
          composerDock={composerDock}
          showStarter={showStarter}
          greeting={
            <NewSessionGreeting
              projectName={props.projectName}
              firstName={props.firstName}
              greetingIndex={props.greetingIndex}
            />
          }
          requests={<ApprovalRequests {...chat.requests} />}
          recoveredError={recoveredError}
          statusRow={
            chat.statusShown ? (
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
          activity={
            live && (isBusy || waitingReason) ? (
              <ChatActivity
                activity={activity}
                showWork={showWork}
                waitingReason={waitingReason}
                rows={rows}
              />
            ) : null
          }
        >
          <ChatControls
            draft={{ draftId, draftKey, draftMessage, initialMessage, composerRef }}
            edit={edit}
            actions={{
              inputDisabled,
              submitDisabled,
              busy:
                running ||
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
            reading={!scroll.timelineFollowing && !showStarter}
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
              agentNames={props.agentNames}
              disabled={hasSession || send.creationStarted || sendState === "submitted"}
              onAgentChange={pickAgent}
            />
            <span className="sr-only" role="status" aria-live="polite">
              {nudge && selection.sendWaiting ? "Still waking. Your message is a draft." : ""}
            </span>
            {props.composerContext?.(inputDisabled || hasSession || sendState === "submitted")}
          </ChatControls>
        </ChatComposer>
      </div>
    </ChatContext>
  )
}
