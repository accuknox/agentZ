"use client"

import { useFormContext, Controller, useFormState } from "react-hook-form"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { type InferenceProviderWriteDiscriminatorWritable } from "@/lib/gateway/client"
import {
  zInferenceModelCapabilities,
  zInferenceModelEndpoint,
  zInferenceModelModality,
} from "@/lib/gateway/client/zod.gen"

const capabilities = zInferenceModelCapabilities.keyof().options
/**
 * ModelMetadataDialog edits one model's display name, limits, capabilities,
 * modalities, and endpoints.
 */
export function ModelMetadataDialog({
  editingModel,
  onCloseAction,
}: {
  editingModel?: number
  onCloseAction: () => void
}) {
  const form = useFormContext<InferenceProviderWriteDiscriminatorWritable>()
  const formState = useFormState({
    control: form.control,
    name: editingModel === undefined ? undefined : `models.${editingModel}`,
    disabled: editingModel === undefined,
  })
  const { getFieldState } = form
  return (
    <Dialog
      open={editingModel !== undefined}
      onOpenChange={(value) => {
        if (!value) onCloseAction()
      }}
    >
      <DialogContent className="sm:max-w-3xl">
        <DialogHeader>
          <DialogTitle>Model metadata</DialogTitle>
        </DialogHeader>
        {editingModel !== undefined && (
          <div className="space-y-4">
            <Field>
              <FieldLabel required>Display name</FieldLabel>
              <Input
                autoComplete="off"
                spellCheck={false}
                aria-required
                aria-invalid={
                  getFieldState(`models.${editingModel}.display_name`, formState).invalid
                }
                {...form.register(`models.${editingModel}.display_name`)}
              />
              <FieldError
                errors={[getFieldState(`models.${editingModel}.display_name`, formState).error]}
              />
            </Field>
            <div className="grid grid-cols-3 gap-3">
              <Field>
                <FieldLabel required>Context</FieldLabel>
                <Input
                  type="number"
                  min={1}
                  aria-invalid={
                    getFieldState(`models.${editingModel}.limits.context`, formState).invalid
                  }
                  {...form.register(`models.${editingModel}.limits.context`, {
                    valueAsNumber: true,
                  })}
                  aria-required="true"
                />
                <FieldError
                  errors={[getFieldState(`models.${editingModel}.limits.context`, formState).error]}
                />
              </Field>
              {(["input", "output"] as const).map((limit) => (
                <Field key={limit}>
                  <FieldLabel>Max {limit}</FieldLabel>
                  <Controller
                    control={form.control}
                    name={`models.${editingModel}.limits.${limit}`}
                    render={({ field, fieldState }) => (
                      <Input
                        type="number"
                        min={1}
                        aria-invalid={fieldState.invalid}
                        value={field.value ?? ""}
                        onBlur={field.onBlur}
                        onChange={(event) =>
                          field.onChange(
                            event.target.value === "" ? undefined : event.target.valueAsNumber
                          )
                        }
                      />
                    )}
                  />
                  <FieldError
                    errors={[
                      getFieldState(`models.${editingModel}.limits.${limit}`, formState).error,
                    ]}
                  />
                </Field>
              ))}
            </div>
            <Field>
              <FieldLabel>Capabilities</FieldLabel>
              <div className="grid grid-cols-2 gap-2 sm:grid-cols-4">
                {capabilities.map((capability) => (
                  <Controller
                    key={capability}
                    control={form.control}
                    name={`models.${editingModel}.capabilities.${capability}`}
                    render={({ field, fieldState }) => (
                      <label className="flex cursor-pointer items-center gap-2 rounded-md border p-2 text-sm capitalize transition-colors hover:bg-muted/50 has-data-checked:border-primary/40 has-data-checked:bg-primary/5">
                        <Checkbox
                          checked={field.value}
                          aria-invalid={fieldState.invalid}
                          onCheckedChange={(checked) => field.onChange(checked === true)}
                        />
                        {capability.replace("_", " ")}
                      </label>
                    )}
                  />
                ))}
              </div>
              <FieldError
                errors={capabilities.map(
                  (capability) =>
                    getFieldState(`models.${editingModel}.capabilities.${capability}`, formState)
                      .error
                )}
              />
            </Field>
            {(["input", "output"] as const).map((direction) => (
              <Controller
                key={direction}
                control={form.control}
                name={`models.${editingModel}.modalities.${direction}`}
                render={({ field, fieldState }) => (
                  <Field>
                    <FieldLabel className="capitalize">{direction} data types</FieldLabel>
                    <div className="grid grid-cols-3 gap-2">
                      {zInferenceModelModality.options.map((modality) => (
                        <label
                          key={modality}
                          className="flex cursor-pointer items-center gap-2 rounded-md border p-2 text-sm capitalize transition-colors hover:bg-muted/50 has-data-checked:border-primary/40 has-data-checked:bg-primary/5"
                        >
                          <Checkbox
                            checked={field.value.includes(modality)}
                            aria-invalid={fieldState.invalid}
                            onCheckedChange={(checked) =>
                              field.onChange(
                                checked === true
                                  ? [...field.value, modality]
                                  : field.value.filter((value) => value !== modality)
                              )
                            }
                          />
                          {modality}
                        </label>
                      ))}
                    </div>
                    <FieldError
                      errors={[
                        getFieldState(`models.${editingModel}.modalities.${direction}`, formState)
                          .error,
                      ]}
                    />
                  </Field>
                )}
              />
            ))}
            <Controller
              control={form.control}
              name={`models.${editingModel}.endpoints`}
              render={({ field, fieldState }) => (
                <Field>
                  <FieldLabel>Endpoints</FieldLabel>
                  <FieldDescription>
                    Leave empty for chat models. Endpoints are advertised to clients, not enforced.
                  </FieldDescription>
                  <div className="grid grid-cols-2 gap-2 sm:grid-cols-3">
                    {zInferenceModelEndpoint.options.map((endpoint) => (
                      <label
                        key={endpoint}
                        className="flex cursor-pointer items-center gap-2 rounded-md border p-2 font-mono text-xs transition-colors hover:bg-muted/50 has-data-checked:border-primary/40 has-data-checked:bg-primary/5"
                      >
                        <Checkbox
                          checked={field.value?.includes(endpoint) ?? false}
                          aria-invalid={fieldState.invalid}
                          onCheckedChange={(checked) => {
                            const endpoints = (field.value ?? []).filter(
                              (value) => value !== endpoint
                            )
                            if (checked === true) endpoints.push(endpoint)
                            field.onChange(endpoints.length ? endpoints : undefined)
                          }}
                        />
                        {endpoint}
                      </label>
                    ))}
                  </div>
                  <FieldError errors={[fieldState.error]} />
                </Field>
              )}
            />
          </div>
        )}
        <DialogFooter>
          <Button
            onClick={async () => {
              if (editingModel !== undefined && (await form.trigger(`models.${editingModel}`))) {
                onCloseAction()
              }
            }}
          >
            Done
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
