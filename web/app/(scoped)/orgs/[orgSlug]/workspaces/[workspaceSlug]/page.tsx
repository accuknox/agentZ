import { RememberRoute } from "@/data/route-memory"
import { redirect } from "next/navigation"
import { Suspense } from "react"
import {
  AdministrationLoadingState,
  AdministrationPageHeader,
  AdministrationState,
} from "@/components/administration"
import { resolveWorkspaceDestination } from "@/data/workspaces"

export const metadata = { title: "Overview" }

type Props = { params: Promise<{ orgSlug: string; workspaceSlug: string }> }

export default function WorkspacePage(props: Props) {
  return (
    <div className="flex min-w-0 flex-col gap-6">
      <AdministrationPageHeader title="Overview" />
      <Suspense fallback={<AdministrationLoadingState />}>
        <Overview {...props} />
      </Suspense>
    </div>
  )
}

async function Overview({ params }: Props) {
  const { orgSlug, workspaceSlug } = await params
  const destination = await resolveWorkspaceDestination(orgSlug, workspaceSlug)
  if (destination && destination !== `/orgs/${orgSlug}/workspaces/${workspaceSlug}`) {
    redirect(destination)
  }

  return (
    <>
      {destination ? <RememberRoute /> : null}
      <AdministrationState
        kind={destination ? "empty" : "forbidden"}
        title={destination ? "No agents available" : undefined}
      />
    </>
  )
}
