import { AgentIcon, AgentStatusGlyph, useAgentReadinessState } from "@/components/agent-readiness"
import { Context } from "@/components/ai-elements/context"
import type { PromptInputMessage } from "@/components/ai-elements/prompt-input"
import {
  PromptInputAction,
  PromptInputBody,
  PromptInputButton,
  PromptInputTextarea,
} from "@/components/ai-elements/prompt-input"
import { AgentPresence } from "@/components/interior/agent-presence"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import {
  SelectTrigger as ReasoningSelectTrigger,
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectValue,
} from "@/components/ui/select"
import type { TimelineRow } from "@/features/transcript/timeline"
import type { ChatInput } from "@/lib/gateway/client"
import { cn } from "@/lib/utils"
import type { QueryKey } from "@tanstack/react-query"
import { CircleAlert, HammerIcon, LockKeyhole, PencilRulerIcon } from "lucide-react"
import type { ReactNode, RefObject } from "react"
import { toast } from "sonner"
import { chatAttachmentConfig, chatAttachmentErrorMessage } from "./attachments"
import { useChatContext } from "./chat-context"
import {
  ChatPromptInput,
  PromptInputAttachmentButton,
  PromptInputAttachmentsDisplay,
} from "./chat-input"
import { chatColumn } from "./chat-timeline"
import styles from "./composer.module.css"
import type { SessionDraft } from "./drafts"
import { sessionDrafts } from "./drafts"
import { WorkingShimmer } from "./timeline-row"
import type { ComposerRef } from "./use-chat-edits"
import type { AssistantUsage } from "./use-chat-models"

function AgentNameStatus({ name, workspaceId }: { name: string; workspaceId: string }) {
  const readiness = useAgentReadinessState(name, workspaceId)
  return <AgentStatusGlyph readiness={readiness} className="ml-auto" />
}

export function AgentPicker({
  agentNames,
  disabled,
  onAgentChange,
}: {
  agentNames: string[]
  disabled: boolean
  onAgentChange: (agent: string) => void
}) {
  const { agentName, sessionId, workspaceId } = useChatContext()
  return (
    <Select
      disabled={disabled || agentNames.length < 2}
      onValueChange={onAgentChange}
      value={agentName}
    >
      <ReasoningSelectTrigger
        aria-label={sessionId ? "Agent locked for this chat" : "Choose agent"}
        className="h-7 max-w-64 min-w-0 border-0 bg-transparent px-1.5 text-xs shadow-none hover:bg-foreground/5"
        size="sm"
      >
        <SelectValue />
      </ReasoningSelectTrigger>
      <SelectContent align="start" position="popper" side="top" sideOffset={6}>
        <SelectGroup>
          {agentNames.map((name) => (
            <SelectItem key={name} value={name}>
              <AgentIcon name={name} workspaceId={workspaceId} />
              {name}
              <AgentNameStatus name={name} workspaceId={workspaceId} />
            </SelectItem>
          ))}
        </SelectGroup>
      </SelectContent>
    </Select>
  )
}

export function ChatActivity({
  activity,
  showWork,
  waitingReason,
  rows,
}: {
  activity?: { thinking: boolean; responding: boolean; text?: string }
  showWork: boolean
  waitingReason?: string
  rows: TimelineRow[]
}) {
  const waiting = Boolean(waitingReason)
  const presence = waiting ? "waiting" : activity?.thinking ? "thinking" : "working"
  return !activity?.responding &&
    (!showWork ||
      waiting ||
      !rows.some(
        (row) =>
          row.type === "assistant" &&
          row.isStreaming &&
          row.entries.some((entry) => entry.type === "work")
      )) ? (
    <div
      className={cn(styles.historyReady, "mb-3 flex min-h-12 items-center gap-2")}
      role="status"
      aria-live="polite"
    >
      <AgentPresence state={presence} size={44} />
      {waiting ? (
        <span className="text-sm text-muted-foreground">{waitingReason}</span>
      ) : (
        <WorkingShimmer text={showWork && activity?.thinking ? "Thinking" : activity?.text} />
      )}
    </div>
  ) : null
}

