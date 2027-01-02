import { useLayoutEffect } from "react"
import { createPortal } from "react-dom"
import { useBrowserSession } from "./browser-session"
import { createAgentOpencodeClient } from "@/lib/opencode/client"
import type {
  FormInfo,
  PermissionReply,
  PermissionRequest,
  SessionFormReplyInput,
} from "@opencode/client"
import { useMutation } from "@tanstack/react-query"
import { toast } from "sonner"
import { useChatContext } from "./chat-context"
import { PermissionDock, QuestionDock } from "./docks"

export function ApprovalRequests({
  permissionRequest,
  formRequest,
}: {
  permissionRequest?: PermissionRequest
  formRequest?: FormInfo
}) {
  const { approvalSlot } = useBrowserSession()
  const target = permissionRequest?.action === "browser.submit" ? approvalSlot : null
  useLayoutEffect(() => {
    target?.scrollIntoView({ block: "nearest" })
  }, [target, permissionRequest?.id])
  const { agentName, workspaceId, userID } = useChatContext()
  const { isPending: isQuestionPending, mutateAsync: answerQuestion } = useMutation({
    mutationFn: async (answer: SessionFormReplyInput["answer"]) => {
      if (!formRequest) throw new Error("No question request is active")
      const client = await createAgentOpencodeClient(agentName, workspaceId)
      await client.session.form.reply({
        sessionID: formRequest.sessionID,
        formID: formRequest.id,
        answer,
      })
    },
    onError: () => {
      toast.error("Couldn't submit answers", { description: "Try again in a moment." })
    },
  })

  const { isPending: isQuestionRejectPending, mutateAsync: rejectQuestion } = useMutation({
    mutationFn: async () => {
      if (!formRequest) throw new Error("No question request is active")
      const client = await createAgentOpencodeClient(agentName, workspaceId)
      await client.session.form.cancel({ sessionID: formRequest.sessionID, formID: formRequest.id })
    },
    onError: () => {
      toast.error("Couldn't dismiss question", { description: "Try again in a moment." })
    },
  })

  const {
    isPending: isPermissionPending,
    variables: decision,
    isError: permissionFailed,
    mutate: replyPermission,
  } = useMutation({
    mutationFn: async (decision: PermissionReply) => {
      if (!permissionRequest) throw new Error("No permission request is active")
      const client = await createAgentOpencodeClient(agentName, workspaceId)
      await client.permission.reply({
        sessionID: permissionRequest.sessionID,
        requestID: permissionRequest.id,
        decision,
      })
    },
  })

  if (!permissionRequest && !formRequest) return null

  const permission = permissionRequest && (
    <PermissionDock
      failed={permissionFailed}
      onDecide={replyPermission}
      pending={isPermissionPending ? decision : undefined}
      request={permissionRequest}
    />
  )
  return (
    <div data-chat-request="" className="flex min-h-0 flex-col overflow-y-auto overscroll-contain">
      {target ? createPortal(permission, target) : permission}
      {formRequest && userID ? (
        <QuestionDock
          key={`${userID}:${formRequest.id}`}
          agentName={agentName}
          workspaceId={workspaceId}
          userID={userID}
          onReject={rejectQuestion}
          onSubmit={answerQuestion}
          pending={isQuestionPending || isQuestionRejectPending}
          request={formRequest}
        />
      ) : null}
    </div>
  )
}
