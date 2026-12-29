import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Field, FieldError, FieldLabel } from "@/components/ui/field"
import { MultiSelectDropdown } from "@/components/ui/multi-select-dropdown"
import { Spinner } from "@/components/ui/spinner"
import { formatCompactNumber } from "@/lib/format"
import { browserCall, unwrap, type GatewayScope } from "@/lib/gateway/call"
import {
  type InferenceModel,
  type InferenceModelSuggestion,
  type InferenceProvider,
  type InferenceProviderKind,
  type InferenceProviderWriteDiscriminatorWritable,
  listInferenceModelSuggestions,
  refreshInferenceProviderModels,
} from "@/lib/gateway/client"
import {
  zInferenceModelCapabilities,
  zInferenceModelLimits,
  zInferenceModelModalities,
} from "@/lib/gateway/client/zod.gen"
import { queryOptions, useQuery } from "@tanstack/react-query"
import { Brain, Pencil, Trash2, TriangleAlert } from "lucide-react"
import { useFormContext, useFormState } from "react-hook-form"
import { FormSection, isSubscriptionProvider } from "./provider-form"

const capabilities = zInferenceModelCapabilities.keyof().options
const limitFields = zInferenceModelLimits.keyof().options
const modalityFields = zInferenceModelModalities.keyof().options
const blankModel: InferenceModel = {
  id: "",
  display_name: "",
  capabilities: { attachment: false, reasoning: false, temperature: true, tool_call: true },
  modalities: { input: ["text"], output: ["text"] },
  limits: { context: 128000, output: 16384 },
}

function isCompatibleProvider(kind: InferenceProviderKind) {
  return kind === "OpenAICompatible" || kind === "AnthropicCompatible"
}

