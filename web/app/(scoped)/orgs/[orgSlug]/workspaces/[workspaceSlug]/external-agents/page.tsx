import { RememberRoute } from "@/data/route-memory"
import { Suspense } from "react"
import { connection } from "next/server"
import { AdministrationPageHeader, AdministrationState } from "@/components/administration"
import { Skeleton } from "@/components/ui/skeleton"
import { listExternalAgents } from "@/data/external-agents"
import {
  ExternalAgents,
  ExternalAgentsTableSkeleton,
} from "@/features/external-agents/external-agents"

export const metadata = { title: "External agents" }

export default function ExternalAgentsPage({
  params,
}: {
  params: Promise<{ orgSlug: string; workspaceSlug: string }>
}) {
  return (
    <Suspense
      fallback={
        <div
          role="status"
          aria-label="Loading external agents"
          className="flex min-w-0 flex-1 flex-col gap-6"
        >
          <AdministrationPageHeader
            actions={<Skeleton className="h-8 w-40 rounded-lg" />}
            title="External agents"
          />
          <ExternalAgentsTableSkeleton />
        </div>
      }
    >
      <ExternalAgentsContent params={params} />
    </Suspense>
  )
}

async function ExternalAgentsContent({
  params,
}: {
  params: Promise<{ orgSlug: string; workspaceSlug: string }>
}) {
  await connection()
  const { orgSlug, workspaceSlug } = await params
  const result = await listExternalAgents(orgSlug, workspaceSlug)
  if (!result)
    return (
      <div className="flex flex-1 flex-col gap-6">
        <AdministrationPageHeader title="External agents" />
        <AdministrationState kind="forbidden" />
      </div>
    )
  return (
    <>
      <RememberRoute />
      <ExternalAgents orgSlug={orgSlug} workspaceSlug={workspaceSlug} {...result} />
    </>
  )
}
