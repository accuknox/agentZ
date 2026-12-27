"use client"
import type { SecretSignInSettings, StartOAuthSecretAction } from "@/features/secrets/actions"
import {
  oauthMetadataFields,
  requiredOAuthMetadata,
  useRequiredValidation,
  useOAuthDiscovery,
  DiscoveryWarning,
  OAuthFields,
} from "@/components/oauth-fields"

import { LoadingButton } from "@/components/interior/loading-button"
import * as React from "react"
import { toast } from "sonner"
import Fuse from "fuse.js"
import { zodResolver } from "@hookform/resolvers/zod"
import { useRouter } from "next/navigation"
import { Controller, useForm, useWatch } from "react-hook-form"
import * as z from "zod"
import { Cable, Check, ChevronDown, CircleAlert, RefreshCw, Search, Settings2 } from "lucide-react"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Accordion } from "@/components/ui/accordion"
import {
  Command,
  CommandEmpty,
  CommandGroup,
  CommandItem,
  CommandList,
} from "@/components/ui/command"
import { Field, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Popover, PopoverAnchor, PopoverContent } from "@/components/ui/popover"
import {
  Sheet,
  SheetBody,
  SheetContent,
  SheetFooter,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/sheet"
import {
  customerOAuthSecretFormInputSchema,
  oauthSecretFormInputSchema,
} from "@/lib/validation/secrets"
import { useProviderSignIn } from "@/features/credentials/use-provider-sign-in"
import { getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import { browserCall, type GatewayScope } from "@/lib/gateway/call"
import { discoverSecretAuthorization, type Error as GatewayError } from "@/lib/gateway/client"
import { useOAuthPopup } from "@/lib/use-oauth-popup"
import {
  findOAuthSecretCatalogByServerURL,
  oauthSecretCatalog,
  type OAuthSecretCatalogItem,
} from "./catalog"
import { SecretHostsField } from "./secret-hosts-field"
import type { SecretSealing } from "./sealing"

type OAuthSecretFormInput = z.input<typeof oauthSecretFormInputSchema>
type OAuthSecretFormValues = z.output<typeof oauthSecretFormInputSchema>

const discoveryIcons = { idle: RefreshCw, loading: RefreshCw, success: Check, error: CircleAlert }
const clientCredentialsAccordionItem = "client-credentials"
const advancedAccordionItem = "advanced"
const initialFormValues: OAuthSecretFormInput = {
  key: "",
  endpoint_url: "",
  hosts: "",
  provider: "",
  oauth_discovery_state: "idle",
  client_id: "",
  client_secret: "",
  issuer: "",
  authorization_endpoint: "",
  token_endpoint: "",
  registration_endpoint: "",
  resource: "",
  scopes: "",
}
const oauthSecretSearch = new Fuse(oauthSecretCatalog, {
  keys: ["name", "description", "key", "serverUrl", "scopes"],
  threshold: 0.3,
  ignoreLocation: true,
  minMatchCharLength: 2,
})

function oauthSecretFormValues(item: OAuthSecretCatalogItem): OAuthSecretFormInput {
  return {
    key: item.key,
    endpoint_url: item.serverUrl,
    hosts: item.hosts.join("\n"),
    provider: item.id,
    oauth_discovery_state: "idle",
    client_id: "",
    client_secret: "",
    issuer: item.issuer,
    authorization_endpoint: item.authorizationEndpoint,
    token_endpoint: item.tokenEndpoint,
    registration_endpoint: item.registrationEndpoint ?? "",
    resource: item.resource,
    scopes: item.scopes.join("\n"),
  }
}

type OAuthAdvancedFieldName = (typeof oauthMetadataFields)[number]["name"]
type OAuthRequiredFieldName = "client_id" | "client_secret" | OAuthAdvancedFieldName
const serverErrorFields = [
  "key",
  "endpoint_url",
  "hosts",
  "provider",
  "client_id",
  "client_secret",
  ...oauthMetadataFields.map((field) => field.name),
] as const
type ServerErrorField = (typeof serverErrorFields)[number]

function isServerErrorField(value: string): value is ServerErrorField {
  return serverErrorFields.some((field) => field === value)
}

export function OAuthSecretSheet({
  agentName,
  open,
  onOpenChangeAction,
  scope,
  sealing,
  startOAuthAction,
}: {
  agentName: string
  open: boolean
  onOpenChangeAction: (open: boolean) => void
  scope: GatewayScope
  /** Set for an agent on the organization's own cluster. */
  sealing?: SecretSealing
  startOAuthAction: StartOAuthSecretAction
}) {
  const router = useRouter()
  const signIn = useProviderSignIn(scope)

  const [serverError, setServerError] = React.useState<GatewayError>()
  const {
    clearErrors,
    control,
    formState: { errors, isSubmitting },
    getValues,
    handleSubmit,
    register,
    reset,
    setError,
    setValue,
    trigger,
  } = useForm<OAuthSecretFormInput, undefined, OAuthSecretFormValues>({
    resolver: zodResolver(
      sealing ? customerOAuthSecretFormInputSchema : oauthSecretFormInputSchema
    ),
    mode: "onSubmit",
    reValidateMode: "onChange",
    defaultValues: initialFormValues,
  })
  const [clientSubmitError, setClientSubmitError] = React.useState<string>()
  const { flowId: oauthPopupFlowId, open: openOAuthPopup } = useOAuthPopup("oauth-secret")
  const [catalogPickerOpen, setCatalogPickerOpen] = React.useState(false)
  const [catalogQuery, setCatalogQuery] = React.useState("")
  const deferredCatalogQuery = React.useDeferredValue(catalogQuery.trim())
  const [userExpandedAccordions, setUserExpandedAccordions] = React.useState<string[]>([])
  const catalogFieldRef = React.useRef<HTMLDivElement | null>(null)
  const catalogPopoverRef = React.useRef<HTMLDivElement | null>(null)
  const endpointURL = useWatch({
    control,
    name: "endpoint_url",
    defaultValue: initialFormValues.endpoint_url,
  })
  const trimmedEndpointURL = endpointURL.trim()
  const {
    oauthQuery,
    discoveryURLOverride,
    setDiscoveryURLOverride,
    discoveryWarningVisible,
    setDismissedDiscoveryWarningKey,
    currentDiscoveryState,
    discoveryIconState,
    isDiscoveryPendingForCurrentURL,
    refreshDiscovery,
    resetDiscovery,
  } = useOAuthDiscovery(
    "secret",
    trimmedEndpointURL,
    open,
    {
      key: [scope.organizationId, scope.workspaceId, agentName],
      discover: async (endpoint_url, signal) =>
        discoverSecretAuthorization({
          ...browserCall(scope, signal),
          baseUrl: await getGatewayBaseURL(signal),
          body: { endpoint_url },
          path: { agentName },
        }),
    },
    () => trigger("endpoint_url")
  )
  const oauthDiscoveryState = useWatch({
    control,
    name: "oauth_discovery_state",
    defaultValue: initialFormValues.oauth_discovery_state,
  })
  const oauthFields = useWatch({
    control,
    name: [
      "client_id",
      "client_secret",
      "registration_endpoint",
      "issuer",
      "authorization_endpoint",
      "token_endpoint",
    ] as const,
  })
  const [
    oauthClientID = initialFormValues.client_id,
    oauthClientSecret = initialFormValues.client_secret,
    oauthRegistrationEndpoint = initialFormValues.registration_endpoint,
    oauthIssuer = initialFormValues.issuer,
    oauthAuthorizationEndpoint = initialFormValues.authorization_endpoint,
    oauthTokenEndpoint = initialFormValues.token_endpoint,
  ] = oauthFields
  const provider = findOAuthSecretCatalogByServerURL(trimmedEndpointURL)
  const providerNeedsClientCredentials =
    provider?.id === "gws" && oauthRegistrationEndpoint.trim().length === 0
  const catalogResults = React.useMemo(() => {
    if (deferredCatalogQuery.length < 2) {
      return oauthSecretCatalog
    }

    return oauthSecretSearch.search(deferredCatalogQuery).map((result) => result.item)
  }, [deferredCatalogQuery])
  const hasOnlyServerFieldErrors = Boolean(
    serverError?.errors?.length &&
    serverError.errors.every((error) => isServerErrorField(error.field))
  )
  const submitError =
    clientSubmitError ?? (hasOnlyServerFieldErrors ? undefined : serverError?.message)
  const Icon = provider?.icon ?? Settings2
  const DiscoveryIcon = discoveryIcons[discoveryIconState]
  const oauthClientCredentialsRequired =
    oauthClientID.trim().length > 0 ||
    oauthClientSecret.trim().length > 0 ||
    providerNeedsClientCredentials ||
    (oauthDiscoveryState === "success" && oauthRegistrationEndpoint.trim().length === 0)
  const oauthAdvancedRequiredFields = React.useMemo<OAuthAdvancedFieldName[]>(
    () =>
      requiredOAuthMetadata(
        oauthDiscoveryState,
        oauthIssuer,
        oauthAuthorizationEndpoint,
        oauthTokenEndpoint
      ),
    [oauthDiscoveryState, oauthIssuer, oauthAuthorizationEndpoint, oauthTokenEndpoint]
  )
  const requiredConditionalFields = React.useMemo<OAuthRequiredFieldName[]>(
    () => [
      ...(oauthClientCredentialsRequired ? (["client_id", "client_secret"] as const) : []),
      ...oauthAdvancedRequiredFields,
    ],
    [oauthAdvancedRequiredFields, oauthClientCredentialsRequired]
  )
  const hasOAuthClientCredentialsAttention =
    oauthClientCredentialsRequired || Boolean(errors.client_id) || Boolean(errors.client_secret)
  const hasOAuthAdvancedAttention =
    oauthAdvancedRequiredFields.length > 0 ||
    Boolean(discoveryWarningVisible) ||
    oauthMetadataFields.some((field) => Boolean(errors[field.name]))
  const expandedAccordions = React.useMemo(
    () =>
      Array.from(
        new Set([
          ...userExpandedAccordions,
          ...(hasOAuthClientCredentialsAttention ? [clientCredentialsAccordionItem] : []),
          ...(hasOAuthAdvancedAttention ? [advancedAccordionItem] : []),
        ])
      ),
    [hasOAuthAdvancedAttention, hasOAuthClientCredentialsAttention, userExpandedAccordions]
  )

  React.useEffect(() => {
    if (oauthDiscoveryState === currentDiscoveryState) {
      return
    }

    setValue("oauth_discovery_state", currentDiscoveryState, {
      shouldValidate: true,
    })
  }, [currentDiscoveryState, oauthDiscoveryState, setValue])

  React.useEffect(() => {
    if (currentDiscoveryState !== "success") return
    const discoveredEndpointURL = oauthQuery.data?.endpointURL
    const discoveredOAuth = oauthQuery.data?.oauth
    if (
      !discoveredOAuth ||
      !discoveredEndpointURL ||
      discoveredEndpointURL !== trimmedEndpointURL
    ) {
      return
    }

    setValue("issuer", discoveredOAuth.issuer ?? "", {
      shouldValidate: true,
    })
    setValue("authorization_endpoint", discoveredOAuth.authorization_endpoint ?? "", {
      shouldValidate: true,
    })
    setValue("token_endpoint", discoveredOAuth.token_endpoint ?? "", {
      shouldValidate: true,
    })
    setValue("registration_endpoint", discoveredOAuth.registration_endpoint ?? "", {
      shouldValidate: true,
    })
    setValue("resource", discoveredOAuth.resource ?? "", {
      shouldValidate: true,
    })
    setValue("scopes", (oauthQuery.data?.oauth.scopes ?? []).join("\n"), {
      shouldValidate: true,
    })
  }, [currentDiscoveryState, oauthQuery.data, setValue, trimmedEndpointURL])

  const resetValidation = useRequiredValidation(requiredConditionalFields, trigger)

  function isInCatalogField(target: EventTarget | null) {
    if (!(target instanceof Node)) {
      return false
    }

    return (
      catalogFieldRef.current?.contains(target) === true ||
      catalogPopoverRef.current?.contains(target) === true
    )
  }

  function resetOAuthSheet(values: OAuthSecretFormInput = initialFormValues) {
    reset(values)
    setClientSubmitError(undefined)
    setServerError(undefined)
    resetDiscovery()
    setCatalogPickerOpen(false)
    setCatalogQuery("")
    setUserExpandedAccordions([])
    resetValidation()
  }

  function selectCatalogItem(item: OAuthSecretCatalogItem) {
    resetOAuthSheet(item.id === "custom" ? initialFormValues : oauthSecretFormValues(item))
  }

  function onSheetOpenChange(nextOpen: boolean) {
    if (!nextOpen) {
      resetOAuthSheet()
    }
    onOpenChangeAction(nextOpen)
  }

  async function submitAction(values: OAuthSecretFormValues) {
    const { client_id, client_secret, endpoint_url, hosts, key, provider } = values
    const auth = {
      issuer: values.issuer,
      authorization_endpoint: values.authorization_endpoint,
      token_endpoint: values.token_endpoint,
      registration_endpoint: values.registration_endpoint,
      resource: values.resource,
      scopes: values.scopes,
    }
    const settings = { auth, endpoint_url, hosts, key, provider } satisfies SecretSignInSettings
    try {
      const result = await signIn({
        client: client_id && client_secret ? { client_id, client_secret } : undefined,
        draft: JSON.stringify([agentName, getValues()]),
        expected: sealing && {
          configuration: { agent: agentName, hosts, key },
          installationId: sealing.installationId,
          kind: "agent_secret",
          oauth: { ...auth, endpoint_url, provider },
          purpose: "create",
          workspaceId: sealing.workspaceId,
        },
        start: (id, client) => startOAuthAction(agentName, settings, id, client),
      })
      if ("error" in result) {
        setServerError(result.error)
        const messages = new Map<keyof OAuthSecretFormInput, string[]>()
        for (const error of result.error.errors ?? []) {
          if (!isServerErrorField(error.field)) {
            continue
          }
          messages.set(error.field, [...(messages.get(error.field) ?? []), error.message])
        }
        for (const [field, errors] of messages) {
          setError(field, { type: "server", message: errors[0], types: { server: errors } })
        }
        return
      }

      openOAuthPopup(result.oauth, {
        onError: setClientSubmitError,
        onSuccess(warning) {
          if (warning) {
            toast.warning(warning)
          } else {
            toast.success("Secret created")
          }
          reset(initialFormValues)
          onOpenChangeAction(false)
          router.refresh()
        },
      })
    } catch (error) {
      setClientSubmitError(
        error instanceof Error ? error.message : "OAuth secret creation could not be started."
      )
    }
  }

  function onSubmit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    event.stopPropagation()
    setClientSubmitError(undefined)
    setServerError(undefined)
    clearErrors()
    void handleSubmit(submitAction)()
  }

  return (
    <Sheet open={open} onOpenChange={onSheetOpenChange}>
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
          <SheetTitle>New OAuth secret</SheetTitle>
          <SheetDescription className={sealing ? undefined : "sr-only"}>
            {sealing ? `Tokens stay in ${sealing.clusterName}.` : "New OAuth secret"}
          </SheetDescription>
        </SheetHeader>
        <form onSubmit={onSubmit} className="flex min-h-0 flex-1 flex-col" noValidate>
          <SheetBody className="flex flex-col gap-5">
            <DiscoveryWarning
              warning={discoveryWarningVisible}
              dismiss={setDismissedDiscoveryWarningKey}
            />
            <FieldGroup>
              <Field>
                <FieldLabel htmlFor="oauth-secret-catalog">Catalog</FieldLabel>
                <Popover open={catalogPickerOpen} onOpenChange={setCatalogPickerOpen}>
                  <PopoverAnchor asChild>
                    <div ref={catalogFieldRef} className="relative">
                      <Search className="pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2 text-muted-foreground" />
                      <Input
                        id="oauth-secret-catalog"
                        value={catalogQuery || provider?.name || ""}
                        onFocus={() => {
                          setCatalogPickerOpen(true)
                        }}
                        onBlur={(event) => {
                          if (isInCatalogField(event.relatedTarget)) {
                            return
                          }
                          setCatalogPickerOpen(false)
                          setCatalogQuery("")
                        }}
                        onChange={(event) => {
                          setCatalogQuery(event.target.value)
                          if (!catalogPickerOpen) {
                            setCatalogPickerOpen(true)
                          }
                        }}
                        onKeyDown={(event) => {
                          if (event.key === "Escape") {
                            setCatalogPickerOpen(false)
                            setCatalogQuery("")
                          }
                        }}
                        placeholder="Search catalog"
                        className="pr-10 pl-9"
                        aria-expanded={catalogPickerOpen}
                        aria-autocomplete="list"
                        aria-controls="oauth-secret-catalog-suggestions"
                        role="combobox"
                      />
                      <ChevronDown className="pointer-events-none absolute top-1/2 right-3 size-4 -translate-y-1/2 text-muted-foreground" />
                    </div>
                  </PopoverAnchor>
                  <PopoverContent
                    ref={catalogPopoverRef}
                    align="start"
                    className="w-(--radix-popper-anchor-width) p-0"
                    onCloseAutoFocus={(event) => {
                      event.preventDefault()
                    }}
                    onFocusOutside={(event) => {
                      if (isInCatalogField(event.target)) {
                        event.preventDefault()
                      }
                    }}
                    onInteractOutside={(event) => {
                      if (isInCatalogField(event.target)) {
                        event.preventDefault()
                      }
                    }}
                    onOpenAutoFocus={(event) => {
                      event.preventDefault()
                    }}
                    sideOffset={8}
                  >
                    <Command shouldFilter={false}>
                      <CommandList id="oauth-secret-catalog-suggestions">
                        <CommandEmpty>No catalog entries match.</CommandEmpty>
                        <CommandGroup>
                          {catalogResults.map((item) => {
                            const ItemIcon = item.icon
                            return (
                              <CommandItem
                                key={item.id}
                                value={item.id}
                                className="cursor-pointer"
                                onMouseDown={(event) => {
                                  event.preventDefault()
                                }}
                                onSelect={() => {
                                  selectCatalogItem(item)
                                }}
                              >
                                <span className="flex size-8 shrink-0 items-center justify-center rounded-md border bg-background">
                                  <ItemIcon />
                                </span>
                                <span className="min-w-0 flex-1">
                                  <span className="block truncate font-medium">{item.name}</span>
                                  <span className="block truncate text-xs text-muted-foreground">
                                    {item.serverUrl}
                                  </span>
                                </span>
                              </CommandItem>
                            )
                          })}
                        </CommandGroup>
                      </CommandList>
                    </Command>
                  </PopoverContent>
                </Popover>
              </Field>
              <Field data-invalid={Boolean(errors.key)}>
                <FieldLabel htmlFor="oauth-secret-key" required>
                  Name
                </FieldLabel>
                <Input
                  id="oauth-secret-key"
                  placeholder="SECRET_NAME"
                  aria-invalid={Boolean(errors.key)}
                  aria-required="true"
                  {...register("key")}
                  aria-describedby="oauth-secret-key-error"
                />
                {errors.key ? (
                  <FieldError errors={[errors.key]} id="oauth-secret-key-error" />
                ) : null}
              </Field>
              <Field data-invalid={Boolean(errors.endpoint_url)}>
                <FieldLabel htmlFor="oauth-secret-endpoint-url" required>
                  OAuth Server
                </FieldLabel>
                <div className="relative">
                  <Icon className="pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2 text-muted-foreground" />
                  <Controller
                    name="endpoint_url"
                    control={control}
                    render={({ field }) => (
                      <Input
                        id="oauth-secret-endpoint-url"
                        name={field.name}
                        ref={field.ref}
                        value={field.value}
                        onBlur={field.onBlur}
                        onChange={(event) => {
                          field.onChange(event)
                          const nextValue = event.target.value.trim()
                          if (findOAuthSecretCatalogByServerURL(nextValue) === undefined) {
                            setValue("provider", "", {
                              shouldDirty: true,
                            })
                          }
                          if (discoveryURLOverride && discoveryURLOverride !== nextValue) {
                            setDiscoveryURLOverride(undefined)
                          }
                        }}
                        placeholder="https://www.googleapis.com/"
                        className="pr-25 pl-9"
                        aria-invalid={Boolean(errors.endpoint_url)}
                        aria-required="true"
                        aria-describedby="oauth-secret-endpoint-url-error"
                      />
                    )}
                  />
                  <input type="hidden" {...register("provider")} />
                  <input type="hidden" {...register("oauth_discovery_state")} />
                  <LoadingButton
                    pending={discoveryIconState === "loading"}
                    type="button"
                    variant="ghost"
                    size="icon-sm"
                    className="absolute inset-y-0 right-2 my-auto"
                    onClick={() => {
                      void refreshDiscovery()
                    }}
                    disabled={oauthQuery.fetchStatus === "fetching"}
                    aria-label="Discover OAuth metadata"
                  >
                    <DiscoveryIcon />
                  </LoadingButton>
                </div>
                {errors.endpoint_url ? (
                  <FieldError errors={[errors.endpoint_url]} id="oauth-secret-endpoint-url-error" />
                ) : null}
              </Field>
              <Controller
                name="hosts"
                control={control}
                render={({ field, fieldState }) => (
                  <SecretHostsField
                    allowPrivate={Boolean(sealing)}
                    name={field.name}
                    value={field.value}
                    inputRef={field.ref}
                    onBlur={field.onBlur}
                    onChange={field.onChange}
                    invalid={fieldState.invalid}
                    error={fieldState.error}
                    inputID="oauth-secret-hosts"
                  />
                )}
              />
              <Accordion
                type="multiple"
                className="rounded-lg border px-4"
                value={expandedAccordions}
                onValueChange={setUserExpandedAccordions}
              >
                <OAuthFields
                  clientID={{ registration: register("client_id"), error: errors.client_id }}
                  clientSecret={{
                    registration: register("client_secret"),
                    error: errors.client_secret,
                  }}
                  required={oauthClientCredentialsRequired}
                  advanced={oauthMetadataFields.map((field) => ({
                    ...field,
                    registration: register(field.name),
                    error: errors[field.name],
                    required:
                      field.name === "scopes" || oauthAdvancedRequiredFields.includes(field.name),
                  }))}
                />
              </Accordion>
            </FieldGroup>
            {submitError ? (
              <Alert variant="destructive">
                <CircleAlert aria-hidden="true" />
                <AlertTitle>Secret creation failed</AlertTitle>
                <AlertDescription>{submitError}</AlertDescription>
              </Alert>
            ) : null}
          </SheetBody>
          <SheetFooter>
            <LoadingButton
              pending={isSubmitting || oauthPopupFlowId !== undefined}
              pendingLabel={oauthPopupFlowId ? "Waiting for OAuth" : "Connecting"}
              type="submit"
              disabled={isDiscoveryPendingForCurrentURL}
            >
              <Cable data-icon="inline-start" />
              Connect
            </LoadingButton>
          </SheetFooter>
        </form>
      </SheetContent>
    </Sheet>
  )
}
