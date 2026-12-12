import { UserDetail } from "@/features/members/user-detail"

export default function UserAgentsPage({
  params,
}: PageProps<"/orgs/[orgSlug]/users/[memberId]/agents">) {
  return <UserDetail params={params} tab="agents" />
}
