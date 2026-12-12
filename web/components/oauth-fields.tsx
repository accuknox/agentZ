"use client"

import { usePathname } from "next/navigation"
import { useDebouncedValue } from "@/hooks/use-debounced-value"
import * as React from "react"
import { queryOptions, useQuery } from "@tanstack/react-query"
import { type FieldError as RHFFieldError, type UseFormRegisterReturn } from "react-hook-form"
import * as z from "zod"
import { X, TriangleAlert } from "lucide-react"
import { Alert, AlertAction, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { AccordionContent, AccordionItem, AccordionTrigger } from "@/components/ui/accordion"
import { Button } from "@/components/ui/button"
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Separator } from "@/components/ui/separator"
import { Textarea } from "@/components/ui/textarea"
import { httpsURL } from "@/lib/validation/https-url"

const oauthDiscoveryResponseSchema = z.object({
  oauth: z
    .object({
      issuer: z.string().optional(),
      authorization_endpoint: z.string().optional(),
      token_endpoint: z.string().optional(),
      registration_endpoint: z.string().optional(),
      resource: z.string().optional(),
      location: z
        .object({
          header: z
            .object({
              name: z.string().optional(),
              prefix: z.string().optional(),
            })
            .optional(),
        })
        .optional(),
    })
    .optional(),
  default_scopes: z.array(z.string()).optional(),
  supported_scopes: z.array(z.string()).optional(),
})
const oauthDiscoveryErrorSchema = z.object({
  message: z.string(),
})

export const oauthMetadataFields = [
  { name: "issuer", label: "Issuer", placeholder: "https://issuer.example.com" },
  {
    name: "authorization_endpoint",
    label: "Authorization endpoint",
    placeholder: "https://issuer.example.com/authorize",
  },
  {
    name: "token_endpoint",
    label: "Token endpoint",
    placeholder: "https://issuer.example.com/token",
  },
  {
    name: "registration_endpoint",
    label: "Registration endpoint",
    placeholder: "https://issuer.example.com/register",
  },
  { name: "resource", label: "Resource", placeholder: "https://example.com/" },
  { name: "scopes", label: "Scopes", placeholder: "openid", kind: "textarea" },
] as const
export function requiredOAuthMetadata(
  state: string | undefined,
  issuer?: string,
  authorization?: string,
  token?: string
) {
  const fields = ["issuer", "authorization_endpoint", "token_endpoint"] as const
  return fields.filter(
    (_, index) =>
      state === "manual" || (state === "success" && ![issuer, authorization, token][index]?.trim())
  )
}

