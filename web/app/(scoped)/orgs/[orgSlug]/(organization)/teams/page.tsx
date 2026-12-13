import { cache, Suspense } from "react"
import { RememberRoute } from "@/data/route-memory"
import type { Route } from "next"
import Link from "next/link"
import { Plus } from "lucide-react"
import { AdministrationPageHeader, AdministrationState } from "@/components/administration"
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
      <AdministrationPageHeader
        title="Teams"
        actions={
          <Suspense fallback={<Skeleton className="h-8 w-30" />}>
            <CreateAction {...props} />
          </Suspense>
        }
      />
      <Suspense fallback={<TeamTable />}>
        <Teams {...props} />
      </Suspense>
    </div>
  )
}

const loadPage = cache(async (params: Props["params"], searchParams: Props["searchParams"]) => {
  const [{ orgSlug }, { page_token }] = await Promise.all([params, searchParams])
  const data = await listTeams(orgSlug, searchParamStringSchema.parse(page_token))
  return data ? { data, orgSlug } : null
})

async function CreateAction({ params, searchParams }: Props) {
  const page = await loadPage(params, searchParams)
  if (!page) return null
  const { orgSlug } = page
  return (
    <Button asChild>
      <Link href={`/orgs/${orgSlug}/teams/new` as Route}>
        <Plus data-icon="inline-start" />
        Create team
      </Link>
    </Button>
  )
}

async function Teams({ params, searchParams }: Props) {
  const page = await loadPage(params, searchParams)
  if (!page) return <AdministrationState kind="forbidden" />
  const { data, orgSlug } = page
  return (
    <>
      <RememberRoute />
      <TeamTable page={{ ...data, orgSlug }} />
    </>
  )
}
