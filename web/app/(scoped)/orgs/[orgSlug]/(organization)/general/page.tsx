import { RememberRoute } from "@/data/route-memory"
import { Suspense } from "react"
import { AdministrationPageHeader, AdministrationState } from "@/components/administration"
import { Skeleton } from "@/components/ui/skeleton"
import { resolveOrganizationSlug } from "@/data/organizations"
import { DeleteOrganization } from "@/features/organizations/delete-organization"
import { OrganizationForm } from "@/features/organizations/organization-form"

export const metadata = { title: "General" }

type Props = PageProps<"/orgs/[orgSlug]/general">

export default function GeneralPage(props: Props) {
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-6">
      <AdministrationPageHeader title="General" />
      <Suspense
        fallback={
          <>
            <div
              aria-label="Loading organization details"
              className="flex max-w-3xl min-w-0 flex-col gap-8 px-4 pb-6 md:px-6"
              role="status"
            >
              <div className="flex flex-col gap-5 rounded-xl border-2 border-dashed border-muted-foreground/50 bg-card/40 p-5 sm:flex-row sm:items-center">
                <div className="relative shrink-0">
                  <Skeleton className="size-24 rounded-full" />
                  <Skeleton className="absolute right-0 bottom-0 size-7 rounded-full ring-2 ring-background" />
                </div>
                <div className="flex min-w-0 flex-1 flex-col gap-0.5">
                  <div className="flex h-6 items-center">
                    <Skeleton className="h-4 w-40 max-w-full" />
                  </div>
                  <div className="flex h-5 items-center">
                    <Skeleton className="h-3.5 w-72 max-w-full" />
                  </div>
                  <Skeleton className="my-0.5 h-3.5 w-24 sm:hidden" />
                </div>
              </div>
              <div className="flex flex-col gap-5">
                {["w-12", "w-10"].map((label) => (
                  <div className="flex flex-col gap-2" key={label}>
                    <div className="flex h-lh items-center text-sm leading-snug">
                      <Skeleton className={`h-3.5 ${label}`} />
                    </div>
                    <Skeleton className="h-8 w-full" />
                  </div>
                ))}
              </div>
              <div className="flex justify-end pt-5">
                <Skeleton className="h-8 w-31" />
              </div>
            </div>
            <div className="flex max-w-3xl flex-col gap-4 px-4 pb-6 md:px-6">
              <div className="flex flex-col">
                <Skeleton className="my-1 h-5 w-44" />
                <Skeleton className="my-0.75 h-3.5 w-full" />
                <Skeleton className="my-0.75 h-3.5 w-1/2 @3xl:hidden" />
              </div>
              <Skeleton className="h-8 w-40" />
            </div>
          </>
        }
      >
        <General {...props} />
      </Suspense>
    </div>
  )
}

async function General({ params }: Props) {
  const { orgSlug } = await params
  const result = await resolveOrganizationSlug(orgSlug)
  if (result.kind !== "ready") return null
  if (!result.organization.superadmin) return <AdministrationState kind="forbidden" />

  return (
    <>
      <RememberRoute />
      <OrganizationForm organization={result.organization} />
      <DeleteOrganization orgSlug={result.organization.slug} />
    </>
  )
}
