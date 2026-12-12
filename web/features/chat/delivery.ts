import { type PromptInputMessage } from "@/components/ai-elements/prompt-input"
import type { ProviderModelItem } from "@/data/types"
import { type ChatInput } from "@/lib/gateway/client"
import { toast } from "sonner"
import type { ChatIdentity } from "./chat-context"
import { sessionDrafts } from "./drafts"
import type { SendMessageInput } from "./use-opencode-send"

type Delivery = ChatInput["delivery"]
export function followUpDelivery(running: boolean, canSteer: boolean, preference: Delivery) {
  if (!canSteer) return { defaultDelivery: "queue", alternateDelivery: "queue" } as const
  if (!running) return { defaultDelivery: "steer", alternateDelivery: "steer" } as const
  return {
    defaultDelivery: preference,
    alternateDelivery: preference === "steer" ? "queue" : "steer",
  } as const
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
    if (unavailable || sendWaiting || !selectedModel || (blocked && delivery === "steer"))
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
    // Files go to the Agent itself, so they wait for it; the draft comes back.
    if (!live && message.files.length > 0) {
      wakeOnIntent()
      toast(`Files can be sent once ${agentName} is awake`)
      throw new Error("Agent is not ready for files")
    }

    if (delivery === "steer") followSubmission()
    const localDraft =
      !sessionId && draftId && userID
        ? sessionDrafts.get(`${userID}:${workspaceId}`, draftId)
        : undefined
    await sendMessage({
      draft: localDraft,
      requestID: message.requestID,
      delivery,
      agent: coding ? mode : undefined,
      files: message.files,
      model: selectedModel,
      sessionID:
        sessionId ?? (localDraft?.agentName === agentName ? localDraft.sessionID : undefined),
      text: message.text,
      variant: selectedReasoningVariant,
    })

    if (clearRecoveredInput) await clearRecoveredInput()
    pushRecent({
      modelID: selectedModel.modelID,
      providerID: selectedModel.providerID,
    })
  }
}
