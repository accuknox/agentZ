"use client"

import { Blocks } from "lucide-react"
import { useId, useTransition } from "react"
import { toast } from "sonner"
import { Field, FieldContent, FieldLabel, FieldDescription } from "@/components/ui/field"
import { Switch } from "@/components/ui/switch"
import { setClusterPlacementAction } from "@/features/clusters/actions"
import { LoadingButton } from "@/components/interior/loading-button"
import { SetupPanel, WorkerStatus } from "./cluster-setup"

async function setPlacement(orgSlug: string, clusterId: string, enabled: boolean) {
  try {
    const { error } = await setClusterPlacementAction(orgSlug, clusterId, enabled)
    if (error) toast.error(error)
  } catch {
    toast.error("Could not confirm the change. Refresh and try again.")
  }
}

export function ClusterPlacement({
  orgSlug,
  clusterId,
  enabled,
  canRegister,
}: {
  orgSlug: string
  clusterId: string
  enabled: boolean
  canRegister: boolean
}) {
  const id = useId()
  const [pending, startTransition] = useTransition()
  if (!canRegister && !enabled) return null
  return (
    <Field orientation="horizontal" className="px-4 py-5">
      <FieldContent>
        <FieldLabel htmlFor={id}>
          <Blocks aria-hidden className="size-4 text-primary" />
          Allow new workspaces
        </FieldLabel>
        <FieldDescription id={`${id}-help`}>
          {canRegister
            ? "Applies to new General workspaces once the cluster is ready."
            : "Registration is off, but you can still turn off new workspaces."}
        </FieldDescription>
      </FieldContent>
      <Switch
        id={id}
        aria-describedby={`${id}-help`}
        checked={enabled}
        disabled={pending}
        onCheckedChange={(value) => startTransition(() => setPlacement(orgSlug, clusterId, value))}
      />
    </Field>
  )
}

export function ClusterAccess({ clusterId, orgSlug }: { clusterId: string; orgSlug: string }) {
  const [pending, startTransition] = useTransition()
  return (
    <SetupPanel
      description="Let new General workspaces run on this cluster. You can turn this off later in Settings."
      id="cluster-workspaces"
      actions={
        <LoadingButton
          onClick={() => startTransition(() => setPlacement(orgSlug, clusterId, true))}
          pending={pending}
          pendingLabel="Allowing..."
          type="button"
        >
          <Blocks data-icon="inline-start" />
          Allow new workspaces
        </LoadingButton>
      }
      status={<WorkerStatus label="Cluster ready" state="online" />}
      title="Open the cluster to workspaces"
    />
  )
}
