import { Suspense } from "react"
import { RememberRoute } from "@/data/route-memory"
import type { Route } from "next"
import Link from "next/link"
import { Plus } from "lucide-react"
import {
  AdministrationPageHeader,
  AdministrationPageHeaderSkeleton,
  AdministrationState,
} from "@/components/administration"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { listTeams } from "@/data/teams"
import { searchParamStringSchema } from "@/lib/search-params"
import { TeamTable } from "@/features/teams/team-table"

export const metadata = { title: "Teams" }

type Props = PageProps<"/orgs/[orgSlug]/teams">

export default function TeamsPage(props: Props) {
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-6">
      <Suspense
        fallback={
          <>
            <AdministrationPageHeaderSkeleton
              actions={<Skeleton className="h-8 w-30" />}
              title="Teams"
            />
            <TeamTable />
          </>
        }
      >
        <Teams {...props} />
      </Suspense>
    </div>
  )
}

async function Teams({ params, searchParams }: Props) {
  const [{ orgSlug }, { page_token }] = await Promise.all([params, searchParams])
  const data = await listTeams(orgSlug, searchParamStringSchema.parse(page_token))
  if (!data) {
    return (
      <>
        <AdministrationPageHeader title="Teams" />
        <AdministrationState kind="forbidden" />
      </>
    )
  }

  return (
    <>
      <RememberRoute />
      <AdministrationPageHeader
        actions={
          <Button asChild>
            <Link href={`/orgs/${orgSlug}/teams/new` as Route}>
              <Plus data-icon="inline-start" />
              Create team
            </Link>
          </Button>
        }
        title="Teams"
      />
      <TeamTable page={{ ...data, orgSlug }} />
    </>
  )
}