export function ChatComposer({
  composerDock,
  showStarter,
  greeting,
  requests,
  recoveredError,
  statusRow,
  activity,
  children,
}: {
  composerDock: RefObject<HTMLDivElement | null>
  showStarter: boolean
  greeting: ReactNode
  requests: ReactNode
  recoveredError?: { label: string; body?: string }
  statusRow: ReactNode
  activity: ReactNode
  children: ReactNode
}) {
  return (
    <div
      ref={composerDock}
      className={cn(
        "@container/chat pointer-events-none absolute right-[var(--browser-preview-right,0px)] left-0 z-30 flex max-h-full min-h-0 flex-col",
        showStarter ? "top-1/2 -translate-y-1/2" : "bottom-0 bg-background pb-4"
      )}
    >
      <div
        className={cn(
          chatColumn,
          "pointer-events-auto flex min-h-0 w-[calc(100%-1.5rem)] flex-col in-data-browser-beside:mr-3 sm:w-[calc(100%-2.5rem)] sm:in-data-browser-beside:mr-5",
          showStarter ? "gap-8" : "min-w-0 bg-background"
        )}
      >
        {showStarter ? greeting : null}
        {requests}
        {recoveredError ? (
          <Alert className="mb-3" variant="destructive">
            <CircleAlert aria-hidden="true" />
            <AlertTitle>{recoveredError.label}</AlertTitle>
            {recoveredError.body ? (
              <AlertDescription>{recoveredError.body}</AlertDescription>
            ) : null}
          </Alert>
        ) : null}
        {showStarter ? null : statusRow}

        {activity}
        <div className={cn(styles.shell, "relative w-full shrink-0")}>
          {/* Below the starter's composer the line floats, so the centred greeting never jumps. */}
          {showStarter ? statusRow : null}

          {children}
        </div>
      </div>
    </div>
  )
}

type QueueEdit = {
  queueEdit?: SessionDraft
  editSaving: boolean
  closeQueueEdit: () => void
  editStale?: boolean
  saveQueueEdit: (message: PromptInputMessage) => Promise<void>
}
type ComposerDraft = {
  draftId?: string
  draftKey: QueryKey
  draftMessage?: PromptInputMessage
  initialMessage?: PromptInputMessage
  composerRef: ComposerRef
}
type PromptActions = {
  inputDisabled: boolean
  submitDisabled: boolean
  busy: boolean
  isStopping: boolean
  canStop: boolean
  handleStop: () => Promise<void>
  defaultDelivery: ChatInput["delivery"]
  alternateDelivery: ChatInput["delivery"]
  handleSubmit: (message: PromptInputMessage, delivery?: ChatInput["delivery"]) => Promise<void>
}

