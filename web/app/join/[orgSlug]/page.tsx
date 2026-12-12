import { Suspense } from "react"
import { InvitationSkeleton } from "@/features/auth/auth-page"
import { JoinOrganizationContent } from "@/features/auth/join-organization"

export const metadata = { title: "Join organisation" }

type Props = PageProps<"/join/[orgSlug]">

export default function JoinOrganizationPage(props: Props) {
  return (
    <Suspense fallback={<InvitationSkeleton />}>
      <JoinOrganizationContent {...props} />
    </Suspense>
  )
}
