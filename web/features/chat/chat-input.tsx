import {
  Attachment,
  AttachmentPreview,
  AttachmentRemove,
  Attachments,
} from "@/components/ai-elements/attachments"
import {
  type PromptInputMessage,
  PromptInput,
  PromptInputButton,
  usePromptInputAttachments,
} from "@/components/ai-elements/prompt-input"
import { InputGroupAddon } from "@/components/ui/input-group"
import { useFileWorkspace } from "./file-workspace-store"
import {
  queryOptions,
  skipToken,
  useQuery,
  useQueryClient,
  type QueryKey,
} from "@tanstack/react-query"
import { PaperclipIcon } from "lucide-react"
import {
  type ComponentProps,
  useEffect,
  useEffectEvent,
  useLayoutEffect,
  useRef,
  useState,
} from "react"
import { toast } from "sonner"
import { sessionDrafts, useSessionDraft, type SessionDraft } from "./drafts"
import dynamic from "next/dynamic"
import type { SelectedPromptAttachment } from "./prompt-attachment-dialog"

export type ChatDraft = PromptInputMessage & { restore?: true }

export function ChatPromptInput({
  draftKey,
  initialMessage,
  controllerRef,
  savedDraft,
  ...props
}: Omit<ComponentProps<typeof PromptInput>, "onSubmitError"> & {
  draftKey: QueryKey
  savedDraft?: Pick<SessionDraft, "id" | "scope" | "agentName" | "sessionID">
}) {
  const queryClient = useQueryClient()
  const draftID = savedDraft?.id
  const draftScope = savedDraft?.scope
  const draftAgent = savedDraft?.agentName
  const storedDraft = useSessionDraft(draftScope ?? "", draftID ?? null)
  const hydrated = useRef(false)
  const edited = useRef(false)
  const restoreDraft = useEffectEvent((stored: SessionDraft) => {
    const current = controllerRef?.current?.getMessage()
    if (edited.current && current) {
      sessionDrafts.update(stored.scope, stored.id, { message: current })
      return
    }
    controllerRef?.current?.setMessage(stored.message)
    queryClient.setQueryData(draftKey, stored.message)
  })
  useEffect(() => {
    hydrated.current = false
    if (!draftID || !draftScope || !draftAgent) return
    let mounted = true
    let deactivate: (() => void) | undefined
    void sessionDrafts.start(draftScope, "", draftAgent, draftID).then((draft) => {
      if (!mounted) return
      if (draft.id !== draftID) {
        const url = new URL(window.location.href)
        if (url.searchParams.get("draft") !== draftID) return
        url.searchParams.set("draft", draft.id)
        window.history.replaceState(null, "", `${url.pathname}${url.search}`)
        return
      }
      deactivate = sessionDrafts.activate(draftScope, draftID)
      hydrated.current = true
      if (draft.agentName !== draftAgent)
        sessionDrafts.update(draftScope, draftID, { agentName: draftAgent, sessionID: undefined })
      restoreDraft(draft)
    })
    return () => {
      mounted = false
      hydrated.current = false
      deactivate?.()
    }
  }, [draftID, draftScope, draftAgent])
  useEffect(() => {
    if (!hydrated.current || storedDraft || !draftID) return
    const url = new URL(window.location.href)
    // A remote discard must also retire its mounted composer. Promotion has
    // already moved to the native session URL and must keep its live tree.
    if (url.searchParams.get("draft") !== draftID) return
    queryClient.removeQueries({ queryKey: draftKey, exact: true })
    url.searchParams.set("draft", crypto.randomUUID())
    window.history.replaceState(null, "", `${url.pathname}${url.search}`)
  }, [draftID, draftKey, queryClient, storedDraft])
  const recovery = useQuery(
    queryOptions({
      queryKey: draftKey,
      queryFn: skipToken,
      initialData: initialMessage ?? { text: "", files: [] },
      // Keystrokes persist without rendering the chat. Only failed submissions
      // notify this composer, including one mounted after the request started.
      select: (draft: ChatDraft) => (draft.restore ? draft : undefined),
    })
  )
  useLayoutEffect(() => {
    if (recovery.data) controllerRef?.current?.setMessage(recovery.data)
  }, [controllerRef, recovery.data])
  return (
    <PromptInput
      {...props}
      controllerRef={controllerRef}
      onInput={(event) => {
        edited.current = true
        props.onInput?.(event)
      }}
      initialMessage={queryClient.getQueryData<ChatDraft>(draftKey)}
      onMessageChange={(message) => {
        queryClient.setQueryData(draftKey, message)
        if (savedDraft && hydrated.current)
          sessionDrafts.update(savedDraft.scope, savedDraft.id, { message })
      }}
      onSubmit={async (message, event, delivery) => {
        if (!savedDraft || savedDraft.sessionID) return props.onSubmit(message, event, delivery)
        // Hold the native browser lock through acknowledgement. Another tab
        // must not create a second native session for the same local draft.
        return navigator.locks.request(
          `agentz-draft:${JSON.stringify([savedDraft.scope, savedDraft.id])}`,
          { ifAvailable: true },
          async (lock) => {
            if (!lock) {
              const error = new Error("This draft is being sent in another tab")
              toast.error(error.message)
              throw error
            }
            if (props.clearOnSubmit !== false)
              sessionDrafts.update(savedDraft.scope, savedDraft.id, { submission: message })
            await props.onSubmit(message, event, delivery)
            sessionDrafts.update(savedDraft.scope, savedDraft.id, { submission: undefined })
          }
        )
      }}
      onSubmitError={(message) => {
        if (savedDraft && !sessionDrafts.get(savedDraft.scope, savedDraft.id)) return
        queryClient.setQueryData<ChatDraft>(draftKey, (current) => {
          // Logout and deletion remove the draft. A late failure must not
          // recreate private state after either boundary.
          if (!current) return
          const untouched = !current.text && !current.files.length
          const restored: ChatDraft = {
            requestID: untouched ? message.requestID : current.requestID,
            text: [message.text, current.text].filter(Boolean).join("\n\n"),
            files: [...message.files, ...current.files],
            restore: true,
          }
          if (savedDraft)
            sessionDrafts.update(savedDraft.scope, savedDraft.id, {
              message: restored,
              submission: undefined,
            })
          return restored
        })
      }}
    />
  )
}

