import { isChatModel } from "@/lib/validation/inference"
import { allPages, browserCall, unwrap } from "@/lib/gateway/call"
import {
  listInferenceProviders,
  listInferencePools,
  type InferenceProvider,
  type InferencePool,
  type SandboxInferenceModelRef,
} from "@/lib/gateway/client"
import { LoadingButton } from "@/components/interior/loading-button"
import Link from "next/link"
import type { UrlObject } from "node:url"
import { queryOptions, useQuery } from "@tanstack/react-query"
import {
  Brain,
  CircleAlert,
  ExternalLink,
  Layers3,
  RefreshCw,
  TriangleAlert,
  X,
} from "lucide-react"
import * as React from "react"
import { formatCompactNumber } from "@/lib/format"
import {
  Accordion,
  AccordionContent,
  AccordionItem,
  AccordionTrigger,
} from "@/components/ui/accordion"
import { Badge } from "@/components/ui/badge"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "@/components/ui/empty"
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field"
import { Switch } from "@/components/ui/switch"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { type SandboxActionScope } from "@/features/sandboxes/actions"
import { ProviderIcon, providerKindLabels } from "@/features/inference/providers/provider-shared"
import { type InferenceDraft, formIdByStep, StepNavigation } from "./wizard-form"

type ModelsStepProps = {
  inferenceProviders: InferenceProvider[]
  inferencePools: InferencePool[]
  inference?: InferenceDraft
  providersHref: UrlObject
  scope: SandboxActionScope
  onChangeAction: (inference?: InferenceDraft) => void
  onNext: () => void
}

