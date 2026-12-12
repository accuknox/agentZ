import { Suspense } from "react"
import type { Route } from "next"
import { redirect } from "next/navigation"
import { searchParamStringSchema } from "@/lib/search-params"
import { UserDetail } from "@/features/members/user-detail"

type Props = PageProps<"/orgs/[orgSlug]/users/[memberId]">

export default function UserSummaryPage(props: Props) {
  return (
    <>
      <Suspense>
        <LegacyTabRedirect {...props} />
      </Suspense>
      <UserDetail params={props.params} />
    </>
  )
}

async function LegacyTabRedirect({ params, searchParams }: Props) {
  const [{ orgSlug, memberId }, search] = await Promise.all([params, searchParams])
  const tab = searchParamStringSchema.parse(search.tab)
  if (tab === "access" || tab === "agents" || tab === "keys" || tab === "activity") {
    redirect(`/orgs/${orgSlug}/users/${memberId}/${tab}` as Route)
  }
  return null
}
