import { Suspense } from "react"
import { AdministrationLoadingState } from "@/components/administration"
import type { Route } from "next"
import { redirect } from "next/navigation"

export const metadata = { title: "Lens" }

type Props = { params: Promise<{ orgSlug: string; workspaceSlug: string }> }

export default function LensPage(props: Props) {
  return (
    <Suspense fallback={<AdministrationLoadingState />}>
      <RedirectToTraces {...props} />
    </Suspense>
  )
}

async function RedirectToTraces({ params }: Props) {
  const { orgSlug, workspaceSlug } = await params
  return redirect(`/orgs/${orgSlug}/workspaces/${workspaceSlug}/lens/traces` as Route)
}
