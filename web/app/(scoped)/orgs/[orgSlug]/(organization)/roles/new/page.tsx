import { FormVisit } from "@/components/form-visit"
import { RoleEditorSkeleton } from "@/features/roles/role-skeletons"
import { RememberRoute } from "@/data/route-memory"
import { Suspense } from "react"
import { AdministrationPageHeader, AdministrationState } from "@/components/administration"
import { getRoleEditorData } from "@/data/roles"
import { RoleEditor } from "@/features/roles/role-editor"

export const metadata = { title: "New role" }

export default function NewRolePage(props: PageProps<"/orgs/[orgSlug]/roles/new">) {
  return (
    <Suspense
      fallback={
        <div className="flex min-w-0 flex-col gap-6">
          <AdministrationPageHeader title="Create organization role" />
          <RoleEditorSkeleton />
        </div>
      }
    >
      <NewRoleContent {...props} />
    </Suspense>
  )
}

async function NewRoleContent({ params }: PageProps<"/orgs/[orgSlug]/roles/new">) {
  const { orgSlug } = await params
  const data = await getRoleEditorData(orgSlug)
  if (!data) {
    return <AdministrationState kind="forbidden" />
  }

  return (
    <>
      <RememberRoute />
      <FormVisit>
        <RoleEditor data={data} />
      </FormVisit>
    </>
  )
}
