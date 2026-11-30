"use client"

import * as React from "react"
import { zodResolver } from "@hookform/resolvers/zod"
import { Controller, useForm, type Control, type UseFormSetError } from "react-hook-form"
import { ListFilter, MinusCircle } from "lucide-react"
import type {
  FieldError as GatewayFieldError,
  JsonValue,
  WorkflowArbitraryJson,
  WorkflowInputSchema,
} from "@/lib/gateway/client"
import { Checkbox } from "@/components/ui/checkbox"
import { Field, FieldError, FieldGroup, FieldLabel, RequiredIndicator } from "@/components/ui/field"
import { InputGroup, InputGroupInput } from "@/components/ui/input-group"
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { Skeleton } from "@/components/ui/skeleton"
import { Textarea } from "@/components/ui/textarea"
import {
  buildWorkflowInputFormSchema,
  workflowInputDefaultValues,
  type WorkflowInputContract,
  type WorkflowInputFormValues,
} from "@/data/workflow-schedule.schema"

type WorkflowInputsControl = Control<WorkflowInputFormValues, unknown, WorkflowInputFormValues>

export function useWorkflowInputsForm(contract: WorkflowInputContract) {
  const resolver = React.useMemo(
    () => zodResolver(buildWorkflowInputFormSchema(contract)),
    [contract]
  )
  return useForm<WorkflowInputFormValues>({
    resolver,
    mode: "onBlur",
    defaultValues: { inputs: {}, arbitrary_json: "" },
  })
}

export function workflowInputFormDefaults(
  contract: WorkflowInputContract
): WorkflowInputFormValues {
  return {
    inputs: contract.arbitrary_json ? {} : workflowInputDefaultValues(contract.inputs),
    arbitrary_json:
      contract.arbitrary_json && "default_payload" in contract.arbitrary_json
        ? jsonText(contract.arbitrary_json.default_payload)
        : "",
  }
}

export function jsonText(value: JsonValue | undefined) {
  return value === undefined ? "" : JSON.stringify(value, null, 2)
}

/** Shows gateway input errors on their fields and returns the errors that belong elsewhere. */
export function setWorkflowInputErrors(
  setError: UseFormSetError<WorkflowInputFormValues>,
  contract: WorkflowInputContract,
  errors: GatewayFieldError[]
) {
  const rest: GatewayFieldError[] = []
  for (const error of errors) {
    const isInput = error.field === "inputs" || error.field.startsWith("inputs.")
    const name = error.field.slice("inputs.".length)
    if (contract.arbitrary_json && isInput) {
      setError("arbitrary_json", { type: "server", message: error.message })
    } else if (isInput && Object.hasOwn(contract.inputs, name)) {
      setError(`inputs.${name}`, { type: "server", message: error.message })
    } else {
      rest.push(error)
    }
  }
  return rest
}

export function WorkflowInputsFields({
  control,
  contract,
  pending,
}: {
  control: WorkflowInputsControl
  contract: WorkflowInputContract
  pending: boolean
}) {
  if (pending) {
    return (
      <Field>
        <FieldLabel>Inputs</FieldLabel>
        <FieldGroup>
          <Skeleton className="h-18 w-full rounded-lg" />
          <Skeleton className="h-18 w-full rounded-lg" />
          <Skeleton className="h-18 w-full rounded-lg" />
        </FieldGroup>
      </Field>
    )
  }

  if (contract.arbitrary_json) {
    return <WorkflowArbitraryJSONField control={control} input={contract.arbitrary_json} />
  }

  const entries = Object.entries(contract.inputs)

  if (entries.length === 0) {
    return (
      <Field>
        <FieldLabel>Inputs</FieldLabel>
        <div className="text-sm text-muted-foreground">No runtime inputs</div>
      </Field>
    )
  }

  return (
    <Field>
      <FieldLabel>Inputs</FieldLabel>
      <FieldGroup>
        {entries.map(([name, input]) => (
          <WorkflowInputField key={name} name={name} input={input} control={control} />
        ))}
      </FieldGroup>
    </Field>
  )
}

function WorkflowArbitraryJSONField({
  control,
  input,
}: {
  control: WorkflowInputsControl
  input: WorkflowArbitraryJson
}) {
  return (
    <Controller
      name="arbitrary_json"
      control={control}
      render={({ field, fieldState }) => (
        <Field data-invalid={fieldState.invalid}>
          <FieldLabel htmlFor="input-arbitrary-json">Arbitrary JSON</FieldLabel>
          <Textarea
            id="input-arbitrary-json"
            name={field.name}
            ref={field.ref}
            value={field.value}
            onBlur={field.onBlur}
            onChange={field.onChange}
            placeholder={input.description ?? "Enter JSON"}
            className="min-h-48 resize-y font-mono"
            spellCheck={false}
            aria-invalid={fieldState.invalid}
            aria-describedby="input-arbitrary-json-error"
          />
          {fieldState.invalid ? (
            <FieldError errors={[fieldState.error]} id="input-arbitrary-json-error" />
          ) : null}
        </Field>
      )}
    />
  )
}

