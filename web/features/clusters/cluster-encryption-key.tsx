"use client"

import * as React from "react"
import { CircleAlert, KeyRound, ShieldCheck } from "lucide-react"
import { toast } from "sonner"
import { ClusterIdentifier } from "./cluster-identifier"
import { LoadingButton } from "@/components/interior/loading-button"
import { SetupCommand } from "@/components/interior/setup-command"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { UserIdentity } from "@/components/ui/avatar"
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
import { RelativeDateTime } from "@/components/ui/table"
import {
  approveClusterEncryptionKeyAction,
  replaceClusterEncryptionKeyAction,
} from "@/features/clusters/actions"
import type { Cluster } from "@/lib/gateway/client"
import { SetupPanel, WorkerStatus } from "./cluster-setup"

const fingerprintCommand =
  "kubectl get installation agentz -o jsonpath='{.status.encryptionKey}{\"\\n\"}'"

type Review = { action: "approve" | "replace"; fingerprint: string }

async function runKeyAction(orgSlug: string, clusterId: string, { action, fingerprint }: Review) {
  const run =
    action === "approve" ? approveClusterEncryptionKeyAction : replaceClusterEncryptionKeyAction
  const result = await run(orgSlug, clusterId, fingerprint).catch(() => ({
    error: "The response didn't arrive. Reload the page to check the key.",
  }))
  if (result.error) return result.error
  toast.success(
    action === "approve" ? "Encryption key approved" : "The cluster was asked for a new key"
  )
  return undefined
}

/** Approves the key that browsers encrypt this cluster's credentials with. */
export function ClusterEncryptionKey({ cluster, orgSlug }: { cluster: Cluster; orgSlug: string }) {
  // The dialog keeps the fingerprint it opened with when the page refreshes behind it.
  const [review, setReview] = React.useState<Review>()
  const [error, setError] = React.useState<string>()
  const [pending, startTransition] = React.useTransition()
  const { active, pending: offered } = cluster.encryption_key ?? {}
  const [replacing, setReplacing] = React.useState<string>()
  const waiting = Boolean(replacing) && replacing === active?.fingerprint && !offered

  function open(next: Review) {
    setError(undefined)
    setReview(next)
  }

  function confirm(next: Review) {
    startTransition(async () => {
      const failure = await runKeyAction(orgSlug, cluster.id, next)
      if (failure) {
        setError(failure)
        return
      }
      if (next.action === "replace") setReplacing(next.fingerprint)
      setReview(undefined)
    })
  }

  return (
    <section
      aria-labelledby="cluster-encryption-key"
      className="flex flex-wrap items-center justify-between gap-3 border-t px-4 py-4 md:px-6"
    >
      <div className="min-w-0 space-y-1">
        <h2 className="flex items-center gap-1.5 text-sm font-medium" id="cluster-encryption-key">
          <KeyRound aria-hidden className="size-4 text-primary" />
          Encryption key
        </h2>
        {active ? (
          <div className="flex min-w-0 flex-wrap items-center gap-x-3 text-xs text-muted-foreground">
            <ClusterIdentifier value={active.fingerprint} label="fingerprint" />
            <span className="flex min-w-0 flex-wrap items-center gap-1 leading-tight">
              Approved
              {active.approved_by ? (
                <>
                  {" "}
                  by{" "}
                  <UserIdentity
                    className="gap-1 text-foreground [&_[data-slot=avatar-fallback]]:text-[10px] [&_[data-slot=avatar]]:size-5"
                    name={active.approved_by.name || active.approved_by.id}
                    image={active.approved_by.image}
                    secondary={false}
                  />
                </>
              ) : null}{" "}
              {active.approved_at ? <RelativeDateTime value={active.approved_at} /> : null}
            </span>
          </div>
        ) : null}
        {offered ? (
          <p className="text-sm text-muted-foreground">
            {active
              ? "A new key is waiting for approval."
              : "Approve the key before you save any credentials."}
          </p>
        ) : null}
        {waiting || (!active && !offered) ? (
          <p role="status" className="text-sm text-muted-foreground">
            Waiting for the worker to share {active ? "a new" : "its"} key.
          </p>
        ) : null}
      </div>
      <div className="flex flex-wrap gap-2">
        {offered ? (
          <Button
            onClick={() => open({ action: "approve", fingerprint: offered.fingerprint })}
            type="button"
          >
            <ShieldCheck data-icon="inline-start" />
            Review key
          </Button>
        ) : null}
        {active && !offered && !waiting ? (
          <Button
            onClick={() => open({ action: "replace", fingerprint: active.fingerprint })}
            type="button"
            variant="outline"
          >
            <KeyRound data-icon="inline-start" />
            Replace key
          </Button>
        ) : null}
      </div>
      <Dialog open={Boolean(review)} onOpenChange={(next) => next || setReview(undefined)}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>
              {review?.action === "replace" ? "Replace this key?" : "Approve this encryption key?"}
            </DialogTitle>
            <DialogDescription>
              {review?.action === "replace"
                ? "The cluster creates a new key the next time it connects. You'll approve it here before it's used."
                : "Run this command on the cluster. Approve the key only if it prints the same fingerprint."}
            </DialogDescription>
          </DialogHeader>
          {review?.action === "approve" ? (
            <div className="flex min-w-0 flex-col gap-3">
              <SetupCommand command={fingerprintCommand} label="Copy command" />
              <div className="space-y-1 text-sm">
                <span className="font-medium">Fingerprint shown here</span>
                <ClusterIdentifier value={review.fingerprint} label="fingerprint" />
              </div>
              {active ? (
                <p className="text-sm text-muted-foreground">
                  Values you saved with the previous key still reach the cluster.
                </p>
              ) : null}
            </div>
          ) : null}
          {error ? (
            <Alert variant="destructive">
              <CircleAlert aria-hidden="true" />
              <AlertDescription>{error}</AlertDescription>
            </Alert>
          ) : null}
          <DialogFooter>
            <DialogClose asChild>
              <Button disabled={pending} type="button" variant="outline">
                Cancel
              </Button>
            </DialogClose>
            <LoadingButton
              onClick={() => review && confirm(review)}
              pending={pending}
              pendingLabel="Saving..."
              type="button"
            >
              {review?.action === "replace" ? "Ask for a new key" : "The fingerprints match"}
            </LoadingButton>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </section>
  )
}

