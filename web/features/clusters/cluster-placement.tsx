"use client"

import { Blocks } from "lucide-react"
import { useId, useTransition } from "react"
import { toast } from "sonner"
import { Field, FieldContent, FieldLabel, FieldDescription } from "@/components/ui/field"
import { Switch } from "@/components/ui/switch"
import { setClusterPlacementAction } from "@/features/clusters/actions"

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
            : "Registration is off. You can still withdraw this permission."}
        </FieldDescription>
      </FieldContent>
      <Switch
        id={id}
        aria-describedby={`${id}-help`}
        checked={enabled}
        disabled={pending}
        onCheckedChange={(value) =>
          startTransition(async () => {
            try {
              const { error } = await setClusterPlacementAction(orgSlug, clusterId, value)
              if (error) toast.error(error)
            } catch {
              toast.error("Could not confirm the change. Refresh and try again.")
            }
          })
        }
      />
    </Field>
  )
}
