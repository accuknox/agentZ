"use client"

import { CopyButton } from "@/components/interior/copy-button"
import { LoadingButton } from "@/components/interior/loading-button"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import { FieldGroup } from "@/components/ui/field"
import {
  Sheet,
  SheetBody,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/sheet"
import { browserCall, type GatewayScope } from "@/lib/gateway/call"
import {
  getInferenceProviderUsage,
  type InferenceProvider,
  type InferenceProviderWriteDiscriminatorWritable,
} from "@/lib/gateway/client"
import { zInferenceProviderWriteDiscriminatorWritable } from "@/lib/gateway/client/zod.gen"
import { zodResolver } from "@hookform/resolvers/zod"
import { CircleAlert, Save } from "lucide-react"
import * as React from "react"
import { FormProvider, useFieldArray, useForm, useWatch, type FieldPath } from "react-hook-form"
import { toast } from "sonner"
import { useAttempt } from "@/hooks/use-attempt"
import { providerSubmission } from "./provider-encryption"
import { useProviderCredential } from "./use-provider-credential"
import { CredentialProgress } from "@/features/credentials/credential-progress"
import { saveInferenceProviderAction } from "./actions"
import { ModelMetadataDialog } from "./model-metadata-dialog"
import { ProviderCredentials } from "./provider-connection"
import { isSubscriptionProvider } from "./provider-form"
import { ProviderIdentity } from "./provider-identity"
import { ProviderModels } from "./provider-models"
import {
  providerSchema,
  providerServerErrorFields,
  providerServerErrorPathSchema,
} from "./provider-schema"
import { ProviderIcon } from "./provider-shared"
import { ProviderSubscription, type SubscriptionOAuthState } from "./provider-subscription"

export function ProviderSheet({
  provider,
  open,
  onOpenChange,
  scope,
}: {
  provider?: InferenceProvider
  open: boolean
  onOpenChange: (open: boolean) => void
  scope: GatewayScope
}) {
  const defaults = provider
    ? zInferenceProviderWriteDiscriminatorWritable.parse(
        isSubscriptionProvider(provider.kind) ? provider : { ...provider, credentials: {} }
      )
    : ({
        display_name: "",
        catalog_provider: "openai",
        kind: "OpenAI",
        openai: {},
        models: [],
        credentials: {},
      } satisfies InferenceProviderWriteDiscriminatorWritable)
  const formSchema = React.useMemo(() => providerSchema(provider), [provider])
  const form = useForm<InferenceProviderWriteDiscriminatorWritable>({
    defaultValues: defaults,
    resolver: zodResolver(formSchema),
    criteriaMode: "all",
  })
  const {
    fields: modelFields,
    replace: replaceModels,
    remove: removeModel,
  } = useFieldArray({
    control: form.control,
    name: "models",
    keyName: "key",
  })
  const kind = useWatch({ control: form.control, name: "kind", defaultValue: defaults.kind })
  const isSubscription = isSubscriptionProvider(kind)
  const catalogProvider = useWatch({
    control: form.control,
    name: "catalog_provider",
    defaultValue: defaults.catalog_provider,
  })
  const { getValues } = form
  const [editingModel, setEditingModel] = React.useState<number>()
  const [submitError, setSubmitError] = React.useState("")
  const [submitErrors, setSubmitErrors] = React.useState<string[]>([])
  const [subscriptionOAuth, setSubscriptionOAuth] = React.useState<SubscriptionOAuthState>({
    status: "idle",
  })
  const connected =
    subscriptionOAuth.status === "connected" ? subscriptionOAuth.connection : undefined
  const [impact, setImpact] = React.useState<{
    values: InferenceProviderWriteDiscriminatorWritable
    pools: string[]
    sandboxes: string[]
  }>()
  const [pending, startTransition] = React.useTransition()

  const availableIDs = new Set(connected?.models.map((model) => model.id))
  const unavailableModels = connected
    ? modelFields.filter((model) => !availableIDs.has(model.id))
    : []

  const onSubscriptionChange = React.useCallback(
    (result: SubscriptionOAuthState) => {
      setSubscriptionOAuth(result)
      if (result.status === "starting") setSubmitError("")
      if (result.status !== "connected") return
      setSubmitError("")
      setSubmitErrors([])
      // Tickets validate full model metadata. Keep selected IDs and leave
      // unavailable models visible so the user can remove them explicitly.
      const available = new Map(result.connection.models.map((model) => [model.id, model]))
      const selected = provider ? getValues("models") : result.connection.models
      replaceModels(selected.map((model) => available.get(model.id) ?? model))
    },
    [getValues, provider, replaceModels]
  )

  const operation = useAttempt()
  const {
    seal,
    credential,
    setSubmitted,
    cancel,
    error: statusError,
  } = useProviderCredential(scope, provider)
  React.useEffect(() => {
    if (credential?.state === "active") onOpenChange(false)
  }, [credential?.state, onOpenChange])
  function save(values: InferenceProviderWriteDiscriminatorWritable) {
    setSubmitError("")
    setSubmitErrors([])
    form.clearErrors()
    startTransition(async () => {
      if (credential) return
      if (
        scope.installationId &&
        "credentials" in values &&
        Object.values(values.credentials).some(Boolean)
      ) {
        const { expected, ...submission } = providerSubmission(values, provider)
        const result = await seal({
          ...submission,
          expected: {
            ...expected,
            workspaceId: scope.workspaceId,
            installationId: scope.installationId,
          },
        })
        if (result.error) {
          setSubmitError(result.error.message)
          return
        }
        if (result.warning) toast.warning(result.warning.message)
        setSubmitted(result.credential)
        return
      }
      const body = { provider: values, oauth_ticket: connected?.ticket }
      const result = await saveInferenceProviderAction(
        scope,
        provider
          ? {
              providerName: provider.id,
              body: { ...body, resource_version: provider.resource_version },
            }
          : { body },
        operation(body)
      )
      if (result.error) {
        const details: string[] = []
        const oauthErrors: string[] = []
        const messages = new Map<FieldPath<InferenceProviderWriteDiscriminatorWritable>, string[]>()
        for (const error of result.error.errors ?? []) {
          const errorField = error.field.startsWith("provider.")
            ? error.field.slice("provider.".length)
            : error.field
          if (errorField === "oauth_ticket") {
            oauthErrors.push(error.message)
            continue
          }
          const field =
            providerServerErrorFields.get(errorField) ??
            providerServerErrorPathSchema.safeParse(errorField).data
          if (field) {
            messages.set(field, [...(messages.get(field) ?? []), error.message])
            continue
          }
          details.push(error.message)
        }
        let shouldFocus = true
        for (const [field, errors] of messages) {
          form.setError(
            field,
            { type: "server", message: errors[0], types: { server: errors } },
            { shouldFocus }
          )
          shouldFocus = false
        }
        if (oauthErrors.length) {
          setSubscriptionOAuth({ status: "error", message: oauthErrors.join("\n") })
        }
        if (!result.error.errors?.length || details.length > 0) {
          setSubmitError(result.error.message)
          setSubmitErrors(details)
        }
        return
      }
      toast.success(provider ? "Inference provider updated" : "Inference provider created")
      form.reset()
      onOpenChange(false)
    })
  }

  function handleSubmit(values: InferenceProviderWriteDiscriminatorWritable) {
    if (!provider) {
      if (isSubscription && !connected) {
        setSubmitError("Connect the subscription before adding this provider")
        return
      }
      save(values)
      return
    }

    const current = new Map(provider.models.map((model) => [model.id, model]))
    const changed =
      provider.models.length !== values.models.length ||
      values.models.some((model) => {
        const prior = current.get(model.id)
        return (
          !prior ||
          JSON.stringify(prior.capabilities) !== JSON.stringify(model.capabilities) ||
          JSON.stringify(prior.modalities) !== JSON.stringify(model.modalities) ||
          JSON.stringify(prior.limits) !== JSON.stringify(model.limits) ||
          JSON.stringify(prior.endpoints) !== JSON.stringify(model.endpoints)
        )
      })
    if (!changed) {
      save(values)
      return
    }

    startTransition(async () => {
      const result = await getInferenceProviderUsage({
        ...browserCall(scope),
        path: { providerName: provider.id },
        query: { scope: scope.workspaceId ? "Workspace" : "Organisation" },
      })
      if (result.error) {
        setSubmitError(result.error.message)
        return
      }
      const { pools, sandboxes } = result.data
      if (pools.length === 0) {
        save(values)
        return
      }
      setImpact({ values, pools, sandboxes })
    })
  }

  return (
    <FormProvider {...form}>
      <Sheet open={open} onOpenChange={onOpenChange}>
        <SheetContent size="half">
          <SheetHeader>
            <SheetTitle className="flex items-center gap-2">
              {provider ? (
                <ProviderIcon
                  provider={provider.catalog_provider}
                  kind={provider.kind}
                  className="size-4"
                />
              ) : null}
              {provider ? "Edit inference provider" : "Add inference provider"}
            </SheetTitle>
            <SheetDescription className="sr-only">
              {provider ? "Edit inference provider" : "Add inference provider"}
            </SheetDescription>
            {provider ? (
              <div className="flex items-center gap-1 pt-1 text-xs text-muted-foreground">
                <code className="font-mono">{provider.id}</code>
                <CopyButton content={provider.id} />
              </div>
            ) : null}
          </SheetHeader>

          <form
            className="flex min-h-0 flex-1 flex-col"
            onSubmit={form.handleSubmit(handleSubmit, () => {
              setSubmitError("")
              setSubmitErrors([])
            })}
            noValidate
          >
            <SheetBody>
              <FieldGroup>
                <ProviderIdentity
                  kind={kind}
                  catalogProvider={catalogProvider}
                  provider={provider}
                  open={open}
                  scope={scope}
                  pending={pending}
                  onChange={() => setSubscriptionOAuth({ status: "idle" })}
                />
                {isSubscription ? (
                  <ProviderSubscription
                    open={open}
                    scope={scope}
                    kind={kind}
                    catalogProvider={catalogProvider}
                    provider={provider}
                    pending={pending}
                    startTransition={startTransition}
                    subscriptionOAuth={subscriptionOAuth}
                    onChange={onSubscriptionChange}
                  />
                ) : (
                  <ProviderCredentials kind={kind} editing={Boolean(provider)} />
                )}
                <ProviderModels
                  kind={kind}
                  provider={provider}
                  scope={scope}
                  open={open}
                  catalogProvider={catalogProvider}
                  subscriptionModels={connected?.models}
                  modelFields={modelFields}
                  replaceModels={replaceModels}
                  removeModel={removeModel}
                  unavailableModels={unavailableModels}
                  setEditingModel={setEditingModel}
                />
              </FieldGroup>
            </SheetBody>
            <SheetFooter>
              {scope.installationId && !isSubscription && !credential && (
                <p className="text-sm text-muted-foreground">
                  Your browser encrypts credentials for this cluster. Static headers are public.
                </p>
              )}
              {credential && (
                <div className="flex items-center justify-between gap-2">
                  <CredentialProgress credential={credential} />
                  {credential.can_cancel && (
                    <Button type="button" variant="outline" onClick={() => void cancel()}>
                      Cancel submission
                    </Button>
                  )}
                </div>
              )}
              {statusError && <p role="alert">{statusError.message}</p>}
              {submitError && (
                <Alert className="max-h-32 overflow-y-auto" variant="destructive">
                  <CircleAlert aria-hidden="true" />
                  <AlertTitle>{submitError}</AlertTitle>
                  {submitErrors.length > 0 && (
                    <AlertDescription>
                      <ul className="list-disc space-y-1 pl-4">
                        {submitErrors.map((error) => (
                          <li key={error}>{error}</li>
                        ))}
                      </ul>
                    </AlertDescription>
                  )}
                </Alert>
              )}
              <LoadingButton
                pending={pending}
                type="submit"
                disabled={
                  pending ||
                  Boolean(credential) ||
                  unavailableModels.length > 0 ||
                  (!provider && isSubscription && !connected)
                }
              >
                <Save data-icon="inline-start" />
                {provider ? "Save changes" : "Add provider"}
              </LoadingButton>
            </SheetFooter>
          </form>

          <ModelMetadataDialog
            editingModel={editingModel}
            onCloseAction={() => setEditingModel(undefined)}
          />
          <Dialog open={Boolean(impact)} onOpenChange={(next) => !next && setImpact(undefined)}>
            <DialogContent>
              <DialogHeader>
                <DialogTitle>Update shared Pool contracts?</DialogTitle>
                <DialogDescription>
                  The model capabilities, data types, or limits changed. Saving will recalculate the
                  listed Pools and update the listed Sandboxes and Agents.
                </DialogDescription>
              </DialogHeader>
              {impact ? (
                <div className="space-y-4 text-sm">
                  <div>
                    <p className="font-medium">Pools</p>
                    <p className="text-muted-foreground">{impact.pools.join(", ")}</p>
                  </div>
                  <div>
                    <p className="font-medium">Sandboxes</p>
                    <p className="text-muted-foreground">
                      {impact.sandboxes.length ? impact.sandboxes.join(", ") : "None"}
                    </p>
                  </div>
                </div>
              ) : null}
              <DialogFooter>
                <Button type="button" variant="outline" onClick={() => setImpact(undefined)}>
                  Cancel
                </Button>
                <Button
                  type="button"
                  onClick={() => {
                    if (!impact) return
                    const values = impact.values
                    setImpact(undefined)
                    save(values)
                  }}
                >
                  Update provider
                </Button>
              </DialogFooter>
            </DialogContent>
          </Dialog>
        </SheetContent>
      </Sheet>
    </FormProvider>
  )
}
