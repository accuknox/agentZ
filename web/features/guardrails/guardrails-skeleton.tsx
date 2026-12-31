"use client"

import { useParams } from "next/navigation"
import { EventsChartSkeleton } from "@/components/events-chart-skeleton"
import { FieldDescription, FieldLegend, FieldSet } from "@/components/ui/field"
import { Skeleton } from "@/components/ui/skeleton"
import { GuardrailSheetSkeleton } from "./guardrail-sheet-skeleton"
import { GuardrailEvents } from "./events"
import { GuardrailConnectionList, GuardrailPolicyList } from "./resource-list"

export function GuardrailsSkeleton() {
  const { orgSlug, workspaceSlug, view } = useParams<{
    orgSlug: string
    workspaceSlug?: string
    view?: string[]
  }>()
  const basePath = workspaceSlug
    ? (`/orgs/${orgSlug}/workspaces/${workspaceSlug}/guardrails` as const)
    : (`/orgs/${orgSlug}/guardrails` as const)
  if (view?.[0] === "events")
    return <GuardrailEventsSkeleton basePath={basePath} workspace={!!workspaceSlug} />
  if (view?.[0] === "settings") return <GuardrailSettingsSkeleton />
  if (view?.[0] === "providers")
    return <GuardrailConnectionList canCreate scope={{ organizationId: "" }} />
  return (
    <>
      <GuardrailPolicyList canCreate canCreateConnection={false} scope={{ organizationId: "" }} />
      {view?.[0] === "policies" && view[1] ? (
        <GuardrailSheetSkeleton policy editing={view[1] !== "new"} basePath={basePath} />
      ) : null}
    </>
  )
}

export function GuardrailEventFiltersSkeleton({ workspace = false }: { workspace?: boolean }) {
  return (
    <div
      aria-busy="true"
      className="flex min-h-12 flex-wrap items-center gap-1.5 border-b px-4 py-2 md:px-6"
    >
      {workspace ? null : <Skeleton className="h-8 w-full sm:w-48" />}
      <Skeleton className="h-8 w-full sm:w-64" />
      <Skeleton className="h-7 w-42" />
      <Skeleton className="h-7 w-21.5" />
    </div>
  )
}

export function GuardrailEventsSkeleton({
  basePath,
  workspaceId,
  workspace = !!workspaceId,
}: {
  basePath: `/orgs/${string}/guardrails`
  workspace?: boolean
  workspaceId?: string
}) {
  return (
    <div className="flex min-w-0 flex-col">
      <GuardrailEventFiltersSkeleton workspace={workspace} />
      <EventsChartSkeleton />
      <GuardrailEvents basePath={basePath} workspaceId={workspaceId} />
    </div>
  )
}

export function GuardrailSettingsSkeleton() {
  return (
    <div
      aria-label="Loading settings"
      role="status"
      className="flex max-w-4xl min-w-0 flex-col gap-8 px-4 pb-6 md:px-6"
    >
      <FieldSet className="gap-5">
        <FieldLegend className="font-semibold">Organization baseline</FieldLegend>
        <FieldDescription>
          Selected policies protect every managed request, including external applications and CLI
          agents. Workspaces cannot remove them.
        </FieldDescription>
        <Skeleton className="h-8 w-full rounded-lg" />
      </FieldSet>
      <div className="-mx-4 flex w-[100cqw] justify-end border-t px-4 pt-6 md:-mx-6 md:px-6">
        <Skeleton className="h-8 w-32" />
      </div>
    </div>
  )
}
