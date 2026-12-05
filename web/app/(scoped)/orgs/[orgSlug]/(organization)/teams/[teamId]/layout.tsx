import { missingRoute } from "@/data/route-memory"
import { Suspense } from "react"
import type { Metadata, Route } from "next"
import {
  AdministrationPageHeader,
  AdministrationPageHeaderSkeleton,
} from "@/components/administration"
import { RouteTabs } from "@/components/route-tabs"
import { Skeleton } from "@/components/ui/skeleton"
import { getTeamDetail } from "@/data/teams"

type Props = LayoutProps<"/orgs/[orgSlug]/teams/[teamId]">

export async function generateMetadata({ params }: Props): Promise<Metadata> {
  const { orgSlug, teamId } = await params
  const team = await getTeamDetail(orgSlug, teamId)
  if (!team) return { title: "Team" }
  return {
    title: {
      default: team.name,
      template: `${team.name} - %s | AgentZ`,
    },
  }
}

export default function TeamLayout(props: Props) {
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-6">
      <Suspense
        fallback={
          <AdministrationPageHeaderSkeleton
            breadcrumb
            tabs={<Skeleton className="h-8 w-[30rem] max-w-full rounded-lg" />}
          />
        }
      >
        <Team {...props} />
      </Suspense>
    </div>
  )
}

async function Team({ children, params }: Props) {
  const { orgSlug, teamId } = await params
  const team = await getTeamDetail(orgSlug, teamId)
  if (!team) return missingRoute()
  const teams = `/orgs/${orgSlug}/teams`
  const root = `${teams}/${teamId}`

  return (
    <>
      <AdministrationPageHeader
        parents={[{ href: teams as Route, label: "Teams" }]}
        tabs={
          <RouteTabs
            label="Team details"
            tabs={[
              { href: root as Route, label: "Summary" },
              { href: `${root}/members` as Route, label: "Members" },
              { href: `${root}/roles` as Route, label: "Roles and access" },
              { href: `${root}/shared-agents` as Route, label: "Shared agents" },
              { href: `${root}/activity` as Route, label: "Activity" },
            ]}
          />
        }
        title={team.name}
      />
      {children}
    </>
  )
}