export function ClusterKeyApproval({ cluster, orgSlug }: { cluster: Cluster; orgSlug: string }) {
  const [error, setError] = React.useState<string>()
  const [pending, startTransition] = React.useTransition()
  const offered = cluster.encryption_key?.pending
  const approve = (fingerprint: string) =>
    startTransition(async () => {
      setError(await runKeyAction(orgSlug, cluster.id, { action: "approve", fingerprint }))
    })

  return (
    <SetupPanel
      description={
        offered
          ? "Browsers encrypt the credentials you save with this key. Run the command on the cluster, and approve the key only if it prints the same fingerprint."
          : "The worker shares its key after it connects. This page updates when it arrives."
      }
      id="cluster-key-approval"
      actions={
        offered ? (
          <LoadingButton
            onClick={() => approve(offered.fingerprint)}
            pending={pending}
            pendingLabel="Approving..."
            type="button"
          >
            <ShieldCheck data-icon="inline-start" />
            Approve key
          </LoadingButton>
        ) : undefined
      }
      status={
        <WorkerStatus
          label={offered ? "Key ready for approval" : "Waiting for the key"}
          state={offered ? "online" : "waiting"}
        />
      }
      title="Approve the encryption key"
    >
      {offered ? (
        <div className="flex min-w-0 flex-col gap-3">
          <SetupCommand command={fingerprintCommand} label="Copy command" />
          <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1 text-sm">
            <span className="font-medium">Expected fingerprint</span>
            <ClusterIdentifier value={offered.fingerprint} label="fingerprint" />
          </div>
        </div>
      ) : null}
      {error ? (
        <Alert variant="destructive">
          <CircleAlert aria-hidden="true" />
          <AlertDescription>{error}</AlertDescription>
        </Alert>
      ) : null}
    </SetupPanel>
  )
}
