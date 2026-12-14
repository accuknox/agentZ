"use client"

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
import { type McpFormState } from "@/features/mcps/actions"
import { useOAuthPopup } from "@/lib/use-oauth-popup"
import { mcpFormSchema, type McpFormInput, type McpFormValues } from "@/lib/validation/mcp"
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
import { ServerURLField } from "./server-url-field"

type SubmitMcpAction = (_: McpFormState, action: McpFormInput) => Promise<McpFormState>

const initialSubmitState: McpFormState = {}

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
  state: McpFormState
) {
  if (!state.error?.errors) {
    return
  }

  const messages = new Map<FieldPath<McpFormInput>, string[]>()
  for (const error of state.error.errors) {
    // Admission rejects the stored URL under the resource's field path.
    if (error.field === "endpoint.url" || error.field === "spec.endpoint.url") {
      messages.set("endpoint_url", [...(messages.get("endpoint_url") ?? []), error.message])
      continue
    }
    if (isServerErrorField(error.field)) {
      messages.set(error.field, [...(messages.get(error.field) ?? []), error.message])
      continue
    }

    if (!error.field.startsWith("extra_headers.")) {
      continue
    }

    const match = /^extra_headers\.(\d+)\.(key|value)$/.exec(error.field)
    if (!match) {
      continue
    }

    const index = Number(match[1])
    if (!Number.isInteger(index)) {
      continue
    }

    const key = match[2]
    if (key !== "key" && key !== "value") {
      continue
    }

    const field = `extra_headers.${index}.${key}` as const
    messages.set(field, [...(messages.get(field) ?? []), error.message])
  }
  for (const [field, errors] of messages) {
    setError(field, { type: "server", message: errors[0], types: { server: errors } })
  }
}

export function McpSheet({
  setOpen,
  oauthCallbackURL,
  submitMcpAction,
}: {
  setOpen: (open: boolean) => void
  oauthCallbackURL: string
  submitMcpAction: SubmitMcpAction
}) {
  const router = useRouter()
  const [isRefreshing, startTransition] = React.useTransition()
  const [submitState, submitAction, isSubmitting] = React.useActionState(
    submitMcpAction,
    initialSubmitState
  )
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
  const [clientSubmitError, setClientSubmitError] = React.useState<string>()
  const {
    cleanup: cleanupPopupFlow,
    flowId: oauthPopupFlowId,
    open: openOAuthPopup,
  } = useOAuthPopup("mcp-oauth")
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
    oauthDiscoveryState
  )
  React.useEffect(() => {
    applyServerErrors(setError, submitState)

    if (submitState.error) {
      return
    }

    if (submitState.oauth) {
      openOAuthPopup(submitState.oauth, {
        onError: setClientSubmitError,
        onSuccess() {
          toast.success("MCP connection created")
          setClientSubmitError(undefined)
          reset(defaultFormValues)
          setOpen(false)
          startTransition(() => {
            router.refresh()
          })
        },
      })
      return
    }

    if (!submitState.success) {
      return
    }

    toast.success("MCP connection created")
    queueMicrotask(() => {
      setClientSubmitError(undefined)
      reset(defaultFormValues)
      setOpen(false)
      startTransition(() => {
        router.refresh()
      })
    })
  }, [setOpen, openOAuthPopup, reset, router, setError, startTransition, submitState])

  const submitError = clientSubmitError ?? submitState.error?.message

  const { oauthClientCredentialsRequired, oauthAdvancedRequiredFields, requiredConditionalFields } =
    useAuthRequirements(form.control, authMode, oauthDiscoveryState)
  useRequiredValidation(requiredConditionalFields, trigger)

  function onSheetOpenChange(nextOpen: boolean) {
    if (!nextOpen) {
      cleanupPopupFlow({
        closePopup: true,
        cancelPending: Boolean(oauthPopupFlowId),
      })
    }
    setOpen(nextOpen)
  }

  function submitFormAction() {
    React.startTransition(() => submitAction(form.getValues()))
  }
  function invalidSubmitAction() {
    setClientSubmitError(undefined)
  }

  const title = "Add MCP connection"
  const submitLabel = "Add connection"
  const submitPending =
    isSubmitting ||
    isRefreshing ||
    oauthPopupFlowId !== undefined ||
    isDiscoveryPendingForCurrentURL
  const authenticationIncomplete =
    authMode === "bearer"
      ? !form.getValues("bearer_token")?.trim()
      : authMode === "oauth" &&
        requiredConditionalFields.some((fieldName) => !form.getValues(fieldName)?.trim())
  const submitDisabledReason =
    submitPending || isValid
      ? undefined
      : !trimmedEndpointURL
        ? "Enter the MCP endpoint URL."
        : !validEndpointURL
          ? "Enter a valid HTTPS endpoint URL."
          : authenticationIncomplete
            ? "Complete the required authentication fields."
            : authMode === "oauth" &&
                (oauthDiscoveryState === "idle" || oauthDiscoveryState === "discovering")
              ? "Complete OAuth discovery for this endpoint or enter the required fields manually."
              : authMode === "oauth" && discoveryFailed
                ? "OAuth discovery failed for this endpoint. Refresh discovery or enter the required fields manually."
                : !form.getValues("name").trim()
                  ? "Enter a connection name."
                  : "Fix the invalid header or provider fields before adding the connection."
  const submitButton = (
    <LoadingButton pending={submitPending} type="submit" disabled={!isValid || submitPending}>
      <Save data-icon="inline-start" />
      {oauthPopupFlowId
        ? "Waiting for OAuth…"
        : isDiscoveryPendingForCurrentURL
          ? "Discovering OAuth…"
          : isSubmitting || isRefreshing
            ? "Adding connection…"
            : submitLabel}
    </LoadingButton>
  )

  return (
    <FormProvider {...form}>
      <Sheet open onOpenChange={onSheetOpenChange}>
        <SheetContent
          size="half"
          onPointerDownOutside={(event) => {
            if (!oauthPopupFlowId) {
              return
            }
            event.preventDefault()
          }}
          onEscapeKeyDown={(event) => {
            if (!oauthPopupFlowId) {
              return
            }
            event.preventDefault()
          }}
        >
          <SheetHeader>
            <SheetTitle>{title}</SheetTitle>
            <SheetDescription className="sr-only">{title}</SheetDescription>
          </SheetHeader>
          <form
            onSubmit={(event) => {
              event.preventDefault()
              setClientSubmitError(undefined)
              form.clearErrors()
              void form.handleSubmit(submitFormAction, invalidSubmitAction)()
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
