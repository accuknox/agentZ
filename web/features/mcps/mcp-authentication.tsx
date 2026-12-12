import { CopyButton } from "@/components/interior/copy-button"
import { OAuthFields, oauthMetadataFields, requiredOAuthMetadata } from "@/components/oauth-fields"
import {
  Accordion,
  AccordionContent,
  AccordionItem,
  AccordionTrigger,
} from "@/components/ui/accordion"
import { Button } from "@/components/ui/button"
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { InputGroup, InputGroupAddon, InputGroupInput } from "@/components/ui/input-group"
import { Textarea } from "@/components/ui/textarea"
import { type McpFormInput, type McpFormValues } from "@/lib/validation/mcp"
import { Trash2 } from "lucide-react"
import * as React from "react"
import { useFieldArray, useFormContext, useWatch, type Control } from "react-hook-form"

const clientCredentialsAccordionItem = "client-credentials"
const advancedAccordionItem = "advanced"
export const oauthAdvancedFields = [
  ...oauthMetadataFields.map((field) => ({
    ...field,
    name: `oauth_${field.name}` as const,
    placeholder:
      field.name === "scopes"
        ? "scope:read\nscope:write"
        : field.name === "resource"
          ? "https://example.com/mcp"
          : field.placeholder,
  })),
  {
    name: "oauth_location_header_name",
    label: "Bearer token header name",
    placeholder: "Authorization",
  },
  {
    name: "oauth_location_header_prefix",
    label: "Bearer token prefix",
    placeholder: "Bearer",
  },
] as const
export type OauthAdvancedFieldName = (typeof oauthAdvancedFields)[number]["name"]

export function useAuthRequirements(
  control: Control<McpFormInput, undefined, McpFormValues>,
  authMode: McpFormInput["auth_mode"],
  oauthDiscoveryState: McpFormInput["oauth_discovery_state"]
) {
  const oauthFields = useWatch({
    control,
    name: [
      "oauth_client_id",
      "oauth_client_secret",
      "oauth_registration_endpoint",
      "oauth_issuer",
      "oauth_authorization_endpoint",
      "oauth_token_endpoint",
    ] as const,
  })
  const [
    oauthClientID = "",
    oauthClientSecret = "",
    oauthRegistrationEndpoint = "",
    oauthIssuer = "",
    oauthAuthorizationEndpoint = "",
    oauthTokenEndpoint = "",
  ] = oauthFields
  const oauthClientCredentialsRequired =
    Boolean(oauthClientID?.trim()) ||
    Boolean(oauthClientSecret?.trim()) ||
    (authMode === "oauth" &&
      oauthDiscoveryState === "success" &&
      !oauthRegistrationEndpoint?.trim())
  const oauthAdvancedRequiredFields = React.useMemo(
    () =>
      new Set<OauthAdvancedFieldName>(
        requiredOAuthMetadata(
          authMode === "oauth" ? oauthDiscoveryState : undefined,
          oauthIssuer,
          oauthAuthorizationEndpoint,
          oauthTokenEndpoint
        ).map((field) => `oauth_${field}` as const)
      ),
    [authMode, oauthAuthorizationEndpoint, oauthDiscoveryState, oauthIssuer, oauthTokenEndpoint]
  )
  const requiredConditionalFields = React.useMemo(
    () => [
      ...(oauthClientCredentialsRequired
        ? (["oauth_client_id", "oauth_client_secret"] as const)
        : []),
      ...oauthAdvancedRequiredFields,
    ],
    [oauthAdvancedRequiredFields, oauthClientCredentialsRequired]
  )

  return { oauthClientCredentialsRequired, oauthAdvancedRequiredFields, requiredConditionalFields }
}

