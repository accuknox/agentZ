import type { Route } from "next"
import Link from "next/link"
import { GitHubDark, GitHubLight, Google } from "@ridemountainpig/svgl-react"
import { eq } from "drizzle-orm"
import { ArrowLeft, CircleAlert, ShieldCheck } from "lucide-react"
import { StateIllustration } from "@/components/state-illustration"
import { headers } from "next/headers"
import { notFound, redirect } from "next/navigation"
import { Suspense } from "react"
import * as z from "zod"
import { OrganizationAvatar } from "@/components/ui/avatar"
import { Button } from "@/components/ui/button"
import { FlowPage, InvitationSkeleton } from "@/components/auth/auth-page"
import { getDB, schema } from "@/db"
import { getAuth } from "@/lib/auth"
import { getEnv } from "@/lib/env"
import { searchParamStringSchema } from "@/lib/search-params"
import { Alert, AlertDescription } from "@/components/ui/alert"

export const metadata = { title: "Join organisation" }

const providerSchema = z.enum(["github", "google"])

type Props = PageProps<"/join/[orgSlug]">

export default function JoinOrganizationPage(props: Props) {
  return (
    <Suspense fallback={<InvitationSkeleton />}>
      <JoinOrganizationContent {...props} />
    </Suspense>
  )
}

async function JoinOrganizationContent({ params, searchParams }: Props) {
  const { orgSlug } = await params
  const db = getDB()
  const [organization] = await db
    .select({
      id: schema.organizations.id,
      logo: schema.organizations.logo,
      name: schema.organizations.name,
      slug: schema.organizations.slug,
    })
    .from(schema.organizations)
    .where(eq(schema.organizations.slug, orgSlug))
    .limit(1)
  if (!organization) {
    notFound()
  }
  const org = organization

  const [policy, googleRules, githubRules] = await Promise.all([
    db
      .select({
        enabled: schema.socialAdmissionPolicies.enabled,
        githubEnabled: schema.socialAdmissionPolicies.githubEnabled,
        googleEnabled: schema.socialAdmissionPolicies.googleEnabled,
      })
      .from(schema.socialAdmissionPolicies)
      .where(eq(schema.socialAdmissionPolicies.organizationId, org.id))
      .limit(1),
    db.$count(
      schema.socialAdmissionGoogleDomains,
      eq(schema.socialAdmissionGoogleDomains.organizationId, org.id)
    ),
    db.$count(
      schema.socialAdmissionGithubRules,
      eq(schema.socialAdmissionGithubRules.organizationId, org.id)
    ),
  ])
  const env = getEnv()
  const googleAvailable =
    policy[0]?.enabled === true &&
    policy[0].googleEnabled &&
    googleRules > 0 &&
    env.GOOGLE_CLIENT_ID !== undefined
  const githubAvailable =
    policy[0]?.enabled === true &&
    policy[0].githubEnabled &&
    githubRules > 0 &&
    env.GITHUB_CLIENT_ID !== undefined
  const parsedSearchParams = await searchParams
  const error = searchParamStringSchema.parse(parsedSearchParams.error)

  async function joinOrganization(input: string) {
    "use server"

    const provider = providerSchema.parse(input)
    const db = getDB()
    const [policy, rules] = await Promise.all([
      db
        .select({
          enabled: schema.socialAdmissionPolicies.enabled,
          githubEnabled: schema.socialAdmissionPolicies.githubEnabled,
          googleEnabled: schema.socialAdmissionPolicies.googleEnabled,
        })
        .from(schema.socialAdmissionPolicies)
        .where(eq(schema.socialAdmissionPolicies.organizationId, org.id))
        .limit(1),
      provider === "google"
        ? db.$count(
            schema.socialAdmissionGoogleDomains,
            eq(schema.socialAdmissionGoogleDomains.organizationId, org.id)
          )
        : db.$count(
            schema.socialAdmissionGithubRules,
            eq(schema.socialAdmissionGithubRules.organizationId, org.id)
          ),
    ])
    const env = getEnv()
    const available =
      policy[0]?.enabled === true &&
      rules > 0 &&
      (provider === "google"
        ? policy[0].googleEnabled && env.GOOGLE_CLIENT_ID !== undefined
        : policy[0].githubEnabled && env.GITHUB_CLIENT_ID !== undefined)
    if (!available) {
      redirect(`/join/${org.slug}?error=provider_unavailable` as Route)
    }

    const result = await getAuth()
      .api.signInSocial({
        body: {
          additionalData: {
            agentzEnrollment: "social",
            organizationId: org.id,
            provider,
          },
          callbackURL: `/orgs/${org.slug}`,
          disableRedirect: true,
          errorCallbackURL: `/join/${org.slug}`,
          provider,
          requestSignUp: true,
        },
        headers: await headers(),
      })
      .catch((error: unknown) => {
        console.error("social admission OAuth initiation failed", error)
        return undefined
      })
    if (!result?.url) {
      redirect(`/join/${org.slug}?error=provider_unavailable` as Route)
    }

    redirect(result.url as Route)
  }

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
            <form action={joinOrganization.bind(null, "google")}>
              <Button className="h-10 w-full gap-3" type="submit" variant="outline">
                <Google aria-hidden="true" className="size-4.5" />
                Continue with Google
              </Button>
            </form>
          ) : null}
          {githubAvailable ? (
            <form action={joinOrganization.bind(null, "github")}>
              <Button className="h-10 w-full gap-3" type="submit" variant="outline">
                <GitHubLight aria-hidden="true" className="size-4.5 dark:hidden" />
                <GitHubDark aria-hidden="true" className="hidden size-4.5 dark:block" />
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
