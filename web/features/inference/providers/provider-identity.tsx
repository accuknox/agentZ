import { Button } from "@/components/ui/button"
import {
  Command,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
} from "@/components/ui/command"
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { browserCall } from "@/lib/gateway/call"
import {
  type InferenceProvider,
  type InferenceProviderKind,
  type InferenceProviderWriteDiscriminatorWritable,
  listInferenceProviderCatalog,
} from "@/lib/gateway/client"
import { cn } from "@/lib/utils"
import { queryOptions, useQuery } from "@tanstack/react-query"
import { defaultFilter } from "cmdk"
import { Check, ChevronsUpDown, Tag } from "lucide-react"
import * as React from "react"
import { Controller, useFormContext, useFormState } from "react-hook-form"
import { type InferenceProviderActionScope } from "./actions"
import { ConnectionFields } from "./provider-connection"
import { FormSection } from "./provider-form"
import { providerDefaults } from "./provider-schema"
import { ProviderIcon, providerKindLabels } from "./provider-shared"

export function ProviderIdentity({
  kind,
  catalogProvider,
  provider,
  open,
  scope,
  pending,
  onChange,
}: {
  kind: InferenceProviderKind
  catalogProvider: string
  provider?: Pick<InferenceProvider, "display_name">
  open: boolean
  scope: InferenceProviderActionScope
  pending: boolean
  onChange: () => void
}) {
  const form = useFormContext<InferenceProviderWriteDiscriminatorWritable>()
  const { getFieldState } = form
  const [providerPickerOpen, setProviderPickerOpen] = React.useState(false)
  const formState = useFormState({ control: form.control })
  const providerCatalog = useQuery(
    queryOptions({
      queryKey: ["inferenceProviderCatalog", scope],
      enabled: open,
      queryFn: async ({ signal }) => {
        const result = await listInferenceProviderCatalog(browserCall(scope.workspaceId, signal))
        if (result.error) throw new Error(result.error.message)
        return result.data.providers
      },
      retry: false,
      refetchOnWindowFocus: false,
      gcTime: 0,
    })
  )
  const catalog = providerCatalog.isSuccess ? providerCatalog.data : []

  const selectedCatalogEntry = catalog.find(
    (entry) => entry.provider_id === catalogProvider && entry.provider_kind === kind
  )

  return (
    <>
      <FormSection icon={Tag} title="Identity">
        <Field data-invalid={Boolean(formState.errors.display_name)}>
          <FieldLabel htmlFor="provider-display-name" required>
            Display name
          </FieldLabel>
          <Input
            id="provider-display-name"
            placeholder="Production OpenAI"
            autoComplete="off"
            aria-invalid={Boolean(formState.errors.display_name)}
            {...form.register("display_name")}
            aria-describedby="provider-display-name-error"
            aria-required="true"
          />
          <FieldError errors={[formState.errors.display_name]} id="provider-display-name-error" />
        </Field>
        <Field data-invalid={Boolean(formState.errors.catalog_provider)}>
          <FieldLabel htmlFor="provider-catalog-provider" required>
            Provider
          </FieldLabel>
          <Controller
            control={form.control}
            name="catalog_provider"
            render={({ field }) => (
              <Popover open={providerPickerOpen} onOpenChange={setProviderPickerOpen}>
                <PopoverTrigger asChild>
                  <Button
                    id="provider-catalog-provider"
                    type="button"
                    variant="outline"
                    role="combobox"
                    aria-expanded={providerPickerOpen}
                    aria-invalid={Boolean(
                      formState.errors.catalog_provider || formState.errors.kind
                    )}
                    disabled={Boolean(provider) || providerCatalog.isFetching || pending}
                    className="w-full justify-between font-normal"
                  >
                    <span className="flex min-w-0 items-center gap-2">
                      <ProviderIcon
                        provider={catalogProvider}
                        kind={kind}
                        className="size-4 shrink-0"
                      />
                      <span className="truncate">
                        {selectedCatalogEntry?.name ?? provider?.display_name ?? field.value}
                      </span>
                      <span className="shrink-0 text-xs text-muted-foreground">
                        {providerKindLabels[kind]}
                      </span>
                    </span>
                    <ChevronsUpDown className="size-4 shrink-0 text-muted-foreground" />
                  </Button>
                </PopoverTrigger>
                <PopoverContent align="start" className="w-(--radix-popover-trigger-width) p-0">
                  <Command
                    filter={(value, search, keywords) =>
                      defaultFilter(value, search, keywords) > 0 ? 1 : 0
                    }
                  >
                    <CommandInput placeholder="Search providers…" />
                    <CommandList>
                      <CommandEmpty>No provider found.</CommandEmpty>
                      <CommandGroup>
                        {catalog.map((entry) => (
                          <CommandItem
                            key={`${entry.provider_id}:${entry.provider_kind}`}
                            value={`${entry.name} ${entry.provider_id} ${providerKindLabels[entry.provider_kind]}`}
                            onSelect={() => {
                              onChange()
                              form.reset(
                                providerDefaults(
                                  entry,
                                  getFieldState("display_name").isDirty
                                    ? form.getValues("display_name")
                                    : entry.name
                                )
                              )
                              setProviderPickerOpen(false)
                            }}
                          >
                            <ProviderIcon
                              provider={entry.provider_id}
                              kind={entry.provider_kind}
                              className="size-4"
                            />
                            <span className="min-w-0 flex-1 truncate">{entry.name}</span>
                            <span className="text-xs text-muted-foreground">
                              {providerKindLabels[entry.provider_kind]}
                            </span>
                            <Check
                              className={cn(
                                "size-4",
                                entry.provider_id === catalogProvider &&
                                  entry.provider_kind === kind
                                  ? "opacity-100"
                                  : "opacity-0"
                              )}
                            />
                          </CommandItem>
                        ))}
                      </CommandGroup>
                    </CommandList>
                  </Command>
                </PopoverContent>
              </Popover>
            )}
          />
          <FieldError errors={[formState.errors.catalog_provider, formState.errors.kind]} />
          {providerCatalog.isError ? (
            <FieldDescription>
              We could not load the provider catalog. Reopen the form to try again.
            </FieldDescription>
          ) : null}
          {provider ? (
            <FieldDescription>
              After creation, you cannot change the provider or kind.
            </FieldDescription>
          ) : null}
        </Field>
      </FormSection>

      <ConnectionFields kind={kind} baseURLTemplate={selectedCatalogEntry?.base_url_template} />
    </>
  )
}
