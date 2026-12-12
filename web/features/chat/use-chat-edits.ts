import type { PromptInputController } from "@/components/ai-elements/prompt-input"
import { type PromptInputMessage } from "@/components/ai-elements/prompt-input"
import { userMessageContent } from "@/features/transcript/timeline"
import type { ChatInputs } from "@/lib/gateway/client"
import { type ChatInput } from "@/lib/gateway/client"
import { createAgentOpencodeClient } from "@/lib/opencode/client"
import { opencodeErrorMessage } from "@/lib/opencode/errors"
import { useMutation, useQueryClient, type QueryKey } from "@tanstack/react-query"
import type { RefObject } from "react"
import { useCallback, useEffect, useRef, useState } from "react"
import { toast } from "sonner"
import { uploadChatAttachments } from "./attachments"
import type { ChatIdentity, ChatScope } from "./chat-context"
import { sessionDrafts, useSessionDraft, type SessionDraft } from "./drafts"
import type { ChatHistory } from "./use-chat-session"
import { updateSessionInfo } from "./use-opencode-chat"
import type { UpdateInput } from "./use-opencode-send"

export type ComposerRef = RefObject<PromptInputController | null>
export function useTurnRevert(
  { agentName, sessionId, workspaceId }: ChatScope,
  { session, messages }: Pick<ChatHistory, "session" | "messages">,
  composerRef: ComposerRef,
  isStopping: boolean
) {
  const queryClient = useQueryClient()
  // Publish the response immediately. The matching stream event may arrive later.
  const applyRevert = useCallback(
    async (messageID?: string) => {
      if (!sessionId || isStopping || !session) return
      const client = await createAgentOpencodeClient(agentName, workspaceId)
      const revert = await (
        messageID
          ? client.session.revert.stage({ sessionID: sessionId, messageID })
          : client.session.revert.clear({ sessionID: sessionId }).then(() => undefined)
      ).catch((error) => {
        throw new Error(opencodeErrorMessage(error, "Failed to update session"))
      })
      await updateSessionInfo(queryClient, agentName, workspaceId, {
        ...session,
        revert,
        time: { ...session.time, updated: Date.now() },
      })
    },
    [agentName, isStopping, queryClient, session, sessionId, workspaceId]
  )

  // A resendable composer draft (non-synthetic text + file attachments) for a
  // stored user turn.
  const composerMessageFor = useCallback(
    (messageID: string): PromptInputMessage => {
      const message = messages.find((item) => item.id === messageID)
      if (message?.type !== "user") return { files: [], text: "" }
      const { attachments, text } = userMessageContent(message)
      return {
        files: attachments.map((file) => ({ ...file, type: "file", source: "workspace" })),
        text,
      }
    },
    [messages]
  )

  const { isPending: isReverting, mutate: revertMessage } = useMutation({
    mutationFn: applyRevert,
    onError: () => {
      toast.error("Couldn't revert message", { description: "Try again in a moment." })
    },
  })

  // Reverting stages the rolled-back turn's prompt in the composer to edit/resend.
  const handleRevert = useCallback(
    (messageID: string) => {
      revertMessage(messageID, {
        onSuccess: () => composerRef.current?.setMessage(composerMessageFor(messageID)),
      })
    },
    [composerMessageFor, composerRef, revertMessage]
  )

  // Restoring advances the revert boundary one user turn (or clears it on the
  // newest), keeping the composer staged to the oldest still-reverted turn.
  const restoreMutation = useMutation({
    mutationFn: (messageID: string) => {
      const next = messages
        .slice(messages.findIndex((message) => message.id === messageID) + 1)
        .find((message) => message.type === "user")
      composerRef.current?.setMessage(next ? composerMessageFor(next.id) : { files: [], text: "" })
      return applyRevert(next?.id)
    },
    onError: () => {
      toast.error("Couldn't restore message", { description: "Try again in a moment." })
    },
  })
  const restoringId = restoreMutation.isPending ? restoreMutation.variables : undefined
  // Sending must wait for a revert or restore to apply. Otherwise the prompt can
  // race ahead and run against the not-yet-reverted session. It would then be
  // appended instead of replacing the selected turn.
  const revertPending = isReverting || restoreMutation.isPending

  const recoverRejection = useCallback(
    (messageID: string) => {
      const message = composerMessageFor(messageID)
      revertMessage(messageID, {
        onSuccess: () => {
          // Preserve anything typed while the rejection and revert were in flight.
          const draft = composerRef.current?.getMessage()
          if (!draft?.text && !draft?.files.length) composerRef.current?.setMessage(message)
        },
      })
    },
    [composerMessageFor, composerRef, revertMessage]
  )
  return {
    handleRevert,
    recoverRejection,
    restore: restoreMutation.mutate,
    restoringId,
    revertPending,
  }
}

