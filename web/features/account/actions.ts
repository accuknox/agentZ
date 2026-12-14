"use server"

import "server-only"

import type { Route } from "next"
import { beginGitHubConnection, disconnectGitHub } from "@/lib/coding/github"
import { revalidatePath } from "next/cache"
import { headers } from "next/headers"
import { redirect } from "next/navigation"
import * as z from "zod"
import type { SocialProvider } from "@/lib/auth-messages"
import { getAuth } from "@/lib/auth"

const reauthenticationFormSchema = z.object({
  action: z.enum(["enable", "disable"], { error: "2FA action is invalid" }).catch("enable"),
})

async function reauthenticateWithProvider(
  provider: SocialProvider,
  formData: FormData
): Promise<never> {
  const requestHeaders = await headers()
  const auth = getAuth()
  const { action: manageAction } = reauthenticationFormSchema.parse(Object.fromEntries(formData))
  const callbackURL = `/settings/account?manage2fa=${manageAction}`
  const errorParams = new URLSearchParams()
  errorParams.set("error", "no_callback_url")
  errorParams.set("manage2fa", manageAction)
  errorParams.set("provider", provider)

  const result = await auth.api.signInSocial({
    body: {
      callbackURL,
      disableRedirect: true,
      errorCallbackURL: `/settings/account?manage2fa=${manageAction}&provider=${provider}`,
      provider,
    },
    headers: requestHeaders,
  })

  if (!result.url) {
    redirect(`/settings/account?${errorParams.toString()}`)
  }

  redirect(result.url as Route)
}

export async function reauthenticateWithGithub(formData: FormData): Promise<never> {
  return reauthenticateWithProvider("github", formData)
}

export async function reauthenticateWithGoogle(formData: FormData): Promise<never> {
  return reauthenticateWithProvider("google", formData)
}

export async function disconnectGitHubAction() {
  try {
    await disconnectGitHub()
  } catch {
    redirect("/settings/account?github=disconnect_failed")
  }
  revalidatePath("/settings/account")
  redirect("/settings/account")
}

export async function connectGitHubAction() {
  redirect(await beginGitHubConnection())
}
