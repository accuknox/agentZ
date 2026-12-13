import type { Metadata } from "next"
import { headers } from "next/headers"
import { redirect } from "next/navigation"
import { AuthFormSkeleton, AuthPage } from "@/features/auth/auth-page"
import { Skeleton } from "@/components/ui/skeleton"
import { AuthorizationState } from "@/features/auth/authorization-state"
import { authPageParameters, getAuth } from "@/lib/auth"
import { signInReturnTo } from "@/lib/sign-in-redirect"
import { TwoFactorChallenge } from "@/features/auth/two-factor-challenge"

export const metadata: Metadata = {
  title: "Verify Sign In",
}

export default function TwoFactorPage({ searchParams }: PageProps<"/signin/two-factor">) {
  return (
    <AuthPage
      fallback={
        <AuthFormSkeleton label="Loading verification">
          <div className="flex flex-col gap-5">
            <Skeleton className="h-9 rounded-lg" />
            <div className="flex flex-col gap-2">
              <Skeleton className="h-4.75 w-24" />
              <div className="flex gap-1.5">
                {Array.from({ length: 6 }, (_, index) => (
                  <Skeleton className="h-8 flex-1 rounded-lg" key={index} />
                ))}
              </div>
            </div>
            <div className="flex items-center gap-2">
              <Skeleton className="size-4 rounded-xs" />
              <Skeleton className="h-4.75 w-56" />
            </div>
            <div className="flex flex-col gap-3">
              <Skeleton className="h-9" />
              <Skeleton className="h-8" />
            </div>
          </div>
        </AuthFormSkeleton>
      }
    >
      <TwoFactorGate searchParams={searchParams} />
    </AuthPage>
  )
}

async function TwoFactorGate({
  searchParams,
}: Pick<PageProps<"/signin/two-factor">, "searchParams">) {
  const requestHeaders = await headers()
  const auth = getAuth()
  const params = await authPageParameters(await searchParams)
  const { oauthQuery } = params
  if (params.expired)
    return (
      <AuthorizationState
        title="This connection request expired"
        description="Return to the app you were connecting and reattempt sign in."
      />
    )
  const returnTo = signInReturnTo(params.returnTo) ?? "/"
  const session = await auth.api.getSession({
    headers: requestHeaders,
  })

  if (session && !oauthQuery) {
    redirect(returnTo)
  }

  return <TwoFactorChallenge returnTo={returnTo} oauth={!!oauthQuery} />
}
