import type { Metadata } from "next"
import { headers } from "next/headers"
import { redirect } from "next/navigation"
import { signInWithGithub, signInWithGoogle } from "@/features/auth/actions"
import { SignUpForm } from "@/features/auth/sign-up-form"
import { AuthFieldSkeleton, AuthFormSkeleton, AuthPage } from "@/features/auth/auth-page"
import { Skeleton } from "@/components/ui/skeleton"
import { AuthorizationState } from "@/features/auth/authorization-state"
import { authPageParameters, getAuth } from "@/lib/auth"
import { getEnv } from "@/lib/env"
import { signInReturnTo, signInURL } from "@/lib/sign-in-redirect"
import type { SocialProvider } from "@/lib/auth-messages"
import { socialProviders } from "@/lib/auth-params"

export const metadata: Metadata = {
  title: "Sign Up",
}

const providerActions = {
  github: signInWithGithub,
  google: signInWithGoogle,
} satisfies Record<SocialProvider, (formData: FormData) => Promise<never>>

export default function SignUpPage({ searchParams }: PageProps<"/signup">) {
  return (
    <AuthPage
      fallback={
        <AuthFormSkeleton label="Loading sign-up">
          <div className="flex flex-col gap-5">
            <AuthFieldSkeleton />
            <AuthFieldSkeleton />
            <AuthFieldSkeleton described />
            <AuthFieldSkeleton />
            <Skeleton className="h-9" />
          </div>
          <Skeleton className="mx-auto h-5 w-52" />
        </AuthFormSkeleton>
      }
    >
      <SignUpGate searchParams={searchParams} />
    </AuthPage>
  )
}

async function SignUpGate({ searchParams }: Pick<PageProps<"/signup">, "searchParams">) {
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
  const returnTo = signInReturnTo(params.returnTo)
  const session = await auth.api.getSession({
    headers: requestHeaders,
  })
  if (session) {
    if (oauthQuery) redirect(`/api/auth/oauth2/authorize?${oauthQuery}`)
    redirect(returnTo ?? "/")
  }

  if (!getEnv().ENABLE_EMAIL_PASSWORD_AUTH) {
    redirect(signInURL({ error: params.error, provider: params.provider, returnTo, oauthQuery }))
  }

  return (
    <SignUpForm
      key={`${params.error ?? ""}:${params.provider ?? ""}:${returnTo ?? ""}:${oauthQuery ?? ""}`}
      actions={providerActions}
      providers={socialProviders()}
      routeError={params.error}
      routeProvider={params.provider}
      returnTo={returnTo}
      oauthQuery={oauthQuery}
    />
  )
}
