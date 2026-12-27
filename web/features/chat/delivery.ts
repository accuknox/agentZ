import type { AgentReadiness } from "@/components/agent-readiness"
import { type PromptInputMessage } from "@/components/ai-elements/prompt-input"
import type { ProviderModelItem } from "@/data/types"
import { type ChatInput, type RemoteChatState } from "@/lib/gateway/client"
import { useEffect } from "react"
import { toast } from "sonner"
import type { ChatIdentity } from "./chat-context"
import { sessionDrafts } from "./drafts"
import type { SendMessageInput } from "./use-opencode-send"

export function remoteChatNotice(
  remote: RemoteChatState | undefined,
  stopSaved: boolean,
  offline: boolean,
  unsupported?: string
) {
  if (offline && stopSaved) return "Stop is saved. Work may continue until the cluster confirms it."
  if (stopSaved && remote)
    return "Stopping. Checking for background work and any tasks that resumed after a restart."
  if (offline) {
    const asOf = remote?.last_updated
      ? " Last conversation update " + new Date(remote.last_updated).toLocaleString() + "."
      : ""
    const cause = unsupported ?? "Cluster disconnected. Live history and files are unavailable."
    return cause + " Your draft stays here." + asOf
  }
  if (remote?.stopped_at && !remote.active)
    return (
      "Stopped at " +
      new Date(remote.stopped_at).toLocaleString() +
      ". External actions may already have taken effect."
    )
  return undefined
}

type Delivery = ChatInput["delivery"]
export function followUpDelivery(running: boolean, canSteer: boolean, preference: Delivery) {
  if (!canSteer) return { defaultDelivery: "queue", alternateDelivery: "queue" } as const
  if (!running) return { defaultDelivery: "steer", alternateDelivery: "steer" } as const
  return {
    defaultDelivery: preference,
    alternateDelivery: preference === "steer" ? "queue" : "steer",
  } as const
}

export type AgentReady = { model?: ProviderModelItem; variant?: string }

// A new chat's session is created by its Agent, so its first send waits for
// the Agent to wake and read its models.
export function createReadyGate() {
  let ready: AgentReady | undefined
  const waiters = new Set<PromiseWithResolvers<AgentReady>>()
  return {
    wait(): Promise<AgentReady> {
      if (ready) return Promise.resolve(ready)
      const waiter = Promise.withResolvers<AgentReady>()
      waiters.add(waiter)
      return waiter.promise
    },
    settle(next: AgentReady | undefined) {
      ready = next
      if (!next) return
      for (const waiter of waiters) waiter.resolve(next)
      waiters.clear()
    },
    fail(error: Error) {
      for (const waiter of waiters) waiter.reject(error)
      waiters.clear()
    },
  }
}

export function useReadyGate(
  gate: ReturnType<typeof createReadyGate>,
  agentName: string,
  readiness: AgentReadiness["kind"],
  ready: AgentReady | undefined
) {
  const open = ready !== undefined
  const model = ready?.model
  const variant = ready?.variant
  useEffect(() => gate.settle(open ? { model, variant } : undefined), [gate, open, model, variant])
  // A send starts while the Agent is asleep only after requesting its wake,
  // so falling back asleep means that wake failed.
  useEffect(() => {
    if (readiness === "asleep" || readiness === "failed")
      gate.fail(new Error(`${agentName} did not wake up`))
  }, [agentName, gate, readiness])
  useEffect(() => () => gate.fail(new Error("Chat closed before sending")), [gate])
}

type Selection = {
  selectedModel?: ProviderModelItem
  selectedReasoningVariant?: string
  sendWaiting: boolean
  wakeOnIntent: () => void
  pushRecent: (model: Pick<ProviderModelItem, "modelID" | "providerID">) => void
}
type SubmissionState = {
  live: boolean
  loading: boolean
  modeMissing: boolean
  mode: string
  blocked: boolean
  unavailable: boolean
}
type SubmissionActions = {
  sendMessage: (input: SendMessageInput) => Promise<void>
  followSubmission: () => void
  clearRecoveredInput?: () => Promise<void>
}
export function createSubmitHandler(
  {
    workspaceId,
    agentName,
    sessionId,
    coding,
    userID,
    draftId,
  }: ChatIdentity & { draftId?: string },
  { selectedModel, selectedReasoningVariant, sendWaiting, wakeOnIntent, pushRecent }: Selection,
  { live, loading, modeMissing, mode, blocked, unavailable }: SubmissionState,
  { sendMessage, followSubmission, clearRecoveredInput }: SubmissionActions
) {
  return async (message: PromptInputMessage, delivery: ChatInput["delivery"] = "steer") => {
    if (unavailable || sendWaiting || (live && !selectedModel) || (blocked && delivery === "steer"))
      throw new Error("Chat is not ready to send")
    if (loading || modeMissing) {
      const error = new Error(
        loading ? "Chat is still loading" : "The selected chat mode is unavailable"
      )
      toast.error(error.message)
      throw error
    }
    if (message.text.trim().length === 0 && message.files.length === 0) {
      toast.error("Message cannot be empty")
      return
    }
    // Files go to the Agent itself, so they wait for it. The draft comes back.
    if (!live && message.files.length > 0) {
      wakeOnIntent()
      toast(`Files can be sent once ${agentName} is awake`)
      throw new Error("Agent is not ready for files")
    }
    if (!live) wakeOnIntent()

    if (delivery === "steer") followSubmission()
    let draft: SendMessageInput["draft"]
    if (userID && sessionId && !coding) {
      draft = {
        scope: `${userID}:${workspaceId}:${agentName}:${sessionId}`,
        id: sessionId,
        submission: message,
      }
    }
    if (userID && !sessionId && draftId) {
      draft = { scope: `${userID}:${workspaceId}`, id: draftId, submission: message }
    }
    const localDraft = draft && sessionDrafts.get(draft.scope, draft.id)
    await sendMessage({
      ...message,
      draft,
      delivery,
      agent: coding ? mode : undefined,
      model: selectedModel,
      sessionID:
        sessionId ?? (localDraft?.agentName === agentName ? localDraft.sessionID : undefined),
      variant: selectedReasoningVariant,
    })

    if (clearRecoveredInput) await clearRecoveredInput()
    if (selectedModel)
      pushRecent({
        modelID: selectedModel.modelID,
        providerID: selectedModel.providerID,
      })
  }
}
