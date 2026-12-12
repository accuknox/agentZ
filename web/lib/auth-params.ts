import "server-only"

import * as z from "zod"
import { authErrorMessages, type AuthError, type SocialProvider } from "./auth-messages"
import { getEnv } from "./env"
import { searchParamStringSchema } from "./search-params"

const authErrorSchema = z.enum(Object.keys(authErrorMessages) as [AuthError, ...AuthError[]])

export const socialProviderSchema = z.enum(["github", "google"] satisfies SocialProvider[])

export const authErrorParamSchema = searchParamStringSchema.pipe(
  authErrorSchema.optional().catch("unknown")
)

export const authSearchParamsSchema = z.object({
  error: authErrorParamSchema,
  provider: searchParamStringSchema.pipe(socialProviderSchema.optional()).catch(undefined),
  returnTo: searchParamStringSchema,
})

export function socialProviders(): SocialProvider[] {
  const env = getEnv()
  const providers: SocialProvider[] = []

  if (env.GITHUB_CLIENT_ID) {
    providers.push("github")
  }
  if (env.GOOGLE_CLIENT_ID) {
    providers.push("google")
  }

  return providers
}
