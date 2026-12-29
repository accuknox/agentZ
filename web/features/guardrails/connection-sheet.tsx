"use client"

import { customAlphabet } from "nanoid"
import { useEffect, useEffectEvent, useId, useState, useTransition } from "react"
import { useQueryClient } from "@tanstack/react-query"
import { useRouter } from "next/navigation"
import { ChevronsUpDown, CircleAlert, MapPin, Save } from "lucide-react"
import { toast } from "sonner"
import { GuardrailProviderIcon, guardrailProviderLabels } from "./provider-shared"
import {
  getGuardrailConnectionCredential,
  getGuardrailConnectionReplacement,
  type Credential,
  type GuardrailConnection,
} from "@/lib/gateway/client"
import { browserCall, unwrap } from "@/lib/gateway/call"
import {
  cancelGuardrailCredentialAction,
  prepareGuardrailCredentialAction,
  saveGuardrailConnectionAction,
  submitGuardrailCredentialAction,
  type GuardrailActionScope,
  type GuardrailCredentialSettings,
} from "@/features/guardrails/actions"
import { useSealedSubmission } from "@/features/credentials/use-sealed-submission"
import { CredentialProgress } from "@/features/credentials/credential-progress"
import { useCredentialStatus } from "@/features/credentials/use-credential-status"
import { unconfirmedSave, useAttempt } from "@/hooks/use-attempt"
import { zGuardrailConnectionInputWritable } from "@/lib/gateway/client/zod.gen"
import { LoadingButton } from "@/components/interior/loading-button"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import {
  Accordion,
  AccordionContent,
  AccordionItem,
  AccordionTrigger,
} from "@/components/ui/accordion"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Field, FieldDescription, FieldGroup, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import {
  Sheet,
  SheetBody,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/sheet"
import { Textarea } from "@/components/ui/textarea"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import {
  Command,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
} from "@/components/ui/command"
import { useForm, useWatch } from "react-hook-form"
import { zodResolver } from "@hookform/resolvers/zod"

// Bedrock control-plane regions: https://docs.aws.amazon.com/general/latest/gr/bedrock.html
const awsRegions = [
  ["us-east-1", "US East (N. Virginia)"],
  ["us-east-2", "US East (Ohio)"],
  ["us-west-1", "US West (N. California)"],
  ["us-west-2", "US West (Oregon)"],
  ["af-south-1", "Africa (Cape Town)"],
  ["ap-east-2", "Asia Pacific (Taipei)"],
  ["ap-south-1", "Asia Pacific (Mumbai)"],
  ["ap-south-2", "Asia Pacific (Hyderabad)"],
  ["ap-northeast-1", "Asia Pacific (Tokyo)"],
  ["ap-northeast-2", "Asia Pacific (Seoul)"],
  ["ap-northeast-3", "Asia Pacific (Osaka)"],
  ["ap-southeast-1", "Asia Pacific (Singapore)"],
  ["ap-southeast-2", "Asia Pacific (Sydney)"],
  ["ap-southeast-3", "Asia Pacific (Jakarta)"],
  ["ap-southeast-4", "Asia Pacific (Melbourne)"],
  ["ap-southeast-5", "Asia Pacific (Malaysia)"],
  ["ap-southeast-6", "Asia Pacific (New Zealand)"],
  ["ap-southeast-7", "Asia Pacific (Thailand)"],
  ["ca-central-1", "Canada (Central)"],
  ["ca-west-1", "Canada West (Calgary)"],
  ["eu-central-1", "Europe (Frankfurt)"],
  ["eu-central-2", "Europe (Zurich)"],
  ["eu-west-1", "Europe (Ireland)"],
  ["eu-west-2", "Europe (London)"],
  ["eu-west-3", "Europe (Paris)"],
  ["eu-south-1", "Europe (Milan)"],
  ["eu-south-2", "Europe (Spain)"],
  ["eu-north-1", "Europe (Stockholm)"],
  ["il-central-1", "Israel (Tel Aviv)"],
  ["mx-central-1", "Mexico (Central)"],
  ["me-south-1", "Middle East (Bahrain)"],
  ["me-central-1", "Middle East (UAE)"],
  ["sa-east-1", "South America (São Paulo)"],
  ["us-gov-east-1", "AWS GovCloud (US-East)"],
  ["us-gov-west-1", "AWS GovCloud (US-West)"],
] as const

const accuknoxEndpoint = "https://pf-agw-whk.accuknox.com"

const connectionSchema = zGuardrailConnectionInputWritable
  .transform((input) => ({
    ...input,
    credentials: Object.values(input.credentials ?? {}).some(Boolean)
      ? input.credentials
      : undefined,
    endpoint:
      input.provider === "AccuKnox"
        ? input.endpoint || accuknoxEndpoint
        : input.endpoint || undefined,
    region: input.provider === "Bedrock" ? input.region : undefined,
  }))
  .refine(
    ({ provider, credentials }) =>
      provider !== "Bedrock" ||
      !credentials ||
      !!(credentials.accessKeyId && credentials.secretAccessKey),
    {
      path: ["credentials", "secretAccessKey"],
      message:
        "Provide both the AWS access key ID and secret access key when replacing credentials.",
    }
  )
const optional = { setValueAs: (value: string) => value || undefined }
type ConnectionSheetProps = {
  connection?: GuardrailConnection
  scope: GuardrailActionScope
  onClose: () => void
  onSaved?: (connection: GuardrailConnection) => void
}

export function ConnectionSheet(props: ConnectionSheetProps) {
  const { connection, scope, onClose, onSaved } = props

  const idPrefix = useId()
  const router = useRouter()
  const queryClient = useQueryClient()
  const [pending, startTransition] = useTransition()
  const [error, setError] = useState("")
  const [connectionID] = useState(
    () =>
      connection?.name ?? `provider-${customAlphabet("abcdefghijklmnopqrstuvwxyz0123456789")(16)}`
  )
  const [advanced, setAdvanced] = useState(false)
  const attempt = useAttempt()
  const saveSealed = useSealedSubmission<GuardrailCredentialSettings>()
  const [submitted, setSubmitted] = useState<Credential>()
  const {
    credential,
    error: progressError,
    recheck,
    unresolved,
  } = useCredentialStatus(
    ["guardrail-credential", scope, connection?.name],
    submitted,
    (credentialId, signal) => {
      const call = browserCall(scope, signal)
      return unwrap<Credential>(
        connection
          ? getGuardrailConnectionReplacement({
              ...call,
              path: { name: connection.name, credentialId },
            })
          : getGuardrailConnectionCredential({ ...call, path: { credentialId } })
      )
    }
  )
  const [canceling, startCanceling] = useTransition()
  const busy = pending || unresolved
  const form = useForm({
    resolver: zodResolver(connectionSchema),
    defaultValues: {
      name: connectionID,
      provider: connection?.provider ?? "Bedrock",
      region: connection?.region || "us-east-1",
    },
  })
  const [provider, region] = useWatch({ control: form.control, name: ["provider", "region"] })
  const [regionOpen, setRegionOpen] = useState(false)
  const readOnly = connection !== undefined && !connection.canModify
  const credentialsRequired = provider !== "Webhook" && !connection?.credentialsConfigured
  let title = "Add guardrail provider"
  if (connection) title = "Edit guardrail provider"
  if (readOnly) title = "Guardrail provider"
  const providerDescriptions = {
    AccuKnox: "",
    Bedrock: "Choose an existing guardrail after connecting. Detection rules stay in AWS.",
    ModelArmor:
      "Browse your Google Cloud projects and choose a Model Armor template after connecting.",
    OpenAI: "Uses OpenAI moderation. No cloud policy or resource ID is needed.",
    Webhook: "",
  }
  const credentialLabels = {
    AccuKnox: "Bearer token",
    ModelArmor: "Google credential JSON",
    Webhook: "Bearer token",
    OpenAI: "API key",
    Bedrock: "",
  }
  let credentialStatus = ""
  if (connection?.credentialsConfigured) {
    credentialStatus = "Leave credentials blank to keep the saved values."
    if (readOnly) credentialStatus = "Credentials configured."
  }
  if (readOnly && !connection?.credentialsConfigured)
    credentialStatus = "No credentials configured."
  if (!readOnly && scope.cluster) {
    const sealing = `Your browser encrypts credentials for ${scope.cluster.name}.`
    credentialStatus = connection?.credentialsConfigured
      ? `${sealing} Leave them blank to keep the saved values. Changing where they are sent requires entering them again.`
      : sealing
  }

  function close() {
    if (credential) {
      void queryClient.invalidateQueries({
        predicate: (query) => query.queryKey[0] === "guardrail-resources",
      })
      router.refresh()
    }
    onClose()
  }

  const active = credential?.state === "active"
  const finish = useEffectEvent(() => {
    toast.success(connection ? "Provider credentials updated" : "Provider created")
    close()
  })
  useEffect(() => {
    if (active) finish()
  }, [active])

  function cancelSubmission(id: string) {
    startCanceling(async () => {
      const result = await cancelGuardrailCredentialAction(scope, connection?.name, id).catch(
        () => undefined
      )
      if (!result || result.error) {
        toast.error(result?.error.message ?? "The response was lost. Try again.")
      }
      await recheck()
    })
  }

  return (
    <Sheet
      open
      onOpenChange={(open) => {
        if (!open && !pending) close()
      }}
    >
      <SheetContent size="half">
        <SheetHeader>
          <SheetTitle className="flex items-center gap-2">
            <GuardrailProviderIcon provider={provider} />
            {title}
          </SheetTitle>
          <SheetDescription className="sr-only">
            Connect a checker service to use in policies.
          </SheetDescription>
          {readOnly ? (
            <Badge className="w-fit" variant="secondary">
              Read only
            </Badge>
          ) : null}
        </SheetHeader>
        <form
          className="flex min-h-0 flex-1 flex-col"
          onSubmit={form.handleSubmit(
            (values) => {
              if (readOnly || busy) return
              setError("")
              startTransition(async () => {
                const { credentials, ...settings } = values
                if (scope.cluster && credentials) {
                  // The credentials stay in this browser. Only their encrypted form is sent.
                  const actions = {
                    prepare: (id: string, settings: GuardrailCredentialSettings) =>
                      prepareGuardrailCredentialAction(scope, id, settings),
                    submit: (id: string, envelope: string) =>
                      submitGuardrailCredentialAction(scope, connection?.name, id, envelope),
                  }
                  const sealed = await saveSealed(actions, {
                    credential: credentials,
                    expected: {
                      configuration: {
                        name: settings.name,
                        provider: settings.provider,
                        endpoint: settings.endpoint ?? "",
                        region: settings.region ?? "",
                        display_name: settings.displayName,
                        description: settings.description ?? "",
                      },
                      installationId: scope.cluster.id,
                      kind: "guardrail_connection",
                      purpose: connection?.credentialsConfigured ? "replace" : "create",
                      workspaceId: scope.workspaceId,
                    },
                    settings: { connection: settings, revision: connection?.revision },
                  })
                  if (sealed.error) {
                    setError(sealed.error.message)
                    return
                  }
                  toast.success("Encrypted credentials saved")
                  setSubmitted(sealed.credential)
                  return
                }
                const result = await saveGuardrailConnectionAction(scope, values, {
                  operation: attempt(values),
                  revision: connection?.revision,
                }).catch(() => undefined)
                if (!result) {
                  setError(unconfirmedSave)
                  return
                }
                if (result.error) {
                  setError(result.error.message)
                  return
                }
                await queryClient.cancelQueries({
                  predicate: (query) => query.queryKey[0] === "guardrail-resources",
                })
                void queryClient.invalidateQueries({
                  predicate: (query) => query.queryKey[0] === "guardrail-resources",
                })
                toast.success(connection ? "Provider saved" : "Provider created")
                // Re-enter after awaiting so dismissal waits for refreshed data.
                startTransition(() => {
                  onSaved?.(result.data)
                  router.refresh()
                  onClose()
                })
              })
            },
            (errors) =>
              setError(
                errors.credentials?.secretAccessKey?.message ??
                  Object.values(errors).find((error) => error.message)?.message ??
                  "Check provider fields"
              )
          )}
        >
          <SheetBody>
            <FieldGroup>
              <Field>
                <FieldLabel htmlFor={`${idPrefix}-guardrail-provider-display`} required={!readOnly}>
                  Name
                </FieldLabel>
                <Input
                  defaultValue={connection?.displayName}
                  disabled={readOnly || busy}
                  id={`${idPrefix}-guardrail-provider-display`}
                  maxLength={128}
                  {...form.register("displayName")}
                  required
                  placeholder="Company guardrail service"
                />
              </Field>
              <Field>
                <FieldLabel
                  htmlFor={`${idPrefix}-guardrail-provider-provider`}
                  required={!readOnly}
                >
                  Service
                </FieldLabel>
                <Select
                  disabled={readOnly || busy || connection !== undefined}
                  value={provider}
                  onValueChange={(value) => {
                    form.unregister(["credentials", "endpoint"])
                    form.setValue(
                      "provider",
                      zGuardrailConnectionInputWritable.shape.provider.parse(value)
                    )
                  }}
                >
                  <SelectTrigger id={`${idPrefix}-guardrail-provider-provider`} className="w-full">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectGroup>
                      {zGuardrailConnectionInputWritable.shape.provider.options.map((value) => (
                        <SelectItem key={value} value={value}>
                          <GuardrailProviderIcon provider={value} />
                          {guardrailProviderLabels[value]}
                        </SelectItem>
                      ))}
                    </SelectGroup>
                  </SelectContent>
                </Select>
                {!connection && providerDescriptions[provider] ? (
                  <FieldDescription>{providerDescriptions[provider]}</FieldDescription>
                ) : null}
              </Field>
              {provider === "Webhook" ? (
                <Field>
                  <FieldLabel
                    htmlFor={`${idPrefix}-guardrail-provider-endpoint`}
                    required={!readOnly}
                  >
                    Webhook service URL
                  </FieldLabel>
                  <Input
                    defaultValue={connection?.endpoint}
                    disabled={readOnly || busy}
                    id={`${idPrefix}-guardrail-provider-endpoint`}
                    {...form.register("endpoint")}
                    placeholder="https://guardrails.example.com"
                    required
                    type="url"
                  />
                  {!readOnly ? (
                    <FieldDescription>
                      Root URL without a path or query. Uses /request and /response.
                      {scope.cluster
                        ? ` Private addresses and services in ${scope.cluster.name} are allowed.`
                        : null}
                    </FieldDescription>
                  ) : null}
                </Field>
              ) : null}
              {provider === "Bedrock" ? (
                <Field>
                  <FieldLabel
                    htmlFor={`${idPrefix}-guardrail-provider-region`}
                    required={!readOnly}
                  >
                    AWS region
                  </FieldLabel>

                  <Popover open={regionOpen} onOpenChange={setRegionOpen}>
                    <PopoverTrigger asChild>
                      <Button
                        aria-expanded={regionOpen}
                        className="w-full justify-between font-normal"
                        disabled={readOnly || busy}
                        id={`${idPrefix}-guardrail-provider-region`}
                        role="combobox"
                        type="button"
                        variant="outline"
                      >
                        <MapPin aria-hidden data-icon="inline-start" />
                        <span className="flex-1 truncate text-left">
                          {awsRegions.find(([value]) => value === region)?.[1] ?? region}
                          <span className="ml-2 text-muted-foreground">{region}</span>
                        </span>
                        <ChevronsUpDown className="shrink-0 text-muted-foreground" />
                      </Button>
                    </PopoverTrigger>
                    <PopoverContent align="start" className="w-(--radix-popover-trigger-width) p-0">
                      <Command>
                        <CommandInput placeholder="Search AWS regions..." />
                        <CommandList>
                          <CommandEmpty>No matching regions.</CommandEmpty>
                          <CommandGroup>
                            {awsRegions.map(([value, label]) => (
                              <CommandItem
                                data-checked={region === value}
                                key={value}
                                onSelect={() => {
                                  form.setValue("region", value)
                                  setRegionOpen(false)
                                }}
                                value={`${label} ${value}`}
                              >
                                <MapPin aria-hidden />
                                <span className="min-w-0 flex-1">
                                  <span className="block">{label}</span>
                                  <span className="text-xs text-muted-foreground">{value}</span>
                                </span>
                              </CommandItem>
                            ))}
                          </CommandGroup>
                        </CommandList>
                      </Command>
                    </PopoverContent>
                  </Popover>
                  {!readOnly ? (
                    <FieldDescription>
                      We list the guardrails available in this region.
                    </FieldDescription>
                  ) : null}
                </Field>
              ) : null}
              <div className="flex flex-col gap-4" key={provider}>
                {credentialStatus ? (
                  <p className="text-xs text-muted-foreground">{credentialStatus}</p>
                ) : null}
                {!readOnly ? (
                  <>
                    {provider === "Bedrock" ? (
                      (
                        [
                          ["accessKeyId", "AWS access key ID"],
                          ["secretAccessKey", "AWS secret access key"],
                          ["sessionToken", "AWS session token"],
                        ] as const
                      ).map(([field, label]) => {
                        const required =
                          field !== "sessionToken" && !connection?.credentialsConfigured
                        const id = `${idPrefix}-guardrail-aws-${field}`
                        return (
                          <Field key={field}>
                            <FieldLabel htmlFor={id} required={required}>
                              {label}
                            </FieldLabel>
                            <Input
                              autoComplete={field === "accessKeyId" ? "off" : "new-password"}
                              disabled={busy}
                              id={id}
                              type="password"
                              required={required}
                              {...form.register(`credentials.${field}`, optional)}
                            />
                            {field === "sessionToken" && (
                              <FieldDescription>
                                Optional for temporary credentials.
                              </FieldDescription>
                            )}
                          </Field>
                        )
                      })
                    ) : (
                      <Field>
                        <FieldLabel
                          htmlFor={`${idPrefix}-guardrail-provider-secret`}
                          required={credentialsRequired}
                        >
                          {credentialLabels[provider]}
                        </FieldLabel>
                        {provider === "ModelArmor" ? (
                          <Textarea
                            autoComplete="off"
                            className="min-h-40 font-mono"
                            disabled={busy}
                            id={`${idPrefix}-guardrail-provider-secret`}
                            {...form.register("credentials.googleCredentialsJson", optional)}
                            placeholder="Paste supported Google ADC credential JSON"
                            required={!connection?.credentialsConfigured}
                            spellCheck={false}
                          />
                        ) : (
                          <Input
                            autoComplete="new-password"
                            disabled={busy}
                            id={`${idPrefix}-guardrail-provider-secret`}
                            {...form.register("credentials.apiKey", optional)}
                            type="password"
                            required={credentialsRequired}
                          />
                        )}
                        {provider === "ModelArmor" ? (
                          <FieldDescription>
                            Use supported Google ADC credential JSON.
                          </FieldDescription>
                        ) : null}
                      </Field>
                    )}
                  </>
                ) : null}
              </div>
              {provider === "Webhook" && !readOnly ? (
                <FieldDescription>
                  Implement the{" "}
                  <a
                    className="underline underline-offset-4"
                    href="https://agentgateway.dev/docs/standalone/latest/documentation/llm/prompt-guards/webhooks/"
                    rel="noreferrer"
                    target="_blank"
                  >
                    guardrail webhook contract
                  </a>
                  .
                </FieldDescription>
              ) : null}
              <Accordion
                collapsible
                type="single"
                value={advanced ? "advanced" : ""}
                onValueChange={(value) => setAdvanced(value === "advanced")}
              >
                <AccordionItem value="advanced">
                  <AccordionTrigger>Advanced</AccordionTrigger>
                  <AccordionContent forceMount hidden={!advanced}>
                    <FieldGroup>
                      {provider === "AccuKnox" ? (
                        <Field>
                          <FieldLabel htmlFor={`${idPrefix}-guardrail-provider-endpoint`}>
                            Webhook service URL
                          </FieldLabel>
                          <Input
                            defaultValue={
                              connection?.endpoint !== accuknoxEndpoint ? connection?.endpoint : ""
                            }
                            disabled={readOnly || busy}
                            id={`${idPrefix}-guardrail-provider-endpoint`}
                            {...form.register("endpoint")}
                            onInvalid={() => setAdvanced(true)}
                            placeholder={accuknoxEndpoint}
                            type="url"
                          />
                          {!readOnly ? (
                            <FieldDescription>
                              Leave blank to use {accuknoxEndpoint}. Overrides must be a root URL
                              without a path or query.
                            </FieldDescription>
                          ) : null}
                        </Field>
                      ) : null}
                      <Field>
                        <FieldLabel htmlFor={`${idPrefix}-guardrail-provider-description`}>
                          Description
                        </FieldLabel>
                        <Textarea
                          defaultValue={connection?.description}
                          disabled={readOnly || busy}
                          id={`${idPrefix}-guardrail-provider-description`}
                          maxLength={2048}
                          {...form.register("description")}
                        />
                      </Field>
                    </FieldGroup>
                  </AccordionContent>
                </AccordionItem>
              </Accordion>
              {connection?.status.state === "Error" && connection.status.message ? (
                <Alert variant="destructive">
                  <CircleAlert aria-hidden />
                  <AlertTitle>Provider error</AlertTitle>
                  <AlertDescription>{connection.status.message}</AlertDescription>
                </Alert>
              ) : null}
              {error ? (
                <Alert variant="destructive">
                  <CircleAlert aria-hidden />
                  <AlertTitle>Provider not saved</AlertTitle>
                  <AlertDescription>{error}</AlertDescription>
                </Alert>
              ) : null}
            </FieldGroup>
          </SheetBody>
          {!readOnly ? (
            <SheetFooter>
              {credential ? (
                <div className="flex items-start justify-between gap-4">
                  <div className="min-w-0 space-y-1" role="status">
                    <CredentialProgress credential={credential} />
                    <p className="text-sm text-muted-foreground">
                      {credential.message}
                      {credential.can_cancel && !credential.problem
                        ? " You can close this form. Delivery continues."
                        : null}
                    </p>
                  </div>
                  {credential.can_cancel ? (
                    <Button
                      disabled={canceling}
                      onClick={() => cancelSubmission(credential.id)}
                      type="button"
                      variant="outline"
                    >
                      Cancel submission
                    </Button>
                  ) : null}
                </div>
              ) : null}
              {progressError ? (
                <p className="text-sm text-destructive" role="alert">
                  Could not check progress. {progressError.message}
                </p>
              ) : null}
              <LoadingButton
                disabled={busy}
                pending={pending}
                pendingLabel="Saving..."
                type="submit"
              >
                <Save data-icon="inline-start" />
                {connection ? "Save changes" : "Add provider"}
              </LoadingButton>
            </SheetFooter>
          ) : null}
        </form>
      </SheetContent>
    </Sheet>
  )
}
