import { UserDetail } from "@/features/members/user-detail"

export default function UserAccessPage({
  params,
}: PageProps<"/orgs/[orgSlug]/users/[memberId]/access">) {
  return <UserDetail params={params} tab="access" />
}
