import { RequestError } from "@/components/request-error"
import { missingRoute } from "@/data/route-memory"
import { Suspense } from "react"
import type { Metadata, Route } from "next"
import Link from "next/link"
import { ExternalLink } from "lucide-react"
import {
  AdministrationPageHeader,
  AdministrationPageHeaderSkeleton,
  AdministrationState,
} from "@/components/administration"
import { Status, statuses } from "@/components/status"
import { RouteTabs } from "@/components/route-tabs"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { resolveWorkspace } from "@/data/workspaces"

type Props = LayoutProps<"/orgs/[orgSlug]/workspaces/manage/[workspaceSlug]">

export async function generateMetadata({ params }: Props): Promise<Metadata> {
  const { orgSlug, workspaceSlug } = await params
  const scope = await resolveWorkspace(orgSlug, workspaceSlug)
  if (scope.kind !== "ready") return { title: "Workspace" }
  return {
    title: {
      default: scope.workspace.name,
      template: `${scope.workspace.name} - %s | AgentZ`,
    },
  }
}

export default function ManageWorkspaceLayout(props: Props) {
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-6">
      <Suspense
        fallback={
          <AdministrationPageHeaderSkeleton
            actions={<Skeleton className="h-8 w-40" />}
            breadcrumb
            description
            tabs={<Skeleton className="h-8 w-60 max-w-full rounded-lg" />}
          />
        }
      >
        <ManageWorkspace {...props} />
      </Suspense>
    </div>
  )
}

async function ManageWorkspace({ children, params }: Props) {
  const { orgSlug, workspaceSlug } = await params
  const scope = await resolveWorkspace(orgSlug, workspaceSlug)
  if (scope.kind === "error")
    return <RequestError title="Could not load this workspace" error={scope.error} />
  if (scope.scope.kind !== "ready" || !scope.scope.organization.superadmin) {
    return (
      <>
        <AdministrationPageHeader title="Workspace" />
        <AdministrationState kind="forbidden" />
      </>
    )
  }
  if (scope.kind !== "ready") return missingRoute()
  const workspaces = `/orgs/${orgSlug}/workspaces`
  const root = `${workspaces}/manage/${workspaceSlug}`

  return (
    <>
      <AdministrationPageHeader
        actions={
          scope.workspace.state === "ready" ? (
            <Button asChild variant="outline">
              <Link href={`${workspaces}/${workspaceSlug}/agents` as Route}>
                Open Workspace
                <ExternalLink data-icon="inline-end" />
              </Link>
            </Button>
          ) : undefined
        }
        parents={[{ href: workspaces as Route, label: "Workspaces" }]}
        description={
          <span className="flex flex-wrap items-center gap-x-3 gap-y-1">
            Workspace administration
            <Status {...statuses.workspace[scope.workspace.state]} />
          </span>
        }
        tabs={
          <RouteTabs
            label="Workspace administration"
            tabs={[
              { href: root as Route, label: "General" },
              {
                activePath: `${root}/inherited` as Route,
                href: `${root}/inherited/skills` as Route,
                label: "Inherited Resources",
              },
            ]}
          />
        }
        title={scope.workspace.name}
      />
      {children}
    </>
  )
}
