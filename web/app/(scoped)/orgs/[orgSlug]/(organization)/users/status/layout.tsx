import { Suspense } from "react"
import { AdministrationPageHeader } from "@/components/administration"
import { RouteTabs } from "@/components/route-tabs"
import { Skeleton } from "@/components/ui/skeleton"
import { getMemberInvitationOptions } from "@/data/members"
import { CreateInvitationDialog } from "@/features/members/member-actions"

type Props = LayoutProps<"/orgs/[orgSlug]/users/status">

export default function UserStatesLayout(props: Props) {
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-6">
      <AdministrationPageHeader
        title="Users"
        actions={
          <Suspense fallback={<Skeleton className="h-8 w-38 rounded-lg" />}>
            <Invite params={props.params} />
          </Suspense>
        }
        tabs={
          <Suspense fallback={<Skeleton className="h-8 w-56 rounded-lg" />}>
            <UserTabs params={props.params} />
          </Suspense>
        }
      />
      {props.children}
    </div>
  )
}

async function Invite({ params }: Pick<Props, "params">) {
  const { orgSlug } = await params
  const options = await getMemberInvitationOptions(orgSlug)
  if (!options) return null
  return <CreateInvitationDialog orgSlug={orgSlug} roles={options.roles} teams={options.teams} />
}

async function UserTabs({ params }: Pick<Props, "params">) {
  const { orgSlug } = await params
  return (
    <RouteTabs
      label="User states"
      tabs={[
        { href: `/orgs/${orgSlug}/users/status/active`, label: "Active" },
        { href: `/orgs/${orgSlug}/users/status/invited`, label: "Invited" },
        { href: `/orgs/${orgSlug}/users/status/disabled`, label: "Disabled" },
      ]}
    />
  )
}
