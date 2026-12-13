import { FlowPage } from "@/features/auth/auth-page"
import { Suspense } from "react"
import {
  JoinOrganizationContent,
  JoinOrganizationSkeleton,
} from "@/features/auth/join-organization"

export const metadata = { title: "Join organisation" }

type Props = PageProps<"/join/[orgSlug]">

export default function JoinOrganizationPage(props: Props) {
  return (
    <FlowPage>
      <Suspense fallback={<JoinOrganizationSkeleton />}>
        <JoinOrganizationContent {...props} />
      </Suspense>
    </FlowPage>
  )
}
