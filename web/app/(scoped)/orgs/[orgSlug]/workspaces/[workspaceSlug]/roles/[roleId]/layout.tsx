import { missingRoute } from "@/data/route-memory"
import { Suspense } from "react"
import type { Metadata } from "next"
import { RoleDelete } from "@/features/roles/role-delete"
import {
  AdministrationPageHeader,
  AdministrationPageHeaderSkeleton,
} from "@/components/administration"
import { RouteTabs } from "@/components/route-tabs"
import { Skeleton } from "@/components/ui/skeleton"
import { getWorkspaceRoleEditorData } from "@/data/roles"
import { formatTimestamp } from "@/lib/format"

type Props = LayoutProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/roles/[roleId]">

export async function generateMetadata({ params }: Props): Promise<Metadata> {
  const { orgSlug, roleId, workspaceSlug } = await params
  const data = await getWorkspaceRoleEditorData(orgSlug, workspaceSlug, decodeURIComponent(roleId))
  if (!data?.role) return { title: "Role" }
  return {
    title: {
      default: data.role.name,
      template: `${data.role.name} - %s | AgentZ`,
    },
  }
}

export default function WorkspaceRoleLayout(props: Props) {
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-6">
      <Suspense
        fallback={
          <AdministrationPageHeaderSkeleton
            actions={<Skeleton className="h-8 w-22 rounded-lg" />}
            breadcrumb
            description
            tabs={<Skeleton className="h-8 w-52 max-w-full rounded-lg" />}
          />
        }
      >
        <WorkspaceRole {...props} />
      </Suspense>
    </div>
  )
}

async function WorkspaceRole({ children, params }: Props) {
  const { orgSlug, roleId: encodedRoleId, workspaceSlug } = await params
  const roleId = decodeURIComponent(encodedRoleId)
  const data = await getWorkspaceRoleEditorData(orgSlug, workspaceSlug, roleId)
  if (!data?.role) return missingRoute()
  const roles = `/orgs/${orgSlug}/workspaces/${workspaceSlug}/roles` as const

  return (
    <>
      <AdministrationPageHeader
        actions={
          data.role.immutable ? undefined : (
            <RoleDelete
              name={data.role.name}
              orgSlug={orgSlug}
              roleId={roleId}
              workspaceSlug={workspaceSlug}
            />
          )
        }
        parents={[{ href: roles, label: "Roles" }]}
        description={
          data.role.immutable ? (
            "System · Read-only"
          ) : (
            <>
              Custom · Updated{" "}
              <time dateTime={data.role.updatedAt}>{formatTimestamp(data.role.updatedAt)}</time>
            </>
          )
        }
        tabs={
          <RouteTabs
            label="Workspace role details"
            tabs={[
              { href: `${roles}/${roleId}/permissions`, label: "Permissions" },
              { href: `${roles}/${roleId}/assignments`, label: "Assignments" },
            ]}
          />
        }
        title={data.role.name}
      />
      {children}
    </>
  )
}
