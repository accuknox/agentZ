import { Suspense } from "react"
import type { Metadata, Route } from "next"
import { missingRoute } from "@/data/route-memory"
import {
  AdministrationPageHeader,
  AdministrationPageHeaderSkeleton,
  AdministrationState,
} from "@/components/administration"
import { RouteTabs } from "@/components/route-tabs"
import { Badge } from "@/components/ui/badge"
import { Skeleton } from "@/components/ui/skeleton"
import { getMemberAdministration } from "@/data/members"

type Props = LayoutProps<"/orgs/[orgSlug]/users/[memberId]">

export async function generateMetadata({ params }: Props): Promise<Metadata> {
  const { memberId, orgSlug } = await params
  const data = await getMemberAdministration(orgSlug, memberId)
  return {
    title: {
      absolute: data ? `${data.member.name} - User | AgentZ` : "User | AgentZ",
    },
  }
}

export default function UserLayout(props: Props) {
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-6">
      <Suspense
        fallback={
          <AdministrationPageHeaderSkeleton
            breadcrumb
            description
            tabs={<Skeleton className="h-8 w-[32rem] max-w-full rounded-lg" />}
          />
        }
      >
        <User {...props} />
      </Suspense>
    </div>
  )
}

async function User({ children, params }: Props) {
  const { memberId, orgSlug } = await params
  const data = await getMemberAdministration(orgSlug, memberId)
  if (data === undefined) {
    return (
      <>
        <AdministrationPageHeader title="User" />
        <AdministrationState kind="forbidden" />
      </>
    )
  }
  if (data === null) return missingRoute()
  const root = `/orgs/${orgSlug}/users/${memberId}`

  return (
    <>
      <AdministrationPageHeader
        parents={[{ href: `/orgs/${orgSlug}/users/status/active` as Route, label: "Users" }]}
        description={
          <span className="flex min-w-0 flex-wrap items-center gap-2">
            <span className="truncate" title={data.member.email}>
              {data.member.email}
            </span>
            <Badge variant={data.member.disabledAt ? "destructivePlain" : "successPlain"}>
              {data.member.disabledAt ? "Disabled" : "Active"}
            </Badge>
            {data.member.superadmin ? <Badge variant="plain">Superadmin</Badge> : null}
          </span>
        }
        tabs={
          <RouteTabs
            label="User details"
            tabs={[
              { href: root as Route, label: "Summary" },
              { href: `${root}/access` as Route, label: "Roles and access" },
              { href: `${root}/agents` as Route, label: `Owned Agents (${data.agents.length})` },
              { href: `${root}/keys` as Route, label: `API keys (${data.apiKeys.length})` },
              { href: `${root}/activity` as Route, label: "Activity" },
            ]}
          />
        }
        title={data.member.name}
      />
      {children}
    </>
  )
}
