"use client"

import { useState, useTransition } from "react"
import { Trash2 } from "lucide-react"
import { toast } from "sonner"
import { DestructiveConfirmationDialog } from "@/components/destructive-confirmation-dialog"
import { LoadingButton } from "@/components/interior/loading-button"
import {
  deleteOrganizationAction,
  prepareOrganizationDeleteAction,
} from "@/features/organizations/actions"

export function DeleteOrganization({ orgSlug }: { orgSlug: string }) {
  const [impact, setImpact] =
    useState<Awaited<ReturnType<typeof prepareOrganizationDeleteAction>>>()
  const [pending, startTransition] = useTransition()
  function prepare() {
    startTransition(async () => {
      const preview = await prepareOrganizationDeleteAction(orgSlug)
      if (!preview) {
        toast.error("Organization deletion is unavailable.")
        return
      }
      setImpact(preview)
    })
  }
  return (
    <section
      aria-labelledby="delete-organization"
      className="flex max-w-3xl flex-col gap-4 px-4 pb-6 md:px-6"
    >
      <div>
        <h2 className="text-lg font-medium" id="delete-organization">
          Delete organization
        </h2>
        <p className="text-sm text-muted-foreground">
          Deletes every workspace, on Hosted and on your clusters. A disconnected cluster must
          rejoin to finish, or you can abandon it.
        </p>
      </div>
      <LoadingButton
        pending={pending}
        className="w-fit"
        onClick={prepare}
        type="button"
        variant="destructive"
      >
        <Trash2 data-icon="inline-start" />
        Delete organization
      </LoadingButton>
      {impact ? (
        <DestructiveConfirmationDialog
          action={async (_, formData) => {
            const result = await deleteOrganizationAction(orgSlug, formData)
            if ("name" in result && result.name) setImpact({ ...impact, name: result.name })
            return result
          }}
          fingerprint={impact.fingerprint}
          items={impact.items}
          onOpenChange={(open) => {
            if (!open) setImpact(undefined)
          }}
          open
          showTrigger={false}
          submitLabel="Delete organization"
          successMessage="Organization deletion requested"
          title={`Delete ${impact.name}?`}
        />
      ) : null}
    </section>
  )
}
