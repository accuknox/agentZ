import { GitHubConnection, GitHubSection } from "@/features/account/github-connection"
import type { Metadata } from "next"
import { cache, Suspense, type ReactNode } from "react"
import * as z from "zod"
import { GitHubIcon, GoogleIcon } from "@/components/brand-icons"
import { Mail } from "lucide-react"
import { RequestError } from "@/components/request-error"
import { RestoredRoute } from "@/components/scope-transition"
import { AdministrationPageHeader } from "@/components/administration"
import { Skeleton } from "@/components/ui/skeleton"
import { headers } from "next/headers"
import { authErrorParamSchema, socialProviderSchema } from "@/lib/auth-params"
import { getAuth, getAuthSession, hasActiveMembership } from "@/lib/auth"
import { searchParamStringSchema } from "@/lib/search-params"
import { CreateOrganization } from "@/features/organizations/create-organization"
import { PasswordSettings } from "@/features/account/password-settings"
import { TwoFactorSettings } from "@/features/account/two-factor-settings"

export const metadata: Metadata = {
  title: "Account",
}

const accountSearchParamsSchema = z.object({
  error: authErrorParamSchema,
  manage2fa: searchParamStringSchema
    .pipe(z.enum(["disable", "enable"]).optional())
    .catch(undefined),
  provider: searchParamStringSchema.pipe(socialProviderSchema.optional()).catch(undefined),
})

const mailIcon = <Mail className="size-5 shrink-0" />

const signInMethods: Record<string, { label: string; icon: ReactNode }> = {
  credential: { label: "Email & Password", icon: mailIcon },
  github: { label: "GitHub", icon: <GitHubIcon className="size-5 shrink-0" /> },
  google: { label: "Google", icon: <GoogleIcon className="size-5 shrink-0" /> },
}

const listAccounts = cache(async () => {
  const auth = await getAuthSession()
  if (!auth) return []
  const { requestHeaders } = auth
  return getAuth().api.listUserAccounts({ headers: requestHeaders })
})

type Props = PageProps<"/settings/account">

export default function AccountPage({ searchParams }: Props) {
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-6">
      <RestoredRoute />
      <AdministrationPageHeader title="Account" />
      <Suspense fallback={null}>
        <OrganizationGate />
      </Suspense>
      <Suspense fallback={<MethodsSkeleton />}>
        <SignInMethods />
      </Suspense>
      <Suspense fallback={<GitHubSkeleton />}>
        <GitHubSettings searchParams={searchParams} />
      </Suspense>
      <Suspense fallback={<PasswordSkeleton />}>
        <PasswordGate />
      </Suspense>
      <Suspense fallback={<SecuritySkeleton />}>
        <AccountSecurity searchParams={searchParams} />
      </Suspense>
    </div>
  )
}

async function OrganizationGate() {
  const auth = await getAuthSession()
  if (!auth || (await hasActiveMembership(auth.session.user.id))) return null
  return <CreateOrganization />
}

async function SignInMethods() {
  const providers = new Set((await listAccounts()).map((account) => account.providerId))

  return (
    <section className="flex flex-col gap-4 px-4 md:px-6">
      <h2 className="text-lg font-semibold">Sign-in method</h2>
      <div className="flex flex-wrap gap-3">
        {[...providers].map((provider) => {
          const method = signInMethods[provider] ?? { label: provider, icon: mailIcon }
          return (
            <div
              key={provider}
              className="flex h-12 min-w-36 items-center gap-3 rounded-md border border-border bg-card px-4 text-sm font-medium text-card-foreground"
            >
              {method.icon}
              <span>{method.label}</span>
            </div>
          )
        })}
      </div>
    </section>
  )
}

async function GitHubSettings({ searchParams }: Pick<Props, "searchParams">) {
  if (!(await getAuthSession())) return null
  return <GitHubConnection searchParams={searchParams} />
}

async function PasswordGate() {
  const accounts = await listAccounts()
  return accounts.some((account) => account.providerId === "credential") ? (
    <PasswordSettings />
  ) : null
}

async function AccountSecurity({ searchParams }: Pick<Props, "searchParams">) {
  const parsed = accountSearchParamsSchema.safeParse(await searchParams)
  if (!parsed.success)
    return (
      <RequestError
        resetFilters
        title="Invalid account settings"
        description="Check the settings in this link and try again."
      />
    )
  const [session, accounts] = await Promise.all([
    getAuth().api.getSession({ headers: await headers(), query: { disableCookieCache: true } }),
    listAccounts(),
  ])
  if (!session) return null
  const social = accounts.some((account) => account.providerId === "credential")
    ? undefined
    : socialProviderSchema.safeParse(accounts[0]?.providerId).data

  return (
    <TwoFactorSettings
      email={session.user.email}
      enabled={session.user.twoFactorEnabled === true}
      intent={parsed.data.manage2fa}
      provider={parsed.data.provider ?? social ?? "credential"}
      routeError={parsed.data.error}
    />
  )
}

function MethodsSkeleton() {
  return (
    <section className="flex flex-col gap-4 px-4 md:px-6">
      <h2 className="text-lg font-semibold">Sign-in method</h2>
      <Skeleton className="h-12 w-44" />
    </section>
  )
}

function GitHubSkeleton() {
  return (
    <GitHubSection>
      <Skeleton className="h-8 w-34" />
    </GitHubSection>
  )
}

function PasswordSkeleton() {
  return (
    <section className="flex flex-col gap-4 px-4 md:px-6">
      <h2 className="text-lg font-semibold">Password</h2>
      <div className="flex w-full max-w-2xl flex-col gap-5">
        {[false, true, false].map((described, index) => (
          <div className="flex flex-col gap-2" key={index}>
            <Skeleton className="h-4.75 w-40" />
            <Skeleton className="h-8" />
            {described ? <Skeleton className="h-10.5 w-full max-w-md sm:h-5.25" /> : null}
          </div>
        ))}
        <Skeleton className="h-8 w-36" />
      </div>
    </section>
  )
}

function SecuritySkeleton() {
  return (
    <section className="flex flex-col gap-4 px-4 md:px-6">
      <h2 className="text-lg font-semibold">Two-Factor Authentication</h2>
      <div className="w-full max-w-2xl">
        <div className="flex min-h-20 items-center justify-between gap-4 py-3">
          <div className="flex min-w-0 flex-col gap-1">
            <Skeleton className="h-5 w-32" />
            <Skeleton className="h-5 w-72 max-w-full" />
          </div>
          <Skeleton className="h-[18.4px] w-8 shrink-0 rounded-full" />
        </div>
      </div>
    </section>
  )
}
