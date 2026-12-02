import { UserDetail } from "../user-detail"

export default function UserKeysPage({
  params,
}: PageProps<"/orgs/[orgSlug]/users/[memberId]/keys">) {
  return <UserDetail params={params} tab="keys" />
}
