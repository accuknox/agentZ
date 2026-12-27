"use client"

import { useEffect, useState, useTransition } from "react"
import { CircleAlert, KeyRound, Unplug } from "lucide-react"
import { SetupCommand } from "@/components/interior/setup-command"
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
import { ClusterRequirements } from "./cluster-requirements"

const rejections: Record<ClusterEnrollmentRejection, string> = {
  cluster_in_use: "This cluster is already registered. Use its existing registration.",
  wrong_cluster: "The worker is on a different cluster. Rejoin from the original cluster.",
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
  // Next.js keeps a page's state after navigation, and the invitation must not outlive the visit.
  useEffect(() => () => setInvite({}), [])

  const createInvitation = () => {
    setInvite({})
    startTransition(async () => {
      const result = await inviteClusterAction(orgSlug, cluster.id).catch(
        (): InviteClusterState => ({
          error: "The response was lost. Create a new invitation. It replaces any unused one.",
        })
      )
      setInvite({ ...result, replacedId: enrollment?.id })
    })
  }

  let label = "Create invitation"
  if (joined) label = "Rejoin"
  if (waiting) label = "Replace invitation"

  if (state === "active") return null
  return (
    <section
      aria-labelledby="cluster-access"
      className="flex flex-col gap-4 border-t px-4 py-5 md:px-6"
    >
      <div className="space-y-1">
        <div className="flex flex-wrap items-center gap-x-4 gap-y-1">
          <h2 className="text-lg font-medium" id="cluster-access">
            Invitation
          </h2>
          {canInvite && !joined ? <ClusterRequirements /> : null}
        </div>
        <div className="text-sm text-muted-foreground">
          {!canInvite ? <p>Registration is off.</p> : null}
          {waiting && enrollment ? (
            <p>
              Expires <RelativeDateTime value={enrollment.expires_at} />
              {canInvite && invitation === "none"
                ? ". Replace it if you no longer have a copy."
                : null}
            </p>
          ) : null}
          {state === "rejected" && enrollment?.rejection ? (
            <p className="text-destructive">{rejections[enrollment.rejection]}</p>
          ) : null}
          {state === "disconnected" && !joined ? <p>Invitation canceled.</p> : null}
          {canInvite && !waiting && state !== "rejected" ? (
            <p>
              {joined
                ? "Rejoin from the original cluster."
                : "Install the worker with a single-use invitation."}
            </p>
          ) : null}
        </div>
      </div>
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
      {waiting && invitation === "current" && invite.invitation ? (
        <div className="flex min-w-0 flex-col gap-2">
          <SetupCommand command={invite.invitation} label="Copy invitation" />
          <p className="text-sm text-muted-foreground">
            Save as <strong>invitation</strong>. Shown only once.
          </p>
        </div>
      ) : null}
      <div className="flex flex-wrap gap-2">
        {!canInvite ? null : (
          <LoadingButton
            onClick={createInvitation}
            pending={pending || confirming}
            pendingLabel="Creating…"
            type="button"
            variant={waiting ? "outline" : "default"}
          >
            <KeyRound data-icon="inline-start" />
            {label}
          </LoadingButton>
        )}
        {waiting ? <DisconnectCluster cluster={cluster} orgSlug={orgSlug} /> : null}
      </div>
    </section>
  )
}

export function DisconnectCluster({ cluster, orgSlug }: { cluster: Cluster; orgSlug: string }) {
  const [disconnecting, setDisconnecting] = useState(false)
  const waiting = cluster.enrollment?.state === "pending"
  return (
    <>
      <Button onClick={() => setDisconnecting(true)} type="button" variant="outline">
        <Unplug data-icon="inline-start" />
        {waiting ? "Cancel invitation" : "Disconnect"}
      </Button>
      <ConfirmDeleteDialog
        action={() => disconnectClusterAction(orgSlug, cluster.id)}
        confirm={waiting ? "Cancel invitation" : "Disconnect"}
        description={
          waiting
            ? "The invitation stops working."
            : "You lose access immediately. Running work can continue. Nothing is deleted. You can rejoin from the same cluster."
        }
        onOpenChange={setDisconnecting}
        open={disconnecting}
        success={waiting ? "Invitation canceled" : "Cluster disconnected"}
        title={waiting ? "Cancel this invitation?" : `Disconnect ${cluster.name}?`}
      />
    </>
  )
}