const PromptAttachmentDialog = dynamic(() => import("./prompt-attachment-dialog"), {
  loading: () => null,
})
export function PromptInputAttachmentsDisplay({ agentName }: { agentName: string }) {
  const attachments = usePromptInputAttachments()
  const { previewFile } = useFileWorkspace()
  const [selected, setSelected] = useState<SelectedPromptAttachment | null>(null)

  if (attachments.files.length === 0) {
    return null
  }

  return (
    <InputGroupAddon
      align="block-start"
      className="order-first flex-wrap px-3 pt-2 pb-1.5 empty:hidden"
    >
      <Attachments className="w-full flex-wrap gap-[6px]" variant="composer">
        {attachments.files.map((attachment) => (
          <Attachment
            data={attachment}
            key={attachment.id}
            onOpen={() => {
              if (attachment.source === "workspace") {
                previewFile(agentName, {
                  name: attachment.filename,
                  path: attachment.path,
                })
                return
              }
              setSelected(attachment)
            }}
            onRemove={() => attachments.remove(attachment.id)}
          >
            <AttachmentPreview />
            <AttachmentRemove label={`Remove ${attachment.filename}`} />
          </Attachment>
        ))}
      </Attachments>
      {selected && (
        <PromptAttachmentDialog
          attachment={selected}
          onOpenChange={(open) => {
            if (!open) setSelected(null)
          }}
        />
      )}
    </InputGroupAddon>
  )
}

export function PromptInputAttachmentButton({ disabled }: { disabled?: boolean }) {
  const attachments = usePromptInputAttachments()

  return (
    <PromptInputButton
      aria-label="Attach files"
      className="size-8"
      disabled={disabled}
      onClick={attachments.openFileDialog}
      tooltip="Add photos & files"
    >
      <PaperclipIcon aria-hidden="true" />
    </PromptInputButton>
  )
}
