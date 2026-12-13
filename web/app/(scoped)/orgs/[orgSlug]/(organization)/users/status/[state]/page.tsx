import { searchParamStringSchema } from "@/lib/search-params"
import { Suspense } from "react"
import { RememberRoute, missingRoute } from "@/data/route-memory"
import { AdministrationState } from "@/components/administration"
import { getMemberDirectory, type MemberTab } from "@/data/members"
import { UserDirectoryTable } from "@/features/members/user-directory-table"

export const metadata = { title: "Users" }

type Props = PageProps<"/orgs/[orgSlug]/users/status/[state]">

export default function UserStatePage(props: Props) {
  return (
    <Suspense fallback={<UserDirectoryTable orgSlug="" tab="active" />}>
      <UserState {...props} />
    </Suspense>
  )
}

async function UserState({ params, searchParams }: Props) {
  const { orgSlug, state } = await params
  if (state !== "active" && state !== "invited" && state !== "disabled") {
    return missingRoute()
  }
  return (
    <Suspense fallback={<UserDirectoryTable orgSlug={orgSlug} tab={state} />}>
      <UserStateContent orgSlug={orgSlug} searchParams={searchParams} tab={state} />
    </Suspense>
  )
}

async function UserStateContent({
  orgSlug,
  searchParams,
  tab,
}: Pick<Props, "searchParams"> & { orgSlug: string; tab: MemberTab }) {
  const { page_token } = await searchParams
  const data = await getMemberDirectory(orgSlug, {
    pageToken: searchParamStringSchema.parse(page_token),
    tab,
  })
  if (!data) return <AdministrationState kind="forbidden" />

  return (
    <>
      <RememberRoute />
      <UserDirectoryTable data={data} orgSlug={orgSlug} tab={tab} />
    </>
  )
}
