import { RememberRoute } from "@/data/route-memory"
import { Suspense } from "react"
import { AdministrationPageHeader, AdministrationState } from "@/components/administration"
import { Skeleton } from "@/components/ui/skeleton"
import { getSocialAdmission } from "@/data/members"
import { SocialAdmissionForm } from "@/features/organizations/social-admission-form"

export const metadata = { title: "Social admission" }

type Props = PageProps<"/orgs/[orgSlug]/social-admission">

export default function SocialAdmissionPage(props: Props) {
  return (
    <div className="flex min-w-0 flex-col gap-6">
      <AdministrationPageHeader title="Social admission" />
      <Suspense
        fallback={
          <div
            aria-label="Loading social admission"
            className="flex max-w-4xl min-w-0 flex-col gap-8 px-4 pb-6 md:px-6"
            role="status"
          >
            <div className="flex items-start gap-2">
              <div className="flex flex-1 flex-col gap-0.5">
                <div className="flex h-5 items-center">
                  <Skeleton className="h-3.5 w-40" />
                </div>
                <div className="flex h-5 items-center">
                  <Skeleton className="h-3.5 w-full max-w-xl" />
                </div>
              </div>
              <Skeleton className="h-[18.4px] w-8 rounded-full" />
            </div>
            <div className="flex justify-end border-t pt-6">
              <Skeleton className="h-8 w-44" />
            </div>
          </div>
        }
      >
        <SocialAdmission {...props} />
      </Suspense>
    </div>
  )
}

async function SocialAdmission({ params }: Props) {
  const { orgSlug } = await params
  const data = await getSocialAdmission(orgSlug)
  if (!data) return <AdministrationState kind="forbidden" />

  return (
    <>
      <RememberRoute />
      <SocialAdmissionForm data={data} orgSlug={orgSlug} />
    </>
  )
}
