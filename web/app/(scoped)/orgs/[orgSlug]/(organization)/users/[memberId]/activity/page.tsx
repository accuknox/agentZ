import { UserDetail } from "@/features/members/user-detail"

export default function UserActivityPage({
  params,
}: PageProps<"/orgs/[orgSlug]/users/[memberId]/activity">) {
  return <UserDetail params={params} tab="activity" />
}