export function ChatControls({
  draft,
  edit,
  actions,
  modeControl,
  lockedOut,
  reading,
  promptMobile,
  contextUsage,
  modelSelector,
  children,
  wakeup,
}: {
  draft: ComposerDraft
  edit: QueueEdit
  actions: PromptActions
  modeControl: { mode: string; tooltip: string; disabled: boolean; toggle: () => void }
  lockedOut: boolean
  reading: boolean
  promptMobile: boolean
  contextUsage?: AssistantUsage
  modelSelector: ReactNode
  children: ReactNode
  wakeup: {
    showWakeButton: boolean
    sendWaiting: boolean
    wakeOnIntent: () => void
    nudgeAgent: () => void
  }
}) {
  const { agentName, sessionId, workspaceId, userID, coding } = useChatContext()
  const { draftId, draftKey, draftMessage, initialMessage, composerRef } = draft
  const { queueEdit, editSaving, closeQueueEdit, editStale, saveQueueEdit } = edit
  const {
    inputDisabled,
    submitDisabled,
    busy,
    isStopping,
    canStop,
    handleStop,
    defaultDelivery,
    alternateDelivery,
    handleSubmit,
  } = actions
  const { mode, tooltip, disabled: modeDisabled, toggle: toggleMode } = modeControl
  const { showWakeButton, sendWaiting, wakeOnIntent, nudgeAgent } = wakeup
  const composerDraftID = sessionId ?? draftId

  return (
    <>
      {queueEdit ? (
        <div
          className="flex items-center justify-between gap-3 px-4 pt-3 text-xs text-muted-foreground"
          role="status"
        >
          <span>
            {editStale
              ? "This message changed or started. Your edits are saved locally."
              : "Editing queued message"}
          </span>
          <div className="flex gap-2">
            {editStale ? (
              <Button
                type="button"
                size="sm"
                variant="ghost"
                disabled={editSaving}
                onClick={async () => {
                  const message = composerRef.current?.getMessage()
                  const recovered = await sessionDrafts.start(
                    queueEdit.scope,
                    "",
                    agentName,
                    crypto.randomUUID()
                  )
                  sessionDrafts.update(recovered.scope, recovered.id, { message })
                  closeQueueEdit()
                  toast.info("Edits recovered as a draft")
                }}
              >
                Keep as draft
              </Button>
            ) : null}
            <Button
              type="button"
              size="sm"
              variant="ghost"
              disabled={editSaving}
              onClick={closeQueueEdit}
            >
              Cancel edit
            </Button>
          </div>
        </div>
      ) : null}
      {lockedOut ? (
        <Alert className="mb-3">
          <LockKeyhole aria-hidden />
          <AlertDescription>
            This chat is locked. You can read it, but not participate.
          </AlertDescription>
        </Alert>
      ) : null}
      <ChatPromptInput
        key={queueEdit?.id ?? "composer"}
        draftKey={queueEdit ? ["queueEdit", queueEdit.scope, queueEdit.id] : draftKey}
        savedDraft={
          queueEdit ??
          ((!coding || !sessionId) && userID && composerDraftID
            ? {
                id: composerDraftID,
                sessionID: sessionId,
                scope: sessionId
                  ? `${userID}:${workspaceId}:${agentName}:${sessionId}`
                  : `${userID}:${workspaceId}`,
                agentName,
              }
            : undefined)
        }
        initialMessage={queueEdit?.message ?? initialMessage}
        className={cn(styles.host, "relative z-10 rounded-3xl")}
        controllerRef={composerRef}
        disabled={inputDisabled || editSaving}
        submitDisabled={submitDisabled || editSaving || Boolean(editStale)}
        clearOnSubmit={!queueEdit}
        globalDrop
        maxFileSize={chatAttachmentConfig.maxFileSizeBytes}
        maxFiles={chatAttachmentConfig.maxFileCount}
        mobile={promptMobile}
        multiple
        onError={(code) => {
          toast.error(chatAttachmentErrorMessage(code))
        }}
        delivery={defaultDelivery}
        alternateDelivery={alternateDelivery}
        onSubmit={(message, _event, delivery) =>
          queueEdit ? saveQueueEdit(message) : handleSubmit(message, delivery)
        }
      >
        <PromptInputAttachmentsDisplay agentName={agentName} />
        <PromptInputBody
          className={cn(
            styles.body,
            "grid grid-cols-[auto_minmax(0,1fr)_auto] items-center gap-x-2 px-4 sm:px-5"
          )}
          data-reading={reading ? true : undefined}
        >
          <div
            className={cn(
              "col-start-2 row-start-2 flex items-center gap-1",
              coding && "border-l border-border/70 pl-2"
            )}
          >
            {coding ? (
              <PromptInputButton
                aria-label="Chat mode"
                aria-pressed={mode === "plan"}
                aria-keyshortcuts="Shift+Tab"
                className={cn(
                  "h-8 w-18 justify-start gap-1.5 rounded-lg px-2.5 text-xs transition-colors",
                  mode === "plan"
                    ? "bg-accent text-accent-foreground hover:bg-accent/80"
                    : "text-muted-foreground hover:text-foreground"
                )}
                disabled={modeDisabled}
                onClick={toggleMode}
                tooltip={{
                  content: tooltip,
                  shortcut: "Shift+Tab",
                }}
              >
                {mode === "plan" ? <PencilRulerIcon /> : <HammerIcon />}
                {mode === "plan" ? "Plan" : mode === "build" ? "Build" : mode}
              </PromptInputButton>
            ) : null}
          </div>
          <PromptInputTextarea
            defaultValue={draftMessage?.text}
            className="col-span-full col-start-1 row-start-1 self-stretch px-0 py-0 text-[15px] leading-6 placeholder:text-muted-foreground/80"
            disabled={inputDisabled}
            placeholder={
              showWakeButton ? `You can message ${agentName} once it's awake` : undefined
            }
            // Autosize replays input after programmatic edits; only typing wakes.
            onInput={(event) => {
              if (event.nativeEvent.isTrusted) wakeOnIntent()
            }}
            onKeyDown={(event) => {
              if (
                sendWaiting &&
                event.key === "Enter" &&
                !event.shiftKey &&
                !event.altKey &&
                !event.repeat &&
                !event.nativeEvent.isComposing
              )
                nudgeAgent()
              if (
                !coding ||
                modeDisabled ||
                event.key !== "Tab" ||
                !event.shiftKey ||
                event.altKey ||
                event.ctrlKey ||
                event.metaKey ||
                event.nativeEvent.isComposing
              )
                return
              event.preventDefault()
              if (!event.repeat) toggleMode()
            }}
          />
          <div className="contents">
            <div className="col-start-1 row-start-2 min-w-0">{modelSelector}</div>
            <div className={cn(styles.actions, "col-start-3 row-start-2 flex items-center gap-2")}>
              <PromptInputAttachmentButton disabled={inputDisabled} />
              {contextUsage?.maxTokens && contextUsage.maxTokens > 0 ? (
                <Context
                  maxTokens={contextUsage.maxTokens}
                  usage={contextUsage.usage}
                  usedTokens={contextUsage.usedTokens}
                />
              ) : null}
              <PromptInputAction
                busy={busy}
                stopping={isStopping}
                disabled={submitDisabled || editSaving || Boolean(editStale)}
                canStop={!inputDisabled && canStop}
                editing={Boolean(queueEdit)}
                onStop={() => void handleStop()}
              />
            </div>
          </div>
        </PromptInputBody>
      </ChatPromptInput>
      <div
        className={cn(
          styles.context,
          "absolute inset-x-5.5 bottom-0 z-0 flex h-10 items-end gap-2 px-3 pb-1"
        )}
      >
        {children}
      </div>
    </>
  )
}