function modelKey(ref?: SandboxInferenceModelRef) {
  return ref ? JSON.stringify([ref.scope, ref.provider, ref.model]) : ""
}
export function ModelsStep({
  inferenceProviders,
  inferencePools,
  inference,
  providersHref,
  scope,
  onChangeAction,
  onNext,
}: ModelsStepProps) {
  const { workspaceId } = scope
  const catalog = useQuery(
    queryOptions({
      queryKey: ["sandbox-inference", scope.basePath, workspaceId],
      enabled: false,
      retry: false,
      gcTime: 0,
      queryFn: async ({ signal }) => {
        const call = browserCall(workspaceId, signal)
        const [providers, pools] = await Promise.all([
          unwrap<InferenceProvider[]>(
            allPages(
              (query) => listInferenceProviders({ ...call, query }),
              (page) => page.providers
            )
          ),
          workspaceId
            ? unwrap<InferencePool[]>(
                allPages(
                  (query) => listInferencePools({ ...browserCall(workspaceId, signal), query }),
                  (page) => page.pools
                )
              )
            : [],
        ])
        return { providers, pools }
      },
    })
  )
  const { providers: availableProviders, pools } = catalog.data ?? {
    providers: inferenceProviders,
    pools: inferencePools,
  }
  const refreshError = catalog.error?.message
  const [invalidSubmit, setInvalidSubmit] = React.useState(false)
  const [submitting, setSubmitting] = React.useState(false)
  const selected = inference?.models ?? []
  const providers = React.useMemo(
    () => availableProviders.filter((provider) => provider.kind !== "ClaudeSubscription"),
    [availableProviders]
  )

  const refs = new Map(selected.map((ref) => [modelKey(ref), ref] as const))
  const providersByReference = React.useMemo(
    () =>
      new Map(
        providers.map((provider) => [JSON.stringify([provider.scope, provider.id]), provider])
      ),
    [providers]
  )
  const poolsById = React.useMemo(() => new Map(pools.map((pool) => [pool.id, pool])), [pools])
  const selectedCountByProvider = new Map<string, number>()
  for (const ref of selected) {
    const provider = JSON.stringify([ref.scope, ref.provider])
    selectedCountByProvider.set(provider, (selectedCountByProvider.get(provider) ?? 0) + 1)
  }

  const defaultRefKey = modelKey(inference?.default_model)
  const smallKey = modelKey(inference?.small_model)
  const attachmentKey = modelKey(inference?.attachment_model)
  // Accordion reads defaultValue only at mount. Open the providers that hold a
  // selection in edit mode, or the first provider when starting empty.
  const providerKeys = providers.map((provider) => JSON.stringify([provider.scope, provider.id]))
  const selectedProviders = providerKeys.filter((key) => selectedCountByProvider.has(key))
  const initiallyOpenProviders = selectedProviders.length
    ? selectedProviders
    : providerKeys.slice(0, 1)

  // Pools and refs missing from the catalog are offered as chat models.
  function chatModel(ref: SandboxInferenceModelRef) {
    const model = providersByReference
      .get(JSON.stringify([ref.scope, ref.provider]))
      ?.models.find((item) => item.id === ref.model)
    return !model || isChatModel(model)
  }

  function toggleModel(ref: SandboxInferenceModelRef, checked: boolean) {
    const key = modelKey(ref)
    if (checked) {
      const models = [...selected, ref]
      const default_model = inference?.default_model ?? (chatModel(ref) ? ref : undefined)
      onChangeAction(default_model ? { ...inference, models, default_model } : { models })
      setInvalidSubmit(false)
      return
    }

    if (!inference) {
      return
    }

    const models = selected.filter((item) => modelKey(item) !== key)
    if (models.length === 0) {
      onChangeAction(undefined)
      return
    }

    const default_model = defaultRefKey === key ? models.find(chatModel) : inference.default_model
    onChangeAction(
      default_model
        ? {
            ...inference,
            models,
            default_model,
            small_model: smallKey === key ? undefined : inference.small_model,
            attachment_model: attachmentKey === key ? undefined : inference.attachment_model,
          }
        : { models }
    )
  }

  function setOptionalModel(field: "small_model" | "attachment_model", value: string) {
    if (!inference) {
      return
    }
    if (value === "none") {
      onChangeAction({ ...inference, [field]: undefined })
      return
    }
    const model = refs.get(value)
    if (model) {
      onChangeAction({ ...inference, [field]: model })
    }
  }

  // One options feed both selects; display names fall back to raw IDs when a
  // provider or model no longer exists in the catalog (e.g. stale edit draft).
  const modelOptions: React.ReactElement[] = []
  const attachmentModelOptions: React.ReactElement[] = []
  for (const ref of selected.filter(chatModel)) {
    const key = modelKey(ref)
    const provider = providersByReference.get(JSON.stringify([ref.scope, ref.provider]))
    const model = provider?.models.find((item) => item.id === ref.model)
    const pool = ref.provider === "agentz-pools" ? poolsById.get(ref.model) : undefined
    const option = (
      <SelectItem key={key} value={key}>
        {pool ? <Layers3 /> : <Brain />}
        <span className="truncate">{pool?.display_name ?? model?.display_name ?? ref.model}</span>
        <span className="truncate text-muted-foreground">
          {pool ? "Inference Pool" : (provider?.display_name ?? ref.provider)}
        </span>
      </SelectItem>
    )
    modelOptions.push(option)
    const contract = pool?.contract ?? model
    if (contract?.capabilities.attachment && contract.modalities.input.includes("image"))
      attachmentModelOptions.push(option)
  }
  return (
    <form
      id={formIdByStep.models}
      className="flex min-h-full w-full min-w-0 flex-col gap-5"
      onSubmit={(event) => {
        event.preventDefault()
        if (!inference?.default_model) {
          setInvalidSubmit(true)
          return
        }
        setSubmitting(true)
        onNext()
      }}
      noValidate
    >
      {providers.length === 0 && pools.length === 0 ? (
        <Empty className="min-h-72 flex-none gap-6 border-2 border-dashed border-muted-foreground/50 bg-muted/20 px-6 py-10 sm:py-12">
          <EmptyHeader>
            <EmptyMedia className="size-12 rounded-full bg-primary/10 text-primary">
              <Brain className="size-6" aria-hidden="true" />
            </EmptyMedia>
            <EmptyTitle>Connect an inference provider</EmptyTitle>
            <EmptyDescription>
              Your draft stays here while you configure a provider in a new tab.
            </EmptyDescription>
          </EmptyHeader>
          <EmptyContent>
            <div className="flex flex-wrap items-center justify-center gap-2">
              <Button asChild>
                <Link href={providersHref} target="_blank" rel="noreferrer">
                  Open provider setup
                  <ExternalLink data-icon="inline-end" />
                </Link>
              </Button>
              <LoadingButton
                pending={catalog.isFetching}
                type="button"
                variant="ghost"
                onClick={() => void catalog.refetch()}
              >
                <RefreshCw data-icon="inline-start" /> Refresh
              </LoadingButton>
            </div>
            {refreshError ? (
              <Alert variant="destructive">
                <CircleAlert aria-hidden="true" />
                <AlertDescription>{refreshError}</AlertDescription>
              </Alert>
            ) : null}
          </EmptyContent>
        </Empty>
      ) : (
        <div className="grid min-h-0 items-start gap-5 lg:grid-cols-[minmax(0,1fr)_19rem]">
          <div className="order-2 min-w-0 lg:order-1">
            {pools.length > 0 ? (
              <section className="mb-5 overflow-hidden rounded-lg border">
                <div className="border-b bg-muted/30 px-3 py-2.5">
                  <h2 className="flex items-center gap-2 text-sm font-medium">
                    <Layers3 className="size-4" />
                    Pools
                  </h2>
                  <p className="text-xs text-muted-foreground">
                    A Pool routes one model name through an ordered list of models.
                  </p>
                </div>
                <div className="divide-y">
                  {pools.map((pool) => {
                    const ref: SandboxInferenceModelRef = {
                      scope: "Workspace",
                      provider: "agentz-pools",
                      model: pool.id,
                    }
                    const active = refs.has(modelKey(ref))
                    const available = pool.state === "Ready" || pool.state === "PartiallyDegraded"
                    const failures = pool.member_statuses.filter((member) => !member.ready)
                    return (
                      <label
                        key={pool.id}
                        className={`flex items-start gap-3 px-3 py-3 transition-colors ${available || active ? "cursor-pointer hover:bg-muted/50" : "cursor-not-allowed text-muted-foreground"} ${active ? "bg-primary/5" : ""}`}
                      >
                        <Layers3 className="mt-0.5 size-4 shrink-0 text-muted-foreground" />
                        <div className="min-w-0 flex-1">
                          <div className="flex flex-wrap items-center gap-2">
                            <span className="truncate text-sm font-medium">
                              {pool.display_name}
                            </span>
                            <Badge
                              variant={
                                pool.state === "Ready"
                                  ? "success"
                                  : pool.state === "PartiallyDegraded"
                                    ? "warning"
                                    : pool.state === "Degraded"
                                      ? "destructive"
                                      : "pending"
                              }
                            >
                              {pool.state === "PartiallyDegraded" ? "Partial" : pool.state}
                            </Badge>
                          </div>
                          <div className="mt-1 flex flex-wrap items-center gap-1.5 text-xs text-muted-foreground">
                            <span>
                              {pool.members.length} {pool.members.length === 1 ? "model" : "models"}
                            </span>
                            {pool.protocol ? (
                              <>
                                <span aria-hidden>·</span>
                                <span className="flex items-center gap-1">
                                  <ProviderIcon
                                    provider={
                                      pool.protocol === "Anthropic" ? "anthropic" : "openai"
                                    }
                                    className="size-3.5"
                                  />
                                  {pool.protocol} primary
                                </span>
                              </>
                            ) : null}
                            {pool.contract ? (
                              <>
                                <span aria-hidden>·</span>
                                <span>
                                  {formatCompactNumber(pool.contract.limits.context)} context
                                </span>
                              </>
                            ) : null}
                          </div>
                          {pool.state === "PartiallyDegraded" || pool.warnings.length ? (
                            <Alert variant="warning" className="mt-2">
                              <TriangleAlert aria-hidden="true" />
                              <AlertDescription>
                                {failures.length
                                  ? `${failures.map((member) => `${member.provider}/${member.model}`).join(", ")} unavailable. `
                                  : ""}
                                {pool.warnings.length
                                  ? "Requests that use provider-specific fields may fail when this Pool switches models."
                                  : ""}
                              </AlertDescription>
                            </Alert>
                          ) : null}
                        </div>
                        <Switch
                          checked={active}
                          disabled={!available && !active}
                          onCheckedChange={(checked) => toggleModel(ref, checked)}
                          aria-label={`${active ? "Remove" : "Add"} ${pool.display_name}`}
                        />
                      </label>
                    )
                  })}
                </div>
              </section>
            ) : null}
            <Accordion
              type="multiple"
              defaultValue={initiallyOpenProviders}
              className="overflow-hidden rounded-lg border"
            >
              {providers.map((provider) => {
                const providerReference = JSON.stringify([provider.scope, provider.id])
                const selectedCount = selectedCountByProvider.get(providerReference) ?? 0
                return (
                  <AccordionItem key={providerReference} value={providerReference}>
                    <AccordionTrigger className="px-3 hover:bg-muted/50 hover:no-underline **:data-[slot=accordion-trigger-icon]:ml-0!">
                      <div className="flex min-w-0 items-center gap-2.5">
                        <ProviderIcon
                          provider={provider.catalog_provider}
                          kind={provider.kind}
                          className="size-4 shrink-0"
                        />
                        <span className="truncate font-medium">{provider.display_name}</span>
                        <Badge variant="outline">{provider.scope}</Badge>
                        <span className="hidden truncate text-xs text-muted-foreground md:inline">
                          {providerKindLabels[provider.kind]}
                        </span>
                      </div>
                      <div className="ml-auto flex shrink-0 items-center gap-1.5">
                        {selectedCount > 0 ? (
                          <Badge variant="secondary">{selectedCount} selected</Badge>
                        ) : null}
                        {provider.state !== "Ready" ? (
                          <Badge
                            variant={provider.state === "Degraded" ? "destructive" : "pending"}
                          >
                            {provider.state}
                          </Badge>
                        ) : null}
                      </div>
                    </AccordionTrigger>
                    <AccordionContent className="p-0">
                      {provider.models.length === 0 ? (
                        <p className="border-t px-3 py-4 text-sm text-muted-foreground">
                          This provider has no models.
                        </p>
                      ) : (
                        <div className="divide-y border-t">
                          {provider.models.map((model) => {
                            const ref: SandboxInferenceModelRef = {
                              scope: provider.scope,
                              provider: provider.id,
                              model: model.id,
                            }
                            const active = refs.has(modelKey(ref))
                            return (
                              <label
                                key={JSON.stringify([provider.scope, provider.id, model.id])}
                                className={`flex cursor-pointer items-center gap-3 px-3 py-2.5 transition-colors hover:bg-muted/50 ${active ? "bg-primary/5" : ""}`}
                              >
                                <div className="min-w-0 flex-1">
                                  <span className="block truncate text-sm font-medium">
                                    {model.display_name}
                                  </span>
                                  <div className="flex min-w-0 items-center gap-1.5 text-xs text-muted-foreground">
                                    <span className="truncate font-mono">{model.id}</span>
                                    <span aria-hidden="true">·</span>
                                    <span className="shrink-0 tabular-nums">
                                      {formatCompactNumber(model.limits.context)} context
                                    </span>
                                  </div>
                                </div>
                                <div className="ml-auto flex shrink-0 items-center gap-1.5">
                                  {model.capabilities.tool_call ? (
                                    <Badge variant="outline">Tools</Badge>
                                  ) : null}
                                  {model.capabilities.reasoning ? (
                                    <Badge variant="outline">Reasoning</Badge>
                                  ) : null}
                                </div>
                                <Switch
                                  checked={active}
                                  onCheckedChange={(checked) => toggleModel(ref, checked)}
                                  aria-label={`${active ? "Remove" : "Add"} ${model.display_name}`}
                                />
                              </label>
                            )
                          })}
                        </div>
                      )}
                    </AccordionContent>
                  </AccordionItem>
                )
              })}
            </Accordion>
          </div>
          <aside className="order-1 min-w-0 lg:sticky lg:top-0 lg:order-2 lg:self-start">
            <div className="overflow-hidden rounded-lg border">
              <div className="flex items-center justify-between border-b bg-muted/30 px-4 py-2.5">
                <h2 className="text-sm font-medium">Selected models</h2>
                <Badge variant="secondary">{selected.length}</Badge>
              </div>
              <div className="space-y-4 p-4">
                {selected.length === 0 ? (
                  <p className="rounded-md border-2 border-dashed border-muted-foreground/50 p-4 text-center text-sm text-muted-foreground">
                    Expand a provider to start adding models.
                  </p>
                ) : (
                  <ul className="divide-y rounded-md border">
                    {selected.map((ref) => {
                      const key = modelKey(ref)
                      const provider = providersByReference.get(
                        JSON.stringify([ref.scope, ref.provider])
                      )
                      const model = provider?.models.find((item) => item.id === ref.model)
                      const pool =
                        ref.provider === "agentz-pools" ? poolsById.get(ref.model) : undefined
                      const displayName = pool?.display_name ?? model?.display_name ?? ref.model
                      return (
                        <li key={key} className="flex items-center gap-2.5 px-3 py-2">
                          {pool ? (
                            <Layers3 className="size-4 shrink-0 text-muted-foreground" />
                          ) : provider ? (
                            <ProviderIcon
                              provider={provider.catalog_provider}
                              kind={provider.kind}
                              className="size-4 shrink-0"
                            />
                          ) : (
                            <Brain className="size-4 shrink-0 text-muted-foreground" />
                          )}
                          <div className="min-w-0 flex-1">
                            <div className="truncate text-sm font-medium">{displayName}</div>
                            <div className="truncate text-xs text-muted-foreground">
                              {pool ? "Inference Pool" : (provider?.display_name ?? ref.provider)}
                            </div>
                          </div>
                          {key === defaultRefKey ? <Badge variant="outline">Default</Badge> : null}
                          {key === smallKey ? <Badge variant="outline">Small</Badge> : null}
                          {key === attachmentKey ? (
                            <Badge variant="outline">Attachments</Badge>
                          ) : null}
                          <Button
                            type="button"
                            variant="ghost"
                            size="icon-sm"
                            aria-label={`Remove ${displayName}`}
                            onClick={() => toggleModel(ref, false)}
                          >
                            <X />
                          </Button>
                        </li>
                      )
                    })}
                  </ul>
                )}
                <Field>
                  <FieldLabel required>Default model</FieldLabel>
                  <Select
                    value={defaultRefKey ?? ""}
                    onValueChange={(value) => {
                      const model = refs.get(value)
                      if (!inference || !model) {
                        return
                      }
                      onChangeAction({ ...inference, default_model: model })
                    }}
                    disabled={modelOptions.length === 0}
                  >
                    <SelectTrigger
                      className="w-full"
                      aria-label="Default model"
                      aria-required="true"
                    >
                      <SelectValue placeholder="Choose a default model" />
                    </SelectTrigger>
                    <SelectContent>{modelOptions}</SelectContent>
                  </Select>
                  <FieldDescription>
                    We use this model for new sessions and Workflow runs.
                  </FieldDescription>
                </Field>
                <Field>
                  <FieldLabel>Attachment model</FieldLabel>
                  <Select
                    value={attachmentKey ?? "none"}
                    onValueChange={(value) => setOptionalModel("attachment_model", value)}
                    disabled={attachmentModelOptions.length === 0}
                  >
                    <SelectTrigger className="w-full" aria-label="Attachment model">
                      <SelectValue placeholder="Use capable default model" />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value="none">
                        <Brain /> Use capable default model
                      </SelectItem>
                      {attachmentModelOptions}
                    </SelectContent>
                  </Select>
                  <FieldDescription>
                    Optional model that processes images and scanned PDF pages.
                  </FieldDescription>
                </Field>
                <Field>
                  <FieldLabel>Small model</FieldLabel>
                  <Select
                    value={smallKey ?? "none"}
                    onValueChange={(value) => setOptionalModel("small_model", value)}
                    disabled={modelOptions.length === 0}
                  >
                    <SelectTrigger className="w-full" aria-label="Small model">
                      <SelectValue placeholder="Not set" />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value="none">
                        <Brain /> Not set
                      </SelectItem>
                      {modelOptions}
                    </SelectContent>
                  </Select>
                  <FieldDescription>
                    Optional lightweight model for background tasks.
                  </FieldDescription>
                </Field>
                {invalidSubmit && !inference?.default_model ? (
                  <FieldError errors={[{ message: "Select a chat model to continue." }]} />
                ) : null}
              </div>
            </div>
          </aside>
        </div>
      )}
      <StepNavigation
        pending={submitting}

        disabled={submitting || (providers.length === 0 && pools.length === 0)}
      />
    </form>
  )
}
