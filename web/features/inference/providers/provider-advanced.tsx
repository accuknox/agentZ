"use client"

import { Plus, Trash2 } from "lucide-react"
import * as React from "react"
import {
  useFormContext,
  Controller,
  useFieldArray,
  useFormState,
  useWatch,
  type FieldPath,
  useController,
} from "react-hook-form"
import * as z from "zod"
import {
  Accordion,
  AccordionContent,
  AccordionItem,
  AccordionTrigger,
} from "@/components/ui/accordion"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Switch } from "@/components/ui/switch"
import { type InferenceProviderWriteDiscriminatorWritable } from "@/lib/gateway/client"
import { zInferenceProviderFormat, zInferenceProviderFormats } from "@/lib/gateway/client/zod.gen"

const providerFormats = zInferenceProviderFormat.shape.type.options
const maxProviderFormats = z.toJSONSchema(zInferenceProviderFormats).maxItems ?? Infinity
export function TextField({
  name,
  label,
  required,
  secret,
  optional,
  ...input
}: {
  name: FieldPath<InferenceProviderWriteDiscriminatorWritable>
  label: string
  required?: boolean
  secret?: boolean
  optional?: boolean
} & Omit<React.ComponentProps<typeof Input>, "name" | "form">) {
  const form = useFormContext<InferenceProviderWriteDiscriminatorWritable>()
  const { invalid, error } = form.getFieldState(name, useFormState({ control: form.control, name }))
  const id = React.useId()
  return (
    <Field>
      <FieldLabel htmlFor={id} required={required}>
        {label}
      </FieldLabel>
      <Input
        id={id}
        type={secret ? "password" : undefined}
        autoComplete={secret ? "new-password" : "off"}
        spellCheck={false}
        aria-invalid={invalid}
        aria-required={required || undefined}
        {...input}
        {...form.register(name, optional ? { setValueAs: (value) => value || undefined } : {})}
      />
      <FieldError errors={[error]} />
    </Field>
  )
}

type EndpointField =
  "openai" | "anthropic" | "gemini" | "openai_compatible" | "anthropic_compatible"

export function ProviderAdvanced({ field, byoc }: { field: EndpointField; byoc: boolean }) {
  const compatibleField =
    field === "openai_compatible" || field === "anthropic_compatible" ? field : undefined
  const form = useFormContext<InferenceProviderWriteDiscriminatorWritable>()
  const formState = useFormState({ control: form.control })
  const { getFieldState } = form
  const baseURL = useWatch({ control: form.control, name: `${field}.base_url` })
  const http = baseURL?.toLowerCase().startsWith("http:")
  return (
    <Accordion type="single" collapsible className="rounded-lg border">
      {http && (
        <p role="status" className="px-4 pt-3 text-sm text-muted-foreground">
          HTTP sends prompts, responses and any provider credentials without encryption.
        </p>
      )}
      <AccordionItem value="advanced" className="border-none">
        <AccordionTrigger className="px-4 py-3 hover:no-underline focus-visible:border-transparent focus-visible:bg-muted/60 focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-1 focus-visible:ring-offset-background data-[state=open]:rounded-b-none">
          Advanced
        </AccordionTrigger>
        <AccordionContent className="px-4 pt-1 pb-4 [&>div]:h-auto">
          <FieldGroup>
            {compatibleField && (
              <Controller
                control={form.control}
                name={`${compatibleField}.formats`}
                render={({ field, fieldState }) => {
                  const formats = field.value ?? []
                  return (
                    <Field>
                      <FieldLabel>Formats</FieldLabel>
                      <FieldDescription>
                        API formats the endpoint serves. A path replaces the default upstream path
                        for its format.
                      </FieldDescription>
                      <div className="space-y-2">
                        {providerFormats.map((type) => {
                          const index = formats.findIndex((format) => format.type === type)
                          const selected = formats[index]
                          const path = `${compatibleField}.formats.${index}.path` as const
                          return (
                            <div
                              key={type}
                              className="grid grid-cols-[11rem_minmax(0,1fr)] items-center gap-2"
                            >
                              <label className="flex h-8 cursor-pointer items-center gap-2 text-sm">
                                <Checkbox
                                  checked={selected !== undefined}
                                  disabled={!selected && formats.length >= maxProviderFormats}
                                  onCheckedChange={(checked) => {
                                    const next = formats.filter((format) => format.type !== type)
                                    if (checked === true) next.push({ type })
                                    field.onChange(next.length ? next : undefined)
                                  }}
                                />
                                {type}
                              </label>
                              {selected && (
                                <>
                                  <Input
                                    aria-label={`${type} path`}
                                    placeholder="Default path"
                                    spellCheck={false}
                                    value={selected.path ?? ""}
                                    aria-invalid={getFieldState(path, formState).invalid}
                                    onChange={(event) =>
                                      field.onChange(
                                        formats.map((format) =>
                                          format.type === type
                                            ? {
                                                type,
                                                path: event.target.value || undefined,
                                              }
                                            : format
                                        )
                                      )
                                    }
                                  />
                                  <FieldError
                                    className="col-span-full"
                                    errors={[getFieldState(path, formState).error]}
                                  />
                                </>
                              )}
                            </div>
                          )
                        })}
                      </div>
                      <FieldError errors={[fieldState.error]} />
                    </Field>
                  )
                }}
              />
            )}
            {compatibleField ? (
              <CompatibleOptions field={compatibleField} />
            ) : (
              <TextField name={`${field}.base_url`} label="Base URL override" type="url" optional />
            )}
            {byoc && (
              <EndpointSwitch
                name={`${field}.allow_private_endpoint`}
                label="Allow private endpoints"
                description="Allow the provider URL to resolve to a private IP address."
              />
            )}
            {!http && (
              <EndpointSwitch
                name={`${field}.skip_tls_verify`}
                label="Skip TLS verification"
                description="Disable certificate verification for this provider."
              />
            )}
          </FieldGroup>
        </AccordionContent>
      </AccordionItem>
    </Accordion>
  )
}

