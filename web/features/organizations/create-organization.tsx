"use client"

import { useActionState } from "react"
import { BuildingComplexPlus, CircleAlert } from "lucide-react"
import { LoadingButton } from "@/components/interior/loading-button"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { createOrganizationAction } from "@/features/organizations/actions"

export function CreateOrganization() {
  const [state, action, pending] = useActionState(createOrganizationAction, {})

  return (
    <section className="flex flex-col gap-4 px-4 md:px-6">
      <div>
        <h2 className="text-lg font-medium">Organization</h2>
        <p className="mt-1 text-sm text-muted-foreground">
          You are not an active member of any Organization. Create one to start using AgentZ.
        </p>
      </div>
      {state.error ? (
        <Alert variant="destructive">
          <CircleAlert aria-hidden="true" />
          <AlertDescription>{state.error}</AlertDescription>
        </Alert>
      ) : null}
      <form action={action}>
        <LoadingButton type="submit" pending={pending} pendingLabel="Creating…">
          <BuildingComplexPlus aria-hidden="true" data-icon="inline-start" />
          Create Organization
        </LoadingButton>
      </form>
    </section>
  )
}
