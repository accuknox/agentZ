import { createAgentOpencodeClient } from "@/lib/opencode/client"
import { opencodeErrorMessage } from "@/lib/opencode/errors"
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
  const { agentName, workspaceId, userID } = useChatContext()
  const { isPending: isQuestionPending, mutateAsync: answerQuestion } = useMutation({
    mutationFn: async (answer: SessionFormReplyInput["answer"]) => {
      if (!formRequest) throw new Error("No question request is active")
      const client = await createAgentOpencodeClient(agentName, workspaceId)
      await client.session.form
        .reply({ sessionID: formRequest.sessionID, formID: formRequest.id, answer })
        .catch((error) => {
          throw new Error(opencodeErrorMessage(error, "Failed to answer question"))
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
      await client.session.form
        .cancel({ sessionID: formRequest.sessionID, formID: formRequest.id })
        .catch((error) => {
          throw new Error(opencodeErrorMessage(error, "Failed to reject question"))
        })
    },
    onError: () => {
      toast.error("Couldn't dismiss question", { description: "Try again in a moment." })
    },
  })

  const { isPending: isPermissionPending, mutateAsync: replyPermission } = useMutation({
    mutationFn: async (decision: PermissionReply) => {
      if (!permissionRequest) throw new Error("No permission request is active")
      const client = await createAgentOpencodeClient(agentName, workspaceId)
      await client.permission
        .reply({
          sessionID: permissionRequest.sessionID,
          requestID: permissionRequest.id,
          decision,
        })
        .catch((error) => {
          throw new Error(opencodeErrorMessage(error, "Failed to respond to permission"))
        })
    },
    onError: () => {
      toast.error("Couldn't reply to permission", { description: "Try again in a moment." })
    },
  })

  if (!permissionRequest && !formRequest) return null

  return (
    <div className="flex min-h-0 flex-col">
      {permissionRequest ? (
        <PermissionDock
          onDecide={(reply) => {
            void replyPermission(reply)
          }}
          pending={isPermissionPending}
          request={permissionRequest}
        />
      ) : null}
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
