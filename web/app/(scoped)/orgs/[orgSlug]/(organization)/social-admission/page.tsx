import { FieldContent, FieldDescription, FieldLabel } from "@/components/ui/field"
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
              <FieldContent>
                <FieldLabel>Enable Social Sign Up</FieldLabel>
                <FieldDescription>
                  Allow people to join this Organization when their Google or GitHub account matches
                  a rule below.
                </FieldDescription>
              </FieldContent>
              <Skeleton className="h-[18.4px] w-8 shrink-0 rounded-full" />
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