export function ProviderModels({
  kind,
  provider,
  scope,
  open,
  catalogProvider,
  subscriptionModels,
  modelFields,
  replaceModels,
  removeModel,
  unavailableModels,
  setEditingModel,
}: {
  kind: InferenceProviderKind
  provider?: Pick<InferenceProvider, "id" | "resource_version">
  scope: GatewayScope
  open: boolean
  catalogProvider: string
  subscriptionModels?: InferenceModelSuggestion[]
  modelFields: (InferenceModel & { key: string })[]
  replaceModels: (models: InferenceModel[]) => void
  removeModel: (index: number) => void
  unavailableModels: InferenceModel[]
  setEditingModel: (index: number) => void
}) {
  const form = useFormContext<InferenceProviderWriteDiscriminatorWritable>()
  const { getFieldState } = form
  const formState = useFormState({ control: form.control })
  const isSubscription = isSubscriptionProvider(kind)
  const providerID = provider?.id
  const compatible = isCompatibleProvider(kind)
  const modelCatalog = useQuery(
    queryOptions({
      queryKey: [
        "inferenceModels",
        scope,
        catalogProvider,
        kind,
        providerID,
        provider?.resource_version,
      ],
      enabled:
        open &&
        Boolean(catalogProvider) &&
        (!isSubscription || Boolean(providerID)) &&
        !subscriptionModels,
      queryFn: ({ signal }) => {
        const call = browserCall(scope, signal)
        return unwrap(
          (isSubscriptionProvider(kind) || isCompatibleProvider(kind)) && providerID
            ? refreshInferenceProviderModels({
                ...call,
                path: { providerName: providerID },
                query: { scope: scope.workspaceId ? "Workspace" : "Organisation" },
              })
            : listInferenceModelSuggestions({
                ...call,
                path: { catalogProvider },
                query: { provider_kind: kind },
              })
        )
      },
      retry: false,
      refetchOnWindowFocus: false,
      gcTime: 0,
    })
  )
  const suggestions = subscriptionModels ?? modelCatalog.data?.models ?? []
  let emptyMessage = "No catalog models found. Enter a model ID."
  if (modelCatalog.isError) emptyMessage = "Model catalog unavailable. Enter a model ID."
  if (isSubscription) emptyMessage = "Connect your subscription to see available models."
  return (
    <FormSection icon={Brain} title="Models">
      <Field data-invalid={Boolean(formState.errors.models) || unavailableModels.length > 0}>
        <FieldLabel htmlFor="provider-models" required={!compatible}>
          Models
        </FieldLabel>
        <MultiSelectDropdown
          allowCustomValues={!isSubscription}
          disabled={isSubscription && !provider && !subscriptionModels}
          id="provider-models"
          invalid={Boolean(formState.errors.models) || unavailableModels.length > 0}
          options={[
            ...new Map(
              [...modelFields, ...suggestions].map((model) => [
                model.id,
                {
                  icon: Brain,
                  label:
                    model.display_name === model.id
                      ? model.id
                      : `${model.display_name} (${model.id})`,
                  value: model.id,
                },
              ])
            ).values(),
          ]}
          placeholder="Select models"
          searchPlaceholder={
            isSubscription ? "Search available models..." : "Search or enter a model ID..."
          }
          emptyMessage={emptyMessage}
          value={modelFields.map((model) => model.id)}
          onValueChangeAction={(modelIDs) => {
            const current = form.getValues("models")
            replaceModels(
              modelIDs.map(
                (modelID) =>
                  current.find((model) => model.id === modelID) ??
                  suggestions.find((model) => model.id === modelID) ?? {
                    ...blankModel,
                    id: modelID,
                    display_name: modelID,
                  }
              )
            )
          }}
          aria-describedby="provider-models-error"
          aria-required={!compatible}
        />
        <FieldError errors={[formState.errors.models]} id="provider-models-error">
          {unavailableModels.length > 0
            ? `Remove unavailable models before saving: ${unavailableModels.map((model) => model.id).join(", ")}`
            : undefined}
        </FieldError>
      </Field>
      {compatible &&
        (!providerID ? (
          <p className="text-sm text-muted-foreground">
            Save this provider first to discover models from its endpoint.
          </p>
        ) : (
          <div className="flex items-center justify-between gap-2 text-sm text-muted-foreground">
            <span>
              {modelCatalog.isSuccess && !suggestions.length
                ? "The saved endpoint returned an empty catalog."
                : "Discovery uses the saved endpoint and credentials."}
            </span>
            <Button
              type="button"
              variant="outline"
              disabled={modelCatalog.isFetching}
              onClick={() => void modelCatalog.refetch()}
            >
              Refresh models
            </Button>
          </div>
        ))}
      {modelCatalog.isFetching && !subscriptionModels && (
        <p aria-live="polite" className="flex items-center gap-2 text-sm text-muted-foreground">
          <Spinner />
          Loading model catalog...
        </p>
      )}
      {modelCatalog.isError && !subscriptionModels && (
        <Alert variant="warning">
          <TriangleAlert aria-hidden="true" />
          <AlertTitle>Model catalog unavailable</AlertTitle>
          <AlertDescription>
            <p>{modelCatalog.error.message}</p>
            {!isSubscription && <p>You can still enter model IDs manually.</p>}
          </AlertDescription>
          <Button
            type="button"
            variant="outline"
            aria-label="Retry model catalog"
            disabled={modelCatalog.isFetching}
            onClick={() => void modelCatalog.refetch()}
          >
            Retry
          </Button>
        </Alert>
      )}
      <div className="space-y-1">
        {modelFields.map((model, index) => (
          <div
            key={model.key}
            className="flex items-center gap-1 rounded-md px-2 py-1.5 hover:bg-muted/50"
          >
            <div className="min-w-0 flex-1">
              <div className="truncate text-sm font-medium">{model.display_name}</div>
              <div className="truncate text-xs text-muted-foreground">
                <span className="font-mono">{model.id}</span>
                <span aria-hidden> · </span>
                <span className="tabular-nums">
                  {formatCompactNumber(model.limits.context)} context
                </span>
                {model.endpoints?.length ? (
                  <>
                    <span aria-hidden> · </span>
                    <span className="font-mono">{model.endpoints.join(", ")}</span>
                  </>
                ) : null}
              </div>
              <FieldError
                errors={[
                  getFieldState(`models.${index}.id`, formState).error,
                  getFieldState(`models.${index}.display_name`, formState).error,
                  getFieldState(`models.${index}.api`, formState).error,
                  getFieldState(`models.${index}.catalog_provider`, formState).error,
                  getFieldState(`models.${index}.endpoints`, formState).error,
                  ...limitFields.map(
                    (key) => getFieldState(`models.${index}.limits.${key}`, formState).error
                  ),
                  ...capabilities.map(
                    (key) => getFieldState(`models.${index}.capabilities.${key}`, formState).error
                  ),
                  ...modalityFields.map(
                    (key) => getFieldState(`models.${index}.modalities.${key}`, formState).error
                  ),
                ]}
              />
            </div>
            {!isSubscription ? (
              <Button
                type="button"
                variant="ghost"
                size="icon-sm"
                aria-label={`Edit ${model.display_name} metadata`}
                onClick={() => setEditingModel(index)}
              >
                <Pencil />
              </Button>
            ) : null}
            <Button
              type="button"
              variant="destructive"
              size="icon-sm"
              aria-label={`Remove ${model.display_name}`}
              onClick={() => removeModel(index)}
            >
              <Trash2 />
            </Button>
          </div>
        ))}
        {modelFields.length === 0 && (
          <p className="px-2 py-1.5 text-sm text-muted-foreground">
            At least one model is required.
          </p>
        )}
      </div>
    </FormSection>
  )
}
