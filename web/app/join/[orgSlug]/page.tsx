import { Suspense } from "react"
import {
  JoinOrganizationContent,
  JoinOrganizationSkeleton,
} from "@/features/auth/join-organization"

export const metadata = { title: "Join organisation" }

type Props = PageProps<"/join/[orgSlug]">

export default function JoinOrganizationPage(props: Props) {
  return (
    <Suspense fallback={<JoinOrganizationSkeleton />}>
      <JoinOrganizationContent {...props} />
    </Suspense>
  )
}