function EndpointSwitch({
  name,
  label,
  description,
}: {
  name: `${EndpointField}.allow_private_endpoint` | `${EndpointField}.skip_tls_verify`
  label: string
  description: string
}) {
  const { control } = useFormContext<InferenceProviderWriteDiscriminatorWritable>()
  const { field, fieldState } = useController({ control, name, defaultValue: false })
  return (
    <Field orientation="horizontal">
      <div>
        <FieldLabel htmlFor={name}>{label}</FieldLabel>
        <FieldDescription>{description}</FieldDescription>
        <FieldError errors={[fieldState.error]} />
      </div>
      <Switch
        id={name}
        checked={field.value ?? false}
        aria-invalid={fieldState.invalid}
        onCheckedChange={field.onChange}
      />
    </Field>
  )
}

function CompatibleOptions({
  field: compatibleField,
}: {
  field: "openai_compatible" | "anthropic_compatible"
}) {
  const form = useFormContext<InferenceProviderWriteDiscriminatorWritable>()
  const formState = useFormState({ control: form.control })
  const { getFieldState } = form
  const headers = useFieldArray({
    control: form.control,
    name: `${compatibleField}.headers`,
    keyName: "key",
  })
  const customAuthMode = useWatch({
    control: form.control,
    name: `${compatibleField}.auth_mode`,
  })
  return (
    <>
      <TextField
        name={`${compatibleField}.path`}
        label="Path"
        placeholder="/v1/chat/completions"
        optional
      />
      <TextField
        name={`${compatibleField}.path_prefix`}
        label="Path prefix"
        placeholder="/v1"
        optional
      />
      {customAuthMode === "APIKey" && (
        <>
          <TextField
            name={`${compatibleField}.auth_header`}
            label="Authentication header"
            required
            defaultValue="authorization"
            placeholder="authorization"
          />
          <TextField
            name={`${compatibleField}.auth_prefix`}
            label="Authentication prefix"
            placeholder="Bearer "
          />
        </>
      )}
      <Field>
        <FieldLabel>Static headers</FieldLabel>
        <FieldDescription>Do not enter secrets in these headers.</FieldDescription>
        <div className="space-y-2">
          {headers.fields.map((header, index) => (
            <div
              key={header.key}
              className="grid grid-cols-[minmax(0,1fr)_minmax(0,1fr)_auto] gap-2"
            >
              <Input
                aria-label={`Header ${index + 1} name`}
                placeholder="x-tenant"
                spellCheck={false}
                aria-invalid={
                  getFieldState(`${compatibleField}.headers.${index}.name`, formState).invalid
                }
                {...form.register(`${compatibleField}.headers.${index}.name`)}
              />
              <Input
                aria-label={`Header ${index + 1} value`}
                placeholder="public-value"
                aria-invalid={
                  getFieldState(`${compatibleField}.headers.${index}.value`, formState).invalid
                }
                {...form.register(`${compatibleField}.headers.${index}.value`)}
              />
              <Button
                type="button"
                variant="destructive"
                size="icon-sm"
                aria-label={`Remove header ${index + 1}`}
                onClick={() => headers.remove(index)}
              >
                <Trash2 />
              </Button>
              <FieldError
                className="col-span-full"
                errors={[
                  getFieldState(`${compatibleField}.headers.${index}.name`, formState).error,
                  getFieldState(`${compatibleField}.headers.${index}.value`, formState).error,
                ]}
              />
            </div>
          ))}
          <Button
            type="button"
            variant="outline"
            size="sm"
            onClick={() => headers.append({ name: "", value: "" })}
          >
            <Plus /> Add header
          </Button>
          <FieldError errors={[getFieldState(`${compatibleField}.headers`, formState).error]} />
        </div>
      </Field>
    </>
  )
}
