import { deleteTeamAction } from "@/features/teams/actions"
import { DestructiveConfirmationDialog } from "@/components/destructive-confirmation-dialog"
import type { DestructiveImpactItem } from "@/data/operations"

export function TeamDelete({
  confirmation,
  fingerprint,
  items,
  orgSlug,
  teamId,
  teamName,
}: {
  confirmation: string
  fingerprint: string
  items: DestructiveImpactItem[]
  orgSlug: string
  teamId: string
  teamName: string
}) {
  return (
    <section className="flex max-w-3xl flex-row items-center justify-between gap-3 px-4 pb-6 md:px-6">
      <h2 className="text-lg font-medium">Delete team</h2>
      <DestructiveConfirmationDialog
        action={deleteTeamAction.bind(null, orgSlug, teamId)}
        confirmation={confirmation}
        fingerprint={fingerprint}
        items={items}
        submitLabel="Delete Team"
        successMessage="Team deleted"
        title={`Delete ${teamName}?`}
      />
    </section>
  )
}