export function useRequiredValidation<Field extends string>(
  fields: Field[],
  trigger: (fields: Field[]) => Promise<boolean>
) {
  const previous = React.useRef("")
  React.useEffect(() => {
    const key = fields.join("|")
    if (previous.current === key) return
    previous.current = key
    if (fields.length) void trigger(fields)
  }, [fields, trigger])
  return () => {
    previous.current = ""
  }
}
const discoveryURLSchema = httpsURL("OAuth server URL")
export function useOAuthDiscovery(
  kind: "mcp" | "secret",
  trimmedEndpointURL: string,
  enabled: boolean,
  validate: () => Promise<boolean>
) {
  const pathname = usePathname()
  const [dismissedDiscoveryWarningKey, setDismissedDiscoveryWarningKey] = React.useState<string>()
  const [discoveryURLOverride, setDiscoveryURLOverride] = React.useState<string>()
  const [hasTriggeredDiscovery, setHasTriggeredDiscovery] = React.useState(kind === "mcp")
  const debounced = useDebouncedValue(trimmedEndpointURL, 500)
  const discoveryURL = discoveryURLOverride ?? debounced
  const validEndpointURL = discoveryURLSchema.safeParse(trimmedEndpointURL).success
  const isCurrentDiscoveryTarget = discoveryURL === trimmedEndpointURL
  const active = enabled && hasTriggeredDiscovery && validEndpointURL
  const oauthQuery = useQuery(
    queryOptions({
      queryKey: [kind, "oauth-discovery", pathname, discoveryURL],
      enabled: active && isCurrentDiscoveryTarget,
      staleTime: kind === "mcp" ? 300_000 : 0,
      retry: kind === "mcp" ? false : undefined,
      queryFn: async ({ signal }) => {
        const endpointURL = discoveryURL
        const response = await fetch(
          kind === "mcp" ? "/mcps/oauth/discovery" : `${pathname}/oauth/discovery`,
          {
            method: "POST",
            headers: { "content-type": "application/json" },
            body: JSON.stringify({ endpointUrl: endpointURL }),
            signal,
          }
        )
        const payload = await response.json()
        if (!response.ok) {
          const fallback =
            kind === "mcp"
              ? "If the MCP server supports OAuth, enter its endpoints under Advanced."
              : "OAuth discovery failed."
          throw new Error(oauthDiscoveryErrorSchema.safeParse(payload).data?.message ?? fallback)
        }
        return { ...oauthDiscoveryResponseSchema.parse(payload), endpointURL }
      },
    })
  )
  const current = active && isCurrentDiscoveryTarget
  const fetching = oauthQuery.fetchStatus === "fetching"
  const isDiscoveryPendingForCurrentURL = active && (!isCurrentDiscoveryTarget || fetching)
  const success =
    current && oauthQuery.isSuccess && oauthQuery.data.endpointURL === trimmedEndpointURL
  const currentDiscoveryState = isDiscoveryPendingForCurrentURL
    ? "discovering"
    : current && oauthQuery.isError
      ? "manual"
      : success
        ? "success"
        : "idle"
  const discoveryIconState = !current
    ? "idle"
    : fetching
      ? "loading"
      : oauthQuery.isError
        ? "error"
        : success
          ? "success"
          : "idle"
  const message = current ? oauthQuery.error?.message : undefined
  const key = message && `${discoveryURL}:${message}`
  const discoveryWarningVisible =
    key && message && key !== dismissedDiscoveryWarningKey ? { key, message } : undefined
  async function refreshDiscovery() {
    if (!(await validate()) || !validEndpointURL) return
    setHasTriggeredDiscovery(true)
    if (discoveryURL === trimmedEndpointURL) {
      await oauthQuery.refetch()
      return
    }
    setDiscoveryURLOverride(trimmedEndpointURL)
  }
  function resetDiscovery() {
    setHasTriggeredDiscovery(kind === "mcp")
    setDismissedDiscoveryWarningKey(undefined)
    setDiscoveryURLOverride(undefined)
  }
  return {
    oauthQuery,
    validEndpointURL,
    isCurrentDiscoveryTarget,
    discoveryURLOverride,
    setDiscoveryURLOverride,
    discoveryWarningVisible,
    setDismissedDiscoveryWarningKey,
    currentDiscoveryState,
    discoveryIconState,
    isDiscoveryPendingForCurrentURL,
    refreshDiscovery,
    resetDiscovery,
  } as const
}
export function DiscoveryWarning({
  warning: discoveryWarningVisible,
  dismiss: setDismissedDiscoveryWarningKey,
}: {
  warning?: { key: string; message: string }
  dismiss: (key: string) => void
}) {
  return discoveryWarningVisible ? (
    <Alert variant="warning">
      <TriangleAlert aria-hidden="true" />
      <AlertTitle>Auto-discovery failed</AlertTitle>
      <AlertDescription>{discoveryWarningVisible.message}</AlertDescription>
      <AlertAction>
        <Button
          type="button"
          variant="ghost"
          size="icon-sm"
          onClick={() => {
            setDismissedDiscoveryWarningKey(discoveryWarningVisible.key)
          }}
          aria-label="Dismiss auto-discovery warning"
        >
          <X />
        </Button>
      </AlertAction>
    </Alert>
  ) : null
}
type Binding = { error?: RHFFieldError; registration: UseFormRegisterReturn }
type FieldConfig = { label: string; placeholder: string; kind?: string; required: boolean }
function OAuthField({
  registration,
  error,
  label,
  placeholder,
  required,
  kind,
  children,
}: { children?: React.ReactNode } & Binding & FieldConfig) {
  const id = React.useId()
  const props = {
    ...registration,
    id,
    "aria-invalid": !!error,
    "aria-required": required,
    "aria-describedby": error ? id + "-error" : undefined,
    placeholder,
  }
  return (
    <Field data-invalid={!!error}>
      <FieldLabel htmlFor={id} required={required}>
        {label}
      </FieldLabel>
      {kind === "textarea" ? (
        <Textarea
          rows={registration.name === "scopes" ? 8 : 3}
          className={registration.name === "scopes" ? "font-mono" : undefined}
          {...props}
        />
      ) : (
        <Input type={kind} {...props} />
      )}
      {children}
      {error && <FieldError id={id + "-error"} errors={[error]} />}
    </Field>
  )
}
export function OAuthFields({
  clientID,
  clientSecret,
  required,
  advanced,
  children,
  additionalScopes,
}: {
  clientID: Binding
  clientSecret: Binding
  required: boolean
  advanced: (FieldConfig & Binding)[]
  children?: React.ReactNode
  additionalScopes?: string[]
}) {
  return (
    <>
      <AccordionItem value="client-credentials" className="border-none">
        <AccordionTrigger className="py-4 hover:no-underline">
          <span>OAuth client credentials</span>
        </AccordionTrigger>
        <AccordionContent className="[&>div]:h-auto">
          <FieldGroup>
            <OAuthField
              {...clientID}
              label="Client ID"
              placeholder="Client ID"
              required={required}
            />
            <OAuthField
              {...clientSecret}
              label="Client secret"
              placeholder="Client secret"
              required={required}
              kind="password"
            />
            {children}
          </FieldGroup>
        </AccordionContent>
      </AccordionItem>
      <div className="-mx-4.25">
        <Separator />
      </div>
      <AccordionItem value="advanced" className="border-none">
        <AccordionTrigger className="py-4 hover:no-underline">
          <span>Advanced</span>
        </AccordionTrigger>
        <AccordionContent className="[&>div]:h-auto">
          <FieldGroup>
            {advanced.map((field) => (
              <OAuthField key={field.registration.name} {...field}>
                {field.registration.name === "oauth_scopes" && additionalScopes?.length ? (
                  <FieldDescription>
                    Additional allowed scopes: {additionalScopes.join(", ")}
                  </FieldDescription>
                ) : null}
              </OAuthField>
            ))}
          </FieldGroup>
        </AccordionContent>
      </AccordionItem>
    </>
  )
}
