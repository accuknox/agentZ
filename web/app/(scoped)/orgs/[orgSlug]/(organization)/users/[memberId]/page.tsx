import { UserDetail } from "@/features/members/user-detail"

export default function UserSummaryPage({ params }: PageProps<"/orgs/[orgSlug]/users/[memberId]">) {
  return <UserDetail params={params} />
}
