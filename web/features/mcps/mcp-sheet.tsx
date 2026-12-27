"use client"

import { useUnsupported } from "@/components/cluster-features"
import { LoadingButton } from "@/components/interior/loading-button"
import { DiscoveryWarning, useRequiredValidation } from "@/components/oauth-fields"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { ButtonGroup } from "@/components/ui/button-group"
import { Field, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import {
  Sheet,
  SheetBody,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/sheet"
import { DisabledReason } from "@/components/ui/tooltip"
import {
  startMcpSignInAction,
  type McpResult,
  type McpSignInSettings,
} from "@/features/mcps/actions"
import type { Error as GatewayError } from "@/lib/gateway/client"
import { useSealedSubmission } from "@/features/credentials/use-sealed-submission"
import { useProviderSignIn } from "@/features/credentials/use-provider-sign-in"
import type { GatewayScope } from "@/lib/gateway/call"
import { useOAuthPopup } from "@/lib/use-oauth-popup"
import {
  defaultMcpAuthLocation,
  mcpFormSchema,
  type McpFormInput,
  type McpFormValues,
} from "@/lib/validation/mcp"
import { zodResolver } from "@hookform/resolvers/zod"
import { CircleAlert, Save } from "lucide-react"
import { useRouter } from "next/navigation"
import * as React from "react"
import {
  Controller,
  FormProvider,
  useForm,
  useWatch,
  type FieldPath,
  type UseFormReturn,
} from "react-hook-form"
import { toast } from "sonner"
import { ExtraHeaders, McpAuthentication, useAuthRequirements } from "./mcp-authentication"
import { conditionalFormFields, useMcpDiscovery } from "./mcp-discovery"
import { credentialDestination, type McpSealing, type McpServerSettings } from "./sealing"
import { ServerURLField } from "./server-url-field"

type SubmitMcpAction = (operation: string, action: McpFormInput) => Promise<McpResult>

const defaultFormValues: McpFormInput = {
  name: "",
  endpoint_url: "",
  endpoint_timeout: undefined,
  extra_headers: [],
  auth_mode: "oauth",
  oauth_discovery_state: "idle",
  bearer_token: "",
  oauth_scopes: "",
  oauth_client_id: "",
  oauth_client_secret: "",
  oauth_issuer: "",
  oauth_authorization_endpoint: "",
  oauth_token_endpoint: "",
  oauth_registration_endpoint: "",
  oauth_resource: "",
  oauth_location_header_name: "Authorization",
  oauth_location_header_prefix: "Bearer",
  bearer_location_header_name: "Authorization",
  bearer_location_header_prefix: "Bearer",
}

const authModes = [
  { value: "oauth", label: "OAuth" },
  { value: "bearer", label: "Bearer token" },
  { value: "none", label: "None" },
] as const satisfies { value: McpFormInput["auth_mode"]; label: string }[]

const serverErrorFields = [
  "name",
  "endpoint_url",
  "bearer_token",
  ...conditionalFormFields,
] as const
type ServerErrorField = (typeof serverErrorFields)[number]
function isServerErrorField(value: string): value is ServerErrorField {
  return serverErrorFields.some((field) => field === value)
}
function applyServerErrors(
  setError: UseFormReturn<McpFormInput, undefined, McpFormValues>["setError"],
  { errors: fields }: GatewayError
) {
  if (!fields) return
  const messages = new Map<FieldPath<McpFormInput>, string[]>()
  for (const error of fields) {
    // Admission rejects the stored URL under the resource's field path.
    if (error.field === "endpoint.url") {
      messages.set("endpoint_url", [...(messages.get("endpoint_url") ?? []), error.message])
      continue
    }
    if (isServerErrorField(error.field)) {
      messages.set(error.field, [...(messages.get(error.field) ?? []), error.message])
      continue
    }
    const [, index, key] = /^extra_headers\.(\d+)\.(key|value)$/.exec(error.field) ?? []
    if (key !== "key" && key !== "value") continue
    const field = `extra_headers.${Number(index)}.${key}` as const
    messages.set(field, [...(messages.get(field) ?? []), error.message])
  }
  for (const [field, errors] of messages) {
    setError(field, { type: "server", message: errors[0], types: { server: errors } })
  }
}

function serverSettings(values: McpFormValues): McpServerSettings {
  const { bearer_location_header_name: name, bearer_location_header_prefix: prefix } = values
  return {
    name: values.name,
    endpoint: {
      url: values.endpoint_url,
      timeout: values.endpoint_timeout,
      insecure_skip_verify: false,
      headers: Object.fromEntries(values.extra_headers.map(({ key, value }) => [key, value])),
    },
    location: name
      ? { header: { name, ...(prefix !== undefined && { prefix }) } }
      : defaultMcpAuthLocation,
  }
}

function signInSettings(values: McpFormValues): McpSignInSettings {
  const { endpoint, name } = serverSettings(values)
  const { oauth_location_header_name: header, oauth_location_header_prefix: prefix } = values
  return {
    name,
    endpoint,
    auth: {
      issuer: values.oauth_issuer,
      authorization_endpoint: values.oauth_authorization_endpoint,
      token_endpoint: values.oauth_token_endpoint,
      registration_endpoint: values.oauth_registration_endpoint,
      resource: values.oauth_resource,
      scopes: values.oauth_scopes.length > 0 ? values.oauth_scopes : undefined,
      location: header
        ? { header: { name: header, ...(prefix !== undefined && { prefix }) } }
        : defaultMcpAuthLocation,
    },
  }
}

export function McpSheet({
  setOpen,
  oauthCallbackURL,
  scope,
  sealing,
  submitMcpAction,
}: {
  setOpen: (open: boolean) => void
  oauthCallbackURL: string
  scope: GatewayScope
  /** Set for the organization's own cluster. */
  sealing?: McpSealing
  submitMcpAction: SubmitMcpAction
}) {
  const { workspaceId } = scope
  const signInUnsupported = useUnsupported("Authorizations")
  const router = useRouter()
  const signIn = useProviderSignIn(scope)
  const attempt = React.useRef<{ draft: string; id: string } | undefined>(undefined)
  const saveSealed = useSealedSubmission<McpServerSettings>({
    prepare: (id, settings) =>
      sealing
        ? sealing.prepareAction(id, settings)
        : Promise.reject(new Error("Hosted connections are not encrypted in the browser")),
    submit: (id, envelope) =>
      sealing
        ? sealing.submitAction(id, envelope)
        : Promise.reject(new Error("Hosted connections are not encrypted in the browser")),
  })
  const [isSubmitting, startTransition] = React.useTransition()
  const form = useForm<McpFormInput, undefined, McpFormValues>({
    resolver: zodResolver(mcpFormSchema),
    mode: "onSubmit",
    reValidateMode: "onChange",
    defaultValues: defaultFormValues,
  })
  const {
    register,
    reset,
    setError,
    setValue,
    trigger,
    formState: { errors, isValid },
  } = form
  const authMode = useWatch({
    control: form.control,
    name: "auth_mode",
    defaultValue: defaultFormValues.auth_mode,
  })
  const oauthDiscoveryState = useWatch({
    control: form.control,
    name: "oauth_discovery_state",
    defaultValue: defaultFormValues.oauth_discovery_state,
  })
  const [submitError, setSubmitError] = React.useState<string>()
  const { flowId: oauthPopupFlowId, open: openOAuthPopup } = useOAuthPopup("mcp-oauth")
  function finish() {
    toast.success(
      sealing && authMode === "bearer" ? "Encrypted token saved" : "MCP connection created"
    )
    setSubmitError(undefined)
    reset(defaultFormValues)
    setOpen(false)
    startTransition(() => router.refresh())
  }
  const endpointURL = useWatch({
    control: form.control,
    name: "endpoint_url",
    defaultValue: defaultFormValues.endpoint_url,
  })
  const trimmedEndpointURL = endpointURL.trim()

  const {
    validEndpointURL,
    discoveryFailed,
    isDiscoveryPendingForCurrentURL,
    discoveredAdditionalScopes,
    warning,
    dismiss,
    endpoint,
  } = useMcpDiscovery(
    { register, setValue, trigger },
    authMode,
    trimmedEndpointURL,
    oauthDiscoveryState,
    scope
  )

  const { oauthClientCredentialsRequired, oauthAdvancedRequiredFields, requiredConditionalFields } =
    useAuthRequirements(form.control, authMode, oauthDiscoveryState)
  useRequiredValidation(requiredConditionalFields, trigger)

  async function save(values: McpFormValues): Promise<McpResult> {
    if (values.auth_mode === "oauth") {
      const settings = signInSettings(values)
      const { auth, endpoint, name } = settings
      const { location = defaultMcpAuthLocation, ...oauth } = auth
      const { oauth_client_id: client_id, oauth_client_secret: client_secret } = values
      return signIn({
        client: client_id && client_secret ? { client_id, client_secret } : undefined,
        draft: JSON.stringify(form.getValues()),
        expected: sealing && {
          configuration: credentialDestination({ endpoint, location, name }),
          installationId: sealing.installationId,
          kind: "mcp_connection",
          oauth,
          purpose: "create",
          workspaceId,
        },
        start: (id, client) => startMcpSignInAction(scope, settings, id, client),
      })
    }
    if (sealing && values.auth_mode === "bearer") {
      const settings = serverSettings(values)
      const result = await saveSealed({
        credential: { token: values.bearer_token },
        expected: {
          configuration: credentialDestination(settings),
          installationId: sealing.installationId,
          kind: "mcp_connection",
          purpose: "create",
          workspaceId,
        },
        settings,
      })
      return result.error ? { error: result.error } : { success: true }
    }
    const input = form.getValues()
    // An unchanged retry after a lost response must find the first attempt.
    const draft = JSON.stringify(input)
    if (attempt.current?.draft !== draft) {
      attempt.current = { draft, id: crypto.randomUUID() }
    }
    try {
      return await submitMcpAction(attempt.current.id, input)
    } catch {
      return {
        error: {
          code: "save_unconfirmed",
          message: "The response was lost. Save again to check whether the connection was created.",
        },
      }
    }
  }

  function submitFormAction(values: McpFormValues) {
    startTransition(async () => {
      const result = await save(values)
      if ("error" in result) {
        applyServerErrors(setError, result.error)
        setSubmitError(result.error.message)
      } else if ("oauth" in result) {
        openOAuthPopup(result.oauth, { onError: setSubmitError, onSuccess: finish })
      } else {
        finish()
      }
    })
  }

  const title = "Add MCP connection"
  const submitPending =
    isSubmitting || oauthPopupFlowId !== undefined || isDiscoveryPendingForCurrentURL
  const authenticationIncomplete =
    authMode === "bearer"
      ? !form.getValues("bearer_token")?.trim()
      : authMode === "oauth" &&
        requiredConditionalFields.some((fieldName) => !form.getValues(fieldName)?.trim())
  function submitBlocker() {
    if (submitPending || isValid) return undefined
    if (!trimmedEndpointURL) return "Enter the MCP endpoint URL."
    if (!validEndpointURL) return "Enter a valid HTTPS endpoint URL."
    if (authenticationIncomplete) return "Complete the required authentication fields."
    const discovering = oauthDiscoveryState === "idle" || oauthDiscoveryState === "discovering"
    if (authMode === "oauth" && discovering) {
      return "Complete OAuth discovery for this endpoint or enter the required fields manually."
    }
    if (authMode === "oauth" && discoveryFailed) {
      return "OAuth discovery failed for this endpoint. Refresh discovery or enter the required fields manually."
    }
    if (!form.getValues("name").trim()) return "Enter a connection name."
    return "Fix the invalid header or provider fields before adding the connection."
  }
  const unsupported = authMode === "oauth" ? signInUnsupported : undefined
  const submitDisabledReason = unsupported ?? submitBlocker()
  let submitLabel = "Add connection"
  if (isSubmitting) submitLabel = "Adding connection…"
  if (isDiscoveryPendingForCurrentURL) submitLabel = "Discovering OAuth…"
  if (oauthPopupFlowId) submitLabel = "Waiting for OAuth…"
  const submitButton = (
    <LoadingButton
      pending={submitPending}
      type="submit"
      disabled={!isValid || submitPending || unsupported !== undefined}
    >
      <Save data-icon="inline-start" />
      {submitLabel}
    </LoadingButton>
  )

  return (
    <FormProvider {...form}>
      <Sheet open onOpenChange={setOpen}>
        <SheetContent
          size="half"
          onPointerDownOutside={(event) => {
            if (oauthPopupFlowId) event.preventDefault()
          }}
          onEscapeKeyDown={(event) => {
            if (oauthPopupFlowId) event.preventDefault()
          }}
        >
          <SheetHeader>
            <SheetTitle>{title}</SheetTitle>
            <SheetDescription className={sealing ? undefined : "sr-only"}>
              {sealing
                ? `Credentials stay in ${sealing.clusterName}. Your browser encrypts what you enter here for it.`
                : title}
            </SheetDescription>
          </SheetHeader>
          <form
            onSubmit={(event) => {
              event.preventDefault()
              if (submitPending) return
              setSubmitError(undefined)
              form.clearErrors()
              void form.handleSubmit(submitFormAction)()
            }}
            className="flex min-h-0 flex-1 flex-col"
            noValidate
          >
            <SheetBody className="flex flex-col gap-5">
              <DiscoveryWarning warning={warning} dismiss={dismiss} />
              <FieldGroup>
                <Field data-invalid={Boolean(errors.name)}>
                  <FieldLabel htmlFor="mcp-name" required>
                    Name
                  </FieldLabel>
                  <Input
                    id="mcp-name"
                    placeholder="my-mcp"
                    aria-invalid={Boolean(errors.name)}
                    aria-required="true"
                    {...form.register("name")}
                    aria-describedby="mcp-name-error"
                  />
                  {errors.name ? <FieldError errors={[errors.name]} id="mcp-name-error" /> : null}
                </Field>
                <Field>
                  <FieldLabel>Type</FieldLabel>
                  <Controller
                    name="auth_mode"
                    control={form.control}
                    render={({ field }) => (
                      <ButtonGroup>
                        {authModes.map(({ value, label }) => (
                          <Button
                            key={value}
                            type="button"
                            variant={field.value === value ? "secondary" : "ghost"}
                            aria-pressed={field.value === value}
                            onClick={() => field.onChange(value)}
                          >
                            {label}
                          </Button>
                        ))}
                      </ButtonGroup>
                    )}
                  />
                </Field>
                <ServerURLField
                  control={form.control}
                  authMode={authMode}
                  endpointError={errors.endpoint_url}
                  {...endpoint}
                />
                {authMode === "none" ? null : (
                  <McpAuthentication
                    authMode={authMode}
                    oauthCallbackURL={oauthCallbackURL}
                    oauthClientCredentialsRequired={oauthClientCredentialsRequired}
                    oauthAdvancedRequiredFields={oauthAdvancedRequiredFields}
                    discoveryWarningVisible={Boolean(warning)}
                    discoveredAdditionalScopes={discoveredAdditionalScopes}
                  />
                )}
                <ExtraHeaders />
              </FieldGroup>
              {submitError ? (
                <Alert variant="destructive">
                  <CircleAlert aria-hidden="true" />
                  <AlertTitle>Connection failed</AlertTitle>
                  <AlertDescription>{submitError}</AlertDescription>
                </Alert>
              ) : null}
            </SheetBody>
            <SheetFooter>
              {submitDisabledReason ? (
                <DisabledReason reason={submitDisabledReason}>{submitButton}</DisabledReason>
              ) : (
                submitButton
              )}
            </SheetFooter>
          </form>
        </SheetContent>
      </Sheet>
    </FormProvider>
  )
}
