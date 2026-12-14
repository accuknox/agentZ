import { missingRoute } from "@/data/route-memory"
import { Suspense } from "react"
import type { Metadata, Route } from "next"
import {
  AdministrationPageHeader,
  AdministrationPageHeaderSkeleton,
} from "@/components/administration"
import { RouteTabs } from "@/components/route-tabs"
import { Skeleton } from "@/components/ui/skeleton"
import { getRoleIdentity } from "@/data/roles"
import { formatTimestamp } from "@/lib/format"
import { RoleDelete } from "@/features/roles/role-delete"

type Props = LayoutProps<"/orgs/[orgSlug]/roles/[roleId]">

export async function generateMetadata({ params }: Props): Promise<Metadata> {
  const { orgSlug, roleId } = await params
  const data = await getRoleIdentity(orgSlug, decodeURIComponent(roleId))
  if (!data?.role) return { title: "Role" }
  return {
    title: {
      default: data.role.name,
      template: `${data.role.name} - %s | AgentZ`,
    },
  }
}

export default function RoleLayout(props: Props) {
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
        <Role params={props.params} />
      </Suspense>
      {props.children}
    </div>
  )
}

async function Role({ params }: Pick<Props, "params">) {
  const { orgSlug, roleId: encodedRoleId } = await params
  const roleId = decodeURIComponent(encodedRoleId)
  const data = await getRoleIdentity(orgSlug, roleId)
  if (!data) return <AdministrationPageHeader title="Role" />
  if (!data.role) return missingRoute()
  const roles = `/orgs/${orgSlug}/roles`

  return (
    <AdministrationPageHeader
      actions={
        data.role.immutable ? undefined : (
          <RoleDelete name={data.role.name} orgSlug={orgSlug} roleId={roleId} />
        )
      }
      parents={[{ href: roles as Route, label: "Roles" }]}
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
          label="Role details"
          tabs={[
            { href: `${roles}/${roleId}/permissions` as Route, label: "Permissions" },
            { href: `${roles}/${roleId}/assignments` as Route, label: "Assignments" },
          ]}
        />
      }
      title={data.role.name}
    />
  )
}