export function useQueueEdits(
  { agentName, sessionId, workspaceId, userID }: ChatIdentity,
  {
    composerRef,
    draftKey,
    restoreModel,
  }: { composerRef: ComposerRef; draftKey: QueryKey; restoreModel: (item: ChatInput) => void },
  {
    queue,
    queueLoaded,
    abortMessage,
    updateInput,
    blocked,
  }: {
    queue: ChatInput[]
    queueLoaded: boolean
    abortMessage: () => Promise<ChatInputs>
    updateInput: UpdateInput
    blocked: boolean
  }
) {
  const queryClient = useQueryClient()
  const [restoredInput, setRestoredInput] = useState<ChatInput>()
  const restoreInput = (item: ChatInput) => {
    const current = composerRef.current?.getMessage()
    if (current?.text || current?.files.length) {
      toast.error("Send or clear your current draft before restoring this message")
      return
    }
    restoreModel(item)
    composerRef.current?.setMessage({
      text: item.content.text,
      files: item.content.attachments.map((file) => ({
        ...file,
        type: "file",
        source: "workspace",
      })),
    })
    setRestoredInput(item)
  }
  const handleStop = async () => {
    const result = await abortMessage()
    const recovered = result.items.find(
      (item) => item.state === "recovered" && item.author.id === userID
    )
    if (
      recovered &&
      !composerRef.current?.getMessage().text &&
      !composerRef.current?.getMessage().files.length
    )
      restoreInput(recovered)
  }
  const [storedQueueEdit, setQueueEdit] = useState<SessionDraft>()
  const queueEditScope = `${userID}:${workspaceId}`
  const editMetadata = useSessionDraft(queueEditScope, storedQueueEdit?.id ?? null)
  const queueEdit = editMetadata ? storedQueueEdit : undefined
  const editBusy = useRef(false)
  const [editSaving, setEditSaving] = useState(false)
  useEffect(() => {
    if (!sessionId || !userID) return
    let mounted = true
    void sessionDrafts
      .load(queueEditScope)
      .then((drafts) => {
        if (!mounted) return
        const edit = drafts.find(
          (draft) => draft.agentName === agentName && draft.queueEdit?.sessionID === sessionId
        )
        if (!edit) return
        // Preserve new typing if disk hydration finishes after the first input.
        const current = composerRef.current?.getMessage()
        const normal = queryClient.getQueryData<PromptInputMessage>(draftKey)
        if (!normal?.text && !normal?.files.length)
          queryClient.setQueryData(
            draftKey,
            current?.text || current?.files.length ? current : edit.queueEdit?.draft
          )
        setQueueEdit(edit)
      })
      .catch(() => toast.error("Could not recover queued-message edits"))
    return () => {
      mounted = false
    }
    // Route-scoped hydration runs once. Typing never subscribes the chat.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [agentName, queueEditScope, sessionId])
  const beginQueueEdit = async (item: ChatInput) => {
    if (!sessionId || queueEdit || editBusy.current || blocked) return
    editBusy.current = true
    try {
      const draft = await sessionDrafts.start(queueEditScope, "", agentName, crypto.randomUUID())
      const normal = composerRef.current?.getMessage() ?? { text: "", files: [] }
      sessionDrafts.update(queueEditScope, draft.id, {
        queueEdit: { item, sessionID: sessionId, draft: normal },
        message: {
          text: item.content.text,
          files: item.content.attachments.map((file) => ({
            ...file,
            type: "file",
            source: "workspace",
          })),
        },
      })
      const stored = sessionDrafts.get(queueEditScope, draft.id)
      setQueueEdit(stored)
    } finally {
      editBusy.current = false
    }
  }
  const closeQueueEdit = () => {
    if (!queueEdit || editBusy.current) return
    sessionDrafts.remove(queueEdit.scope, queueEdit.id)
    const editKey = ["queueEdit", queueEdit.scope, queueEdit.id]
    queryClient.removeQueries({
      queryKey: editKey,
      exact: true,
    })
    setQueueEdit(undefined)
  }
  const editStale =
    queueEdit &&
    queueLoaded &&
    !queue.some(
      (item) =>
        item.id === queueEdit.queueEdit?.item.id &&
        item.revision === queueEdit.queueEdit.item.revision &&
        item.state !== "sending" &&
        !item.message_id
    )
  const saveQueueEdit = async (message: PromptInputMessage) => {
    const original = queueEdit?.queueEdit?.item
    if (!original || !sessionId || editBusy.current) throw new Error("Edit is unavailable")
    editBusy.current = true
    setEditSaving(true)
    try {
      const attachments = await uploadChatAttachments(
        agentName,
        workspaceId,
        sessionId,
        message.files
      )
      await updateInput({
        item: original,
        action: "edit",
        content: { ...original.content, text: message.text, attachments },
      })
      editBusy.current = false
      closeQueueEdit()
    } catch (error) {
      toast.error(error instanceof Error ? error.message : "Could not save queued message")
      throw error
    } finally {
      editBusy.current = false
      setEditSaving(false)
    }
  }

  const clearRecoveredInput = restoredInput
    ? async () => {
        setRestoredInput(undefined)
        try {
          await updateInput({ item: restoredInput, action: "remove" })
        } catch {
          toast.error("Message sent. The recovered copy could not be removed.")
        }
      }
    : undefined
  return {
    restoreInput,
    handleStop,
    beginQueueEdit,
    clearRecoveredInput,
    edit: { queueEdit, editSaving, closeQueueEdit, editStale, saveQueueEdit },
  }
}
