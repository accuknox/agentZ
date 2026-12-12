import { RolesPage } from "@/features/roles/roles-page"
export const metadata = { title: "Roles" }
export default function Page(props: PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/roles">) {
  return <RolesPage {...props} workspace />
}
