"use client"

import { useEffect, useState, useTransition } from "react"
import { CircleAlert, Clock, EyeOff, KeyRound, Unplug } from "lucide-react"
import { CopyButton } from "@/components/interior/copy-button"
import { LoadingButton } from "@/components/interior/loading-button"
import { ConfirmDeleteDialog } from "@/components/confirm-delete-dialog"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { RelativeDateTime } from "@/components/ui/table"
import {
  disconnectClusterAction,
  inviteClusterAction,
  type InviteClusterState,
} from "@/features/clusters/actions"
import type { Cluster, ClusterEnrollmentRejection } from "@/lib/gateway/client"
import { SetupPanel, WorkerStatus, workerGuide } from "./cluster-setup"

const rejections: Record<ClusterEnrollmentRejection, string> = {
  cluster_in_use: "This cluster is already registered. Use that registration instead.",
  wrong_cluster: "This worker is on a different cluster. Rejoin from the original one.",
}

type Invite = InviteClusterState & { replacedId?: string }

/**
 * The action's result arrives before the refreshed cluster does. Until then, the cluster still
 * shows the enrollment that the invitation replaced. Any other enrollment is a newer one.
 */
export function invitationStatus(invite: Invite, currentId: string | undefined) {
  if (!invite.invitation) return "none"
  if (invite.enrollmentId === currentId) return "current"
  return invite.replacedId === currentId ? "confirming" : "replaced"
}

/** Invites, disconnects and rejoins one cluster. The invitation stays in this page's memory only. */
export function ClusterEnrollment({
  canRegister,
  cluster,
  orgSlug,
}: {
  canRegister: boolean
  cluster: Cluster
  orgSlug: string
}) {
  const [invite, setInvite] = useState<Invite>({})
  const [pending, startTransition] = useTransition()
  const { enrollment, joined } = cluster
  const canInvite = joined || canRegister
  const state = enrollment?.state
  const waiting = state === "pending"
  const invitation = invitationStatus(invite, enrollment?.id)
  const confirming = invitation === "confirming"
  const shown = waiting && invitation === "current" ? invite.invitation : undefined
  // Next.js keeps a page's state after navigation, and the invitation must not outlive the visit.
  useEffect(() => () => setInvite({}), [])

  const createInvitation = () => {
    setInvite({})
    startTransition(async () => {
      const result = await inviteClusterAction(orgSlug, cluster.id).catch(
        (): InviteClusterState => ({
          error: "The response didn't arrive. Create a new invitation. It replaces any unused one.",
        })
      )
      setInvite({ ...result, replacedId: enrollment?.id })
    })
  }

  let label = "Create invitation"
  if (joined) label = "Rejoin"
  if (waiting) label = "Replace invitation"
  const invitationButton = canInvite ? (
    <LoadingButton
      onClick={createInvitation}
      pending={pending || confirming}
      pendingLabel="Creating..."
      type="button"
      variant={waiting ? "outline" : "default"}
    >
      <KeyRound data-icon="inline-start" />
      {label}
    </LoadingButton>
  ) : null

  let notice: string | undefined
  if (!canInvite) notice = "Registration is off."
  if (state === "expired") notice = "The invitation expired. Create a new one."
  if (state === "disconnected" && !joined) notice = "Invitation canceled."
  if (state === "rejected" && enrollment?.rejection) notice = rejections[enrollment.rejection]

  let description = "Create a single-use token for the worker on your cluster."
  if (joined) description = "Create a new token, then rejoin from the same cluster as before."
  if (waiting) description = "Install the worker on your cluster with this token."
  if (waiting && !shown)
    description = "The token is no longer shown. Replace the invitation if you don't have it."

  if (state === "active") return null
  return (
    <SetupPanel
      description={description}
      actions={
        <>
          {invitationButton}
          {waiting ? <DisconnectCluster cluster={cluster} orgSlug={orgSlug} /> : null}
        </>
      }
      guide={workerGuide}
      id="cluster-invite"
      status={
        <WorkerStatus
          label={waiting ? "Waiting for the worker" : "No worker connected"}
          state={waiting ? "waiting" : "offline"}
        />
      }
      title={joined ? "Rejoin the cluster" : "Invite the cluster"}
    >
      {notice ? (
        <Alert variant={state === "rejected" ? "destructive" : "info"}>
          <CircleAlert aria-hidden="true" />
          <AlertDescription>{notice}</AlertDescription>
        </Alert>
      ) : null}
      {invite.error ? (
        <Alert variant="destructive">
          <CircleAlert aria-hidden="true" />
          <AlertDescription>{invite.error}</AlertDescription>
        </Alert>
      ) : null}
      {waiting && invitation === "replaced" ? (
        <Alert variant="warning">
          <CircleAlert aria-hidden="true" />
          <AlertDescription>Invitation replaced. Only the latest one works.</AlertDescription>
        </Alert>
      ) : null}
      {waiting && enrollment ? (
        <div className="space-y-2">
          {shown ? (
            <div className="flex min-w-0 items-center gap-2.5 rounded-lg border bg-muted/40 py-1.5 pr-1.5 pl-3">
              <KeyRound aria-hidden className="size-4 shrink-0 text-muted-foreground" />
              <code className="min-w-0 flex-1 truncate font-mono text-[13px] leading-5">
                {shown}
              </code>
              <CopyButton content={shown} label="Copy invitation token" />
            </div>
          ) : null}
          <p className="flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-muted-foreground">
            <span className="inline-flex items-center gap-1.5">
              <Clock aria-hidden className="size-3.5" />
              Expires <RelativeDateTime value={enrollment.expires_at} />
            </span>
            {shown ? (
              <span className="inline-flex items-center gap-1.5">
                <EyeOff aria-hidden className="size-3.5" />
                You&apos;ll only see it once
              </span>
            ) : null}
          </p>
        </div>
      ) : null}
    </SetupPanel>
  )
}

export function DisconnectCluster({ cluster, orgSlug }: { cluster: Cluster; orgSlug: string }) {
  const [disconnecting, setDisconnecting] = useState(false)
  const waiting = cluster.enrollment?.state === "pending"
  return (
    <>
      <Button onClick={() => setDisconnecting(true)} type="button" variant="destructive">
        <Unplug data-icon="inline-start" />
        {waiting ? "Cancel invitation" : "Disconnect"}
      </Button>
      <DisconnectClusterDialog
        cluster={cluster}
        onOpenChange={setDisconnecting}
        open={disconnecting}
        orgSlug={orgSlug}
      />
    </>
  )
}

export function DisconnectClusterDialog({
  cluster,
  orgSlug,
  open,
  onOpenChange,
}: {
  cluster: Cluster
  orgSlug: string
  open: boolean
  onOpenChange: (open: boolean) => void
}) {
  const waiting = cluster.enrollment?.state === "pending"
  return (
    <ConfirmDeleteDialog
      action={() => disconnectClusterAction(orgSlug, cluster.id)}
      confirm={waiting ? "Cancel invitation" : "Disconnect"}
      description={
        waiting
          ? "The invitation token stops working."
          : "You lose access right away, but running work keeps going and nothing is deleted. You can rejoin from the same cluster later."
      }
      onOpenChange={onOpenChange}
      open={open}
      success={waiting ? "Invitation canceled" : "Cluster disconnected"}
      title={waiting ? "Cancel this invitation?" : `Disconnect ${cluster.name}?`}
    />
  )
}
