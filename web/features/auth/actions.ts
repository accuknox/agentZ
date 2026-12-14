"use server"

import "server-only"

import { getJoinOrganization } from "@/data/organizations"
import type { Route } from "next"
import { headers } from "next/headers"
import { redirect } from "next/navigation"
import * as z from "zod"
import type { SocialProvider } from "@/lib/auth-messages"
import { getAuth } from "@/lib/auth"
import { signInReturnTo, signInURL } from "@/lib/sign-in-redirect"

const providerSignInFormSchema = z.object({
  oauth_query: z.string().optional(),
  returnTo: z.string({ error: "Return URL must be text" }).optional().catch(undefined),
  authPath: z
    .enum(["/signin", "/signup"], { error: "Authentication path is invalid" })
    .catch("/signin"),
})

async function signInWithProvider(provider: SocialProvider, formData: FormData): Promise<never> {
  const requestHeaders = await headers()
  const auth = getAuth()
  const parsed = providerSignInFormSchema.parse(Object.fromEntries(formData))
  const returnTo = signInReturnTo(parsed.returnTo)
  const authPath = parsed.authPath
  const errorParams = new URLSearchParams(parsed.oauth_query)
  errorParams.set("provider", provider)
  if (returnTo) {
    errorParams.set("returnTo", returnTo)
  }
  const errorCallbackURL = `${authPath}?${errorParams.toString()}`
  const result = await auth.api.signInSocial({
    body: {
      additionalData: {
        // Social authentication creates an account when none exists, regardless
        // of whether the user entered through the sign-in or sign-up page.
        agentzEnrollment: "direct",
        ...(parsed.oauth_query && { agentzOAuthQuery: parsed.oauth_query }),
      },
      callbackURL: returnTo ?? "/",
      disableRedirect: true,
      errorCallbackURL,
      provider,
      ...(parsed.oauth_query && { oauth_query: parsed.oauth_query }),
      requestSignUp: true,
    },
    headers: requestHeaders,
  })

  if (!result.url) {
    if (authPath === "/signup") {
      errorParams.set("error", "no_callback_url")
      redirect(`${authPath}?${errorParams.toString()}`)
    }

    redirect(
      signInURL({ error: "no_callback_url", provider, returnTo, oauthQuery: parsed.oauth_query })
    )
  }

  redirect(result.url as Route)
}

export async function signInWithGithub(formData: FormData): Promise<never> {
  return signInWithProvider("github", formData)
}

export async function signInWithGoogle(formData: FormData): Promise<never> {
  return signInWithProvider("google", formData)
}

const providerSchema = z.enum(["github", "google"])

export async function joinOrganization(organizationId: string, input: string) {
  const id = z.string().min(1).parse(organizationId)
  const provider = providerSchema.parse(input)
  const org = await getJoinOrganization({ id })
  if (!org) redirect("/signin")
  const available = provider === "google" ? org.googleAvailable : org.githubAvailable
  if (!available) {
    redirect(`/join/${org.slug}?error=provider_unavailable` as Route)
  }

  const result = await getAuth()
    .api.signInSocial({
      body: {
        additionalData: {
          agentzEnrollment: "social",
          organizationId: id,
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