function WorkflowInputField({
  name,
  input,
  control,
}: {
  name: string
  input: WorkflowInputSchema
  control: WorkflowInputsControl
}) {
  const enumValues = input.enum

  if (enumValues && enumValues.length > 0) {
    const unsetValue = input.required ? "" : "__empty__"

    return (
      <Controller
        name={`inputs.${name}` as const}
        control={control}
        render={({ field, fieldState }) => (
          <Field data-invalid={fieldState.invalid}>
            <input
              type="hidden"
              name={field.name}
              value={field.value === undefined ? "" : JSON.stringify(field.value)}
              ref={field.ref}
            />
            <div className="flex flex-col gap-2">
              <WorkflowInputLabel name={name} input={input} />
              <Select
                value={field.value === undefined ? unsetValue : JSON.stringify(field.value)}
                onValueChange={(value) => {
                  field.onChange(
                    value === "__empty__"
                      ? undefined
                      : enumValues.find((enumValue) => JSON.stringify(enumValue) === value)
                  )
                }}
              >
                <SelectTrigger
                  id={`input-${name}`}
                  className="w-full"
                  aria-invalid={fieldState.invalid}
                  aria-required={input.required}
                >
                  <SelectValue placeholder={input.required ? "Select a value" : "Optional"} />
                </SelectTrigger>
                <SelectContent>
                  <SelectGroup>
                    {!input.required ? (
                      <SelectItem value="__empty__">
                        <MinusCircle /> Unset
                      </SelectItem>
                    ) : null}
                    {enumValues.map((value) => {
                      const serialized = JSON.stringify(value)
                      return (
                        <SelectItem key={serialized} value={serialized}>
                          <ListFilter />
                          {value.toString()}
                        </SelectItem>
                      )
                    })}
                  </SelectGroup>
                </SelectContent>
              </Select>
            </div>
            {fieldState.invalid ? <FieldError errors={[fieldState.error]} /> : null}
          </Field>
        )}
      />
    )
  }

  if (input.type === "boolean") {
    return (
      <Controller
        name={`inputs.${name}` as const}
        control={control}
        render={({ field, fieldState }) => (
          <Field data-invalid={fieldState.invalid}>
            <input
              type="hidden"
              name={field.name}
              value={field.value === undefined ? "" : JSON.stringify(field.value)}
              ref={field.ref}
            />
            <div className="flex flex-col gap-2">
              <WorkflowInputLabel name={name} input={input} />
              <InputGroup className="h-9">
                <div className="flex items-center gap-3 px-2.5">
                  <Checkbox
                    id={`input-${name}`}
                    checked={Boolean(field.value)}
                    onCheckedChange={(checked) => field.onChange(Boolean(checked))}
                    aria-invalid={fieldState.invalid}
                    aria-required={input.required}
                  />
                  <span className="text-sm text-muted-foreground">
                    {input.required ? "Required" : "Optional"}
                  </span>
                </div>
              </InputGroup>
            </div>
            {fieldState.invalid ? <FieldError errors={[fieldState.error]} /> : null}
          </Field>
        )}
      />
    )
  }

  const inputType = resolveInputType(input)
  const step = input.type === "integer" ? 1 : "any"

  return (
    <Controller
      name={`inputs.${name}` as const}
      control={control}
      render={({ field, fieldState }) => (
        <Field data-invalid={fieldState.invalid}>
          <div className="flex flex-col gap-2">
            <WorkflowInputLabel name={name} input={input} />
            <InputGroup>
              <InputGroupInput
                id={`input-${name}`}
                name={field.name}
                ref={field.ref}
                type={inputType}
                step={inputType === "number" ? step : undefined}
                min={input.minimum ?? input.exclusiveMinimum}
                max={input.maximum ?? input.exclusiveMaximum}
                value={field.value === undefined ? "" : field.value.toString()}
                onBlur={field.onBlur}
                onChange={(event) => {
                  if (input.type === "integer" || input.type === "number") {
                    const nextValue = event.target.value
                    field.onChange(nextValue === "" ? undefined : Number(nextValue))
                    return
                  }

                  field.onChange(event.target.value)
                }}
                className="font-mono"
                aria-invalid={fieldState.invalid}
                aria-required={input.required}
              />
            </InputGroup>
          </div>
          {fieldState.invalid ? <FieldError errors={[fieldState.error]} /> : null}
        </Field>
      )}
    />
  )
}

function WorkflowInputLabel({ name, input }: { name: string; input: WorkflowInputSchema }) {
  return (
    <div className="flex flex-col gap-0.5">
      <label
        htmlFor={`input-${name}`}
        className="flex items-center gap-1 font-mono text-sm text-foreground"
      >
        <span>{name}</span>
        {input.required ? <RequiredIndicator className="text-xs" /> : null}
      </label>
      {input.description ? (
        <div className="text-sm text-muted-foreground">{input.description}</div>
      ) : null}
    </div>
  )
}

function resolveInputType(input: WorkflowInputSchema) {
  if (input.type === "integer" || input.type === "number") {
    return "number"
  }

  if (input.format === "date") {
    return "date"
  }

  if (input.format === "date-time") {
    return "datetime-local"
  }

  if (input.format === "email") {
    return "email"
  }

  if (input.format === "uri") {
    return "url"
  }

  return "text"
}
