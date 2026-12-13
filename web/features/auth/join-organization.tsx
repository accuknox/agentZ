import { joinOrganization } from "@/features/auth/actions"
import Link from "next/link"
import { GitHubIcon, GoogleIcon } from "@/components/brand-icons"
import { ArrowLeft, CircleAlert, ShieldCheck } from "lucide-react"
import { StateIllustration } from "@/components/state-illustration"
import { notFound } from "next/navigation"
import { OrganizationAvatar } from "@/components/ui/avatar"
import { Button } from "@/components/ui/button"
import { FlowPage } from "@/features/auth/auth-page"
import { getJoinOrganization } from "@/data/organizations"
import { searchParamStringSchema } from "@/lib/search-params"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Skeleton } from "@/components/ui/skeleton"

export async function JoinOrganizationContent({
  params,
  searchParams,
}: PageProps<"/join/[orgSlug]">) {
  const { orgSlug } = await params
  const org = await getJoinOrganization({ slug: orgSlug })
  if (!org) notFound()
  const { googleAvailable, githubAvailable } = org
  const parsedSearchParams = await searchParams
  const error = searchParamStringSchema.parse(parsedSearchParams.error)

  let errorMessage: string | undefined
  switch (error) {
    case "access_denied":
      errorMessage = "Sign-in was cancelled. Choose an account when you're ready."
      break
    case "state_mismatch":
    case "state_not_found":
    case "state_invalid":
      errorMessage = "This sign-in attempt expired. Start again."
      break
    case "unable_to_get_user_info":
      errorMessage = "This account is not eligible to join this Organisation."
      break
    case "membership_limit":
      errorMessage = "This Organisation has reached its Member limit."
      break
    case "membership_disabled":
      errorMessage =
        "Your Membership is disabled. Contact an Organisation administrator before joining."
      break
    case "provider_unavailable":
    case "oauth_provider_not_found":
      errorMessage = "This sign-in provider is temporarily unavailable."
      break
    case undefined:
      break
    default:
      errorMessage = "We couldn't complete your request. Try again."
  }

  const available = googleAvailable || githubAvailable

  return (
    <FlowPage>
      <StateIllustration badge="+" className="mt-10">
        <OrganizationAvatar
          className="relative size-20 rotate-6 bg-background text-2xl shadow-sm ring-1 ring-border"
          logo={org.logo}
          name={org.name}
        />
      </StateIllustration>
      <p className="mt-8 text-sm font-semibold text-primary">Organisation invitation</p>
      <h1 className="mt-2 text-3xl font-semibold tracking-tight text-balance">Join {org.name}</h1>
      <p className="mt-4 max-w-sm leading-6 text-balance text-muted-foreground">
        Choose an account to verify your eligibility. We grant access only after the check succeeds.
      </p>

      {errorMessage ? (
        <Alert variant="destructive" className="mt-6">
          <CircleAlert aria-hidden="true" />
          <AlertDescription>
            <p>{errorMessage}</p>
          </AlertDescription>
        </Alert>
      ) : null}

      {available ? (
        <div className="mt-8 flex w-full flex-col gap-3">
          {googleAvailable ? (
            <form action={joinOrganization.bind(null, org.id, "google")}>
              <Button className="h-10 w-full gap-3" type="submit" variant="outline">
                <GoogleIcon aria-hidden="true" className="size-4.5" />
                Continue with Google
              </Button>
            </form>
          ) : null}
          {githubAvailable ? (
            <form action={joinOrganization.bind(null, org.id, "github")}>
              <Button className="h-10 w-full gap-3" type="submit" variant="outline">
                <GitHubIcon aria-hidden="true" className="size-4.5" />
                Continue with GitHub
              </Button>
            </form>
          ) : null}
          <p className="mt-1 flex items-center justify-center gap-1.5 text-xs text-muted-foreground">
            <ShieldCheck aria-hidden="true" className="size-3.5" />
            You will choose an account again before joining.
          </p>
        </div>
      ) : (
        <div className="mt-8 w-full rounded-xl border px-4 py-4 text-sm">
          <p className="font-medium">Social sign up is not available</p>
          <p className="mt-1 text-muted-foreground">
            Ask an Organisation administrator for another way to join.
          </p>
        </div>
      )}

      <Button asChild className="mt-3" variant="ghost">
        <Link href="/signin">
          <ArrowLeft aria-hidden="true" data-icon="inline-start" />
          Return to sign in
        </Link>
      </Button>
    </FlowPage>
  )
}

export function JoinOrganizationSkeleton() {
  return (
    <FlowPage>
      <StateIllustration badge="+" className="mt-10">
        <Skeleton className="relative size-20 rotate-6 rounded-full" />
      </StateIllustration>
      <div
        aria-label="Loading organisation invitation"
        className="flex w-full flex-col items-center"
        role="status"
      >
        <Skeleton className="mt-8 h-5 w-44" />
        <Skeleton className="mt-2 h-9 w-64 max-w-full" />
        <Skeleton className="mt-4 h-12 w-80 max-w-full" />
        <div className="mt-8 flex w-full flex-col gap-3">
          <Skeleton className="h-10 w-full" />
          <Skeleton className="mx-auto mt-1 h-4 w-72 max-w-full" />
        </div>
        <Skeleton className="mt-3 h-8 w-40" />
      </div>
    </FlowPage>
  )
}
