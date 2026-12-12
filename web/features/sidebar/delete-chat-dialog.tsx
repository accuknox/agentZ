import { LoadingButton } from "@/components/interior/loading-button"
import { CalendarClock, Trash2, CircleAlert } from "lucide-react"
import { useQueryClient } from "@tanstack/react-query"
import { useActionState } from "react"

import { deleteChatSession } from "@/features/chat/session-deletion"
import { deleteAgentSessionAction } from "@/features/chat/actions"
import type { FormState } from "@/data/types"
import { Button } from "@/components/ui/button"
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import { AlertDescription, Alert } from "@/components/ui/alert"
import { type ChatSession } from "@/lib/gateway/client"

export default function DeleteChatDialog({
  session,
  workspaceId,
  onOpenChange,
  onDeleted,
}: {
  session: ChatSession
  workspaceId: string
  onOpenChange: (open: boolean) => void
  onDeleted: () => Promise<void>
}) {
  const queryClient = useQueryClient()
  const [pendingState, action, isPending] = useActionState<FormState, FormData>(
    async (state, formData) => {
      if (session.state.locked)
        return { error: { code: "thread_locked", message: "Unlock this chat before deleting it" } }
      const result = await deleteChatSession(
        queryClient,
        workspaceId,
        session.agent_name,
        session.session_id,
        () => deleteAgentSessionAction(session.agent_name, workspaceId, state, formData)
      )
      if (!result.success) return result

      await onDeleted()
      return result
    },
    { success: false }
  )

  return (
    <Dialog open onOpenChange={onOpenChange}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Delete chat?</DialogTitle>
          <DialogDescription>
            Deleting <span className="font-medium">{session.title}</span> cannot be undone. Linked
            workflow runs will also be deleted.
          </DialogDescription>
        </DialogHeader>
        {session.has_workflow_schedule_subscription ? (
          <Alert variant="warning">
            <CalendarClock aria-hidden="true" />
            <AlertDescription>
              Deleting this chat will also delete its linked workflow schedules, stopping future
              runs and notifications.
            </AlertDescription>
          </Alert>
        ) : null}
        {pendingState.error ? (
          <Alert variant="destructive">
            <CircleAlert aria-hidden="true" />
            <AlertDescription>{pendingState.error.message}</AlertDescription>
          </Alert>
        ) : null}
        <DialogFooter>
          <DialogClose asChild>
            <Button disabled={isPending} variant="outline">
              Cancel
            </Button>
          </DialogClose>
          <form action={action}>
            <input name="sessionID" type="hidden" value={session.session_id} />
            <LoadingButton
              pending={isPending}
              disabled={session.state.locked}
              pendingLabel="Deleting..."
              type="submit"
              variant="destructive"
            >
              <Trash2 />
              Delete
            </LoadingButton>
          </form>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
