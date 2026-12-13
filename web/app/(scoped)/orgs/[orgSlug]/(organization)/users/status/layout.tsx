import { Suspense } from "react"
import {
  AdministrationPageHeader,
  AdministrationPageHeaderSkeleton,
  AdministrationState,
} from "@/components/administration"
import { RouteTabs } from "@/components/route-tabs"
import { Skeleton } from "@/components/ui/skeleton"
import { getMemberInvitationOptions } from "@/data/members"
import { CreateInvitationDialog } from "@/features/members/member-actions"
import { UserDirectoryTable } from "@/features/members/user-directory-table"

type Props = LayoutProps<"/orgs/[orgSlug]/users/status">

export default function UserStatesLayout(props: Props) {
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-6">
      <Suspense
        fallback={
          <>
            <AdministrationPageHeaderSkeleton
              actions={<Skeleton className="h-8 w-38 rounded-lg" />}
              tabs={<Skeleton className="h-8 w-56 rounded-lg" />}
              title="Users"
            />
            <UserDirectoryTable orgSlug="" tab="active" />
          </>
        }
      >
        <UserStates {...props} />
      </Suspense>
    </div>
  )
}

async function UserStates({ children, params }: Props) {
  const { orgSlug } = await params
  const options = await getMemberInvitationOptions(orgSlug)
  if (!options) {
    return (
      <>
        <AdministrationPageHeader title="Users" />
        <AdministrationState kind="forbidden" />
      </>
    )
  }
  return (
    <>
      <AdministrationPageHeader
        actions={
          <CreateInvitationDialog orgSlug={orgSlug} roles={options.roles} teams={options.teams} />
        }
        tabs={
          <RouteTabs
            label="User states"
            tabs={[
              { href: `/orgs/${orgSlug}/users/status/active`, label: "Active" },
              { href: `/orgs/${orgSlug}/users/status/invited`, label: "Invited" },
              { href: `/orgs/${orgSlug}/users/status/disabled`, label: "Disabled" },
            ]}
          />
        }
        title="Users"
      />
      {children}
    </>
  )
}