export function McpAuthentication({
  authMode,
  oauthCallbackURL,
  oauthClientCredentialsRequired,
  oauthAdvancedRequiredFields,
  discoveryWarningVisible,
  discoveredAdditionalScopes,
}: {
  authMode: McpFormInput["auth_mode"]
  oauthCallbackURL: string
  oauthClientCredentialsRequired: boolean
  oauthAdvancedRequiredFields: ReadonlySet<OauthAdvancedFieldName>
  discoveryWarningVisible: boolean
  discoveredAdditionalScopes?: string[]
}) {
  const form = useFormContext<McpFormInput, undefined, McpFormValues>()
  const { errors } = form.formState
  const [userExpandedAccordions, setUserExpandedAccordions] = React.useState<string[]>([])
  const hasOAuthClientCredentialsAttention =
    authMode === "oauth" &&
    (oauthClientCredentialsRequired ||
      Boolean(errors.oauth_client_id) ||
      Boolean(errors.oauth_client_secret))
  const hasOAuthAdvancedAttention =
    authMode === "oauth" &&
    (oauthAdvancedRequiredFields.size > 0 ||
      Boolean(discoveryWarningVisible) ||
      oauthAdvancedFields.some((field) => Boolean(errors[field.name])))
  const previousAttention = React.useRef<string[]>([])
  React.useEffect(() => {
    const attention = [
      ...(hasOAuthClientCredentialsAttention ? [clientCredentialsAccordionItem] : []),
      ...(hasOAuthAdvancedAttention ? [advancedAccordionItem] : []),
    ]
    const added = attention.filter((item) => !previousAttention.current.includes(item))
    previousAttention.current = attention
    if (added.length) setUserExpandedAccordions((current) => [...new Set([...current, ...added])])
  }, [hasOAuthAdvancedAttention, hasOAuthClientCredentialsAttention])

  return (
    <>
      {authMode !== "oauth" && (
        <Field data-invalid={Boolean(errors.bearer_token)}>
          <FieldLabel htmlFor="mcp-bearer-token" required>
            Token
          </FieldLabel>
          <Input
            id="mcp-bearer-token"
            type="password"
            placeholder="API key or personal access token"
            aria-invalid={Boolean(errors.bearer_token)}
            aria-required="true"
            {...form.register("bearer_token")}
            aria-describedby="mcp-bearer-token-error"
          />
          {errors.bearer_token ? (
            <FieldError errors={[errors.bearer_token]} id="mcp-bearer-token-error" />
          ) : null}
        </Field>
      )}
      <Accordion
        type="multiple"
        className="rounded-lg border px-4"
        value={userExpandedAccordions}
        onValueChange={setUserExpandedAccordions}
      >
        {authMode === "oauth" ? (
          <OAuthFields
            clientID={{
              registration: form.register("oauth_client_id"),
              error: errors.oauth_client_id,
            }}
            clientSecret={{
              registration: form.register("oauth_client_secret"),
              error: errors.oauth_client_secret,
            }}
            required={oauthClientCredentialsRequired}
            additionalScopes={discoveredAdditionalScopes}
            advanced={oauthAdvancedFields.map((field) => ({
              ...field,
              registration: form.register(field.name),
              error: errors[field.name],
              required: oauthAdvancedRequiredFields.has(field.name),
            }))}
          >
            <Field>
              <FieldLabel>OAuth callback URL</FieldLabel>
              <InputGroup>
                <InputGroupInput readOnly value={oauthCallbackURL} />
                <InputGroupAddon align="inline-end">
                  <CopyButton content={oauthCallbackURL} label="Copy OAuth callback URL" />
                </InputGroupAddon>
              </InputGroup>
              <FieldDescription>
                Register this redirect URI with your OAuth provider when creating the client ID and
                secret.
              </FieldDescription>
            </Field>
          </OAuthFields>
        ) : (
          <AccordionItem value={advancedAccordionItem} className="border-none">
            <AccordionTrigger className="py-4 hover:no-underline">
              <span>Advanced</span>
            </AccordionTrigger>
            <AccordionContent className="[&>div]:h-auto" style={{ animation: "none" }}>
              <FieldGroup>
                <Field data-invalid={Boolean(errors.bearer_location_header_name)}>
                  <FieldLabel>Bearer token header name</FieldLabel>
                  <Input
                    placeholder="Authorization"
                    aria-invalid={Boolean(errors.bearer_location_header_name)}
                    {...form.register("bearer_location_header_name")}
                  />
                  {errors.bearer_location_header_name ? (
                    <FieldError errors={[errors.bearer_location_header_name]} />
                  ) : null}
                </Field>
                <Field data-invalid={Boolean(errors.bearer_location_header_prefix)}>
                  <FieldLabel>Bearer token prefix</FieldLabel>
                  <Input
                    placeholder="Bearer"
                    aria-invalid={Boolean(errors.bearer_location_header_prefix)}
                    {...form.register("bearer_location_header_prefix")}
                  />
                  {errors.bearer_location_header_prefix ? (
                    <FieldError errors={[errors.bearer_location_header_prefix]} />
                  ) : null}
                </Field>
              </FieldGroup>
            </AccordionContent>
          </AccordionItem>
        )}
      </Accordion>
    </>
  )
}

export function ExtraHeaders() {
  const form = useFormContext<McpFormInput, undefined, McpFormValues>()
  const { errors } = form.formState
  const headerFields = useFieldArray({
    control: form.control,
    name: "extra_headers",
  })
  return (
    <Field>
      <FieldLabel>Extra headers</FieldLabel>
      <div className="flex flex-col gap-4">
        {headerFields.fields.map((item, index) => (
          <div key={item.id} className="flex items-start gap-4">
            <Field className="flex-1" data-invalid={Boolean(errors.extra_headers?.[index]?.key)}>
              <Input
                placeholder={`Key ${index + 1}`}
                aria-invalid={Boolean(errors.extra_headers?.[index]?.key)}
                {...form.register(`extra_headers.${index}.key`)}
              />
              {errors.extra_headers?.[index]?.key ? (
                <FieldError errors={[errors.extra_headers[index].key]} />
              ) : null}
            </Field>
            <Field className="flex-1" data-invalid={Boolean(errors.extra_headers?.[index]?.value)}>
              <Textarea
                rows={2}
                placeholder={`Value ${index + 1}`}
                aria-invalid={Boolean(errors.extra_headers?.[index]?.value)}
                {...form.register(`extra_headers.${index}.value`)}
              />
              {errors.extra_headers?.[index]?.value ? (
                <FieldError errors={[errors.extra_headers[index].value]} />
              ) : null}
            </Field>
            <Button
              type="button"
              variant="destructive"
              size="icon"
              className="mt-1"
              onClick={() => {
                headerFields.remove(index)
              }}
            >
              <Trash2 />
            </Button>
          </div>
        ))}
        <Button
          type="button"
          variant="outline"
          className="w-fit"
          onClick={() => {
            headerFields.append({ key: "", value: "" })
          }}
        >
          + Add
        </Button>
      </div>
    </Field>
  )
}
