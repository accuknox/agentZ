import * as z from "zod"
import { zLensApp } from "@/lib/gateway/client/zod.gen"
import type { DelegationModel, LensApp } from "@/lib/gateway/client"
import type { DelegationRequest } from "@/lib/delegation"
import type { oauthClients } from "@/db/auth-schema"

export const delegationScopes = [
  "openid",
  "profile",
  "email",
  "offline_access",
  "inference:use",
  "mcp:use",
]

/** apiKeyGrantType is the only grant of API key applications, so every OAuth flow rejects them. */
export const apiKeyGrantType = "urn:agentz:params:oauth:grant-type:api-key"

/** apiKeyExpiries are the lifetimes, in days, a member can choose for an API key. */
export const apiKeyExpiries = ["30", "90", "365", "never"] as const

/** applicationType reads the client type an application was registered with. */
export function applicationType(
  client: Pick<
    typeof oauthClients.$inferSelect,
    "tokenEndpointAuthMethod" | "applicationType" | "grantTypes"
  >
) {
  if (client.grantTypes?.includes(apiKeyGrantType)) return "api_key"
  if (client.tokenEndpointAuthMethod !== "none") return "confidential"
  return client.applicationType === "native" ? "native" : "browser"
}

export const externalAgentInput = z.object({
  name: z.string().trim().min(1, "Enter an agent name.").max(100, "Use 100 characters or fewer."),
  kind: zLensApp.shape.agent_kind.unwrap(),
})

/** Indicates when a grant is useless without a model: API keys, and Claude Code's managed model. */
export function delegationRequiresModel(
  kind: LensApp["agent_kind"],
  login: DelegationRequest["type"],
  scopes: readonly string[]
) {
  return (
    login === "api_key" ||
    (kind === "claude" &&
      login === "device_code" &&
      scopes.includes("inference:use") &&
      !scopes.includes("mcp:use"))
  )
}

/** APIKeyModel is what an API key holder needs to recognize and call a delegated model. */
export type APIKeyModel = ReturnType<typeof apiKeyModel>

export function apiKeyModel(model: DelegationModel, workspace: string) {
  return {
    id: model.id,
    name: model.model_display_name || model.model,
    provider: model.provider_display_name || model.provider,
    brand: model.model_info?.catalog_provider ?? "custom",
    kind: model.provider_kind,
    workspace,
  }
}

/** Returns a protocol, null if a generic OAuth client can use the model, or undefined if unsupported. */
export function delegationModelCompatibility(kind: LensApp["agent_kind"], model: DelegationModel) {
  const isClaudeClient = kind === "claude" || kind === "claude-desktop"
  if (model.provider_kind === "ClaudeSubscription" && !isClaudeClient) return
  if (!kind) return null
  const compatibility = model.api_compatibility ?? []
  if (kind !== "claude" && !model.model_info?.capabilities.tool_call) return
  if (kind === "claude-desktop" && !model.model.startsWith("claude-")) return
  if (isClaudeClient) {
    return compatibility.find((item) => item.api === "Messages" && item.support !== "unsupported")
  }
  if (kind === "codex" || kind === "chatgpt-desktop")
    return compatibility.find((item) => item.api === "Responses" && item.support === "native")
  const native = ["Responses", "Messages", "ChatCompletions"] as const
  for (const api of native) {
    const supported = compatibility.find((item) => item.api === api && item.support === "native")
    if (supported) return supported
  }
  for (const api of ["ChatCompletions", "Messages"] as const) {
    const supported = compatibility.find(
      (item) => item.api === api && item.support === "translated"
    )
    if (supported) return supported
  }
  return undefined
}

export const oauthApplicationInput = z
  .object({
    name: z
      .string()
      .trim()
      .min(1, "Enter an application name.")
      .max(100, "Use 100 characters or fewer."),
    type: z.enum(["confidential", "browser", "native", "api_key"]),
    loginMethods: z
      .array(z.enum(["authorization_code", "device_code"]))
      .default(["authorization_code"]),
    redirectUris: z
      .array(
        z
          .string()
          .refine(
            (uri) => !/[#*\\\p{Cc}\s]/u.test(uri) && !/^[a-z][a-z\d+.-]*:\/\/[^/?#]*@/i.test(uri),
            "Callback URLs must be exact and omit fragments, credentials, wildcards, and whitespace."
          )
          .pipe(z.url({ error: "Enter a valid callback URL." }))
      )
      .max(10, "Use at most 10 callback URLs."),
    authorizedOrigins: z
      .array(
        z
          .string()
          .refine(
            (value) => /^https?:\/\/[^/?#\\\s]+\/?$/i.test(value) && !/[\p{Cc}\s]/u.test(value),
            "Use an absolute HTTP(S) origin without a path, query, fragment, or whitespace."
          )
          .pipe(z.url({ protocol: /^https?$/ }))
          .transform((value, ctx) => {
            const url = new URL(value)
            if (
              value.includes("@") ||
              url.hostname.includes("*") ||
              (url.protocol === "http:" &&
                !/^http:\/\/(?:localhost|127\.0\.0\.1|\[::1\])(?::\d+)?\/?$/i.test(value))
            ) {
              ctx.addIssue({
                code: "custom",
                message:
                  "Use an HTTPS origin without a path, query, fragment, credentials, or wildcard. HTTP is allowed only for localhost, 127.0.0.1, or [::1].",
              })
              return z.NEVER
            }
            return url.origin
          })
      )
      .max(10, "Use at most 10 authorized origins.")
      .transform((origins) => [...new Set(origins)]),
    scopes: z
      .array(z.string().refine((scope) => delegationScopes.includes(scope), "Unsupported scope"))
      .min(1, "Select at least one scope."),
  })
  .superRefine((input, ctx) => {
    if (input.type === "api_key") {
      if (
        input.redirectUris.length ||
        input.authorizedOrigins.length ||
        input.scopes.join(" ") !== "inference:use"
      )
        ctx.addIssue({
          code: "custom",
          path: ["type"],
          message: "API key applications use inference only, without callbacks or origins.",
        })
      return
    }
    if (!input.loginMethods.length)
      ctx.addIssue({
        code: "custom",
        path: ["loginMethods"],
        message: "Select at least one login method.",
      })
    if (input.type !== "native" && input.loginMethods.includes("device_code"))
      ctx.addIssue({
        code: "custom",
        path: ["loginMethods"],
        message: "Device authorization requires a native public client.",
      })
    if (input.loginMethods.includes("authorization_code") && !input.redirectUris.length)
      ctx.addIssue({
        code: "custom",
        path: ["redirectUris"],
        message: "Browser login requires at least one callback URL.",
      })
    if (
      input.type === "browser" ? !input.authorizedOrigins.length : input.authorizedOrigins.length
    ) {
      ctx.addIssue({
        code: "custom",
        path: ["authorizedOrigins"],
        message:
          "Browser applications require 1–10 authorized origins. Other client types cannot register origins.",
      })
    }
    if (input.type !== "browser") return
    for (const uri of input.redirectUris) {
      if (
        /^http:/i.test(uri) &&
        (process.env.NODE_ENV !== "development" ||
          !/^http:\/\/(?:localhost|127\.0\.0\.1|\[::1\])(?::\d+)?(?:[/?]|$)/i.test(uri))
      ) {
        ctx.addIssue({
          code: "custom",
          path: ["redirectUris"],
          message:
            "HTTP browser callbacks are allowed only in development on localhost, 127.0.0.1, or [::1].",
        })
      }
    }
  })
