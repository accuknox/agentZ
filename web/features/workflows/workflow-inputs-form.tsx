"use client"

import * as React from "react"
import { zodResolver } from "@hookform/resolvers/zod"
import {
  Controller,
  useForm,
  type Control,
  type ControllerRenderProps,
  type UseFormSetError,
} from "react-hook-form"
import { ListFilter, MinusCircle } from "lucide-react"
import type {
  FieldError as GatewayFieldError,
  JsonValue,
  WorkflowArbitraryJson,
  WorkflowInputSchema,
  WorkflowInputStringFormat,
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
} from "@/lib/validation/workflow-schedule"

const formatInputTypes: Partial<Record<WorkflowInputStringFormat, string>> = {
  date: "date",
  "date-time": "datetime-local",
  email: "email",
  uri: "url",
}

const unset = "__empty__"

type WorkflowInputsControl = Control<WorkflowInputFormValues, unknown, WorkflowInputFormValues>

export function useWorkflowInputsForm(contract: WorkflowInputContract) {
  const resolver = React.useMemo(
    () => zodResolver(buildWorkflowInputFormSchema(contract)),
    [contract]
  )
  return useForm<WorkflowInputFormValues>({
    resolver,
    mode: "onBlur",
    defaultValues: workflowInputFormDefaults(contract),
  })
}

export function workflowInputFormDefaults(
  contract: WorkflowInputContract
): WorkflowInputFormValues {
  return {
    inputs: contract.arbitrary_json ? {} : workflowInputDefaultValues(contract.inputs),
    arbitrary_json: jsonText(contract.arbitrary_json?.default_payload),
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
    if (isInput && contract.arbitrary_json) {
      setError("arbitrary_json", { type: "server", message: error.message })
      continue
    }
    if (isInput && Object.hasOwn(contract.inputs, name)) {
      setError(`inputs.${name}`, { type: "server", message: error.message })
      continue
    }
    rest.push(error)
  }
  return rest
}

/** Shows a placeholder while contract is still loading. */
export function WorkflowInputsFields({
  control,
  contract,
}: {
  control: WorkflowInputsControl
  contract: WorkflowInputContract | undefined
}) {
  if (!contract) {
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
  const id = `input-${name}`
  return (
    <Controller
      name={`inputs.${name}`}
      control={control}
      render={({ field, fieldState }) => (
        <Field data-invalid={fieldState.invalid}>
          <div className="flex flex-col gap-2">
            <div className="flex flex-col gap-0.5">
              <label
                htmlFor={id}
                className="flex items-center gap-1 font-mono text-sm text-foreground"
              >
                <span>{name}</span>
                {input.required ? <RequiredIndicator className="text-xs" /> : null}
              </label>
              {input.description ? (
                <div className="text-sm text-muted-foreground">{input.description}</div>
              ) : null}
            </div>
            {inputControl(id, input, field, fieldState.invalid)}
          </div>
          {fieldState.invalid ? <FieldError errors={[fieldState.error]} /> : null}
        </Field>
      )}
    />
  )
}

function inputControl(
  id: string,
  input: WorkflowInputSchema,
  field: ControllerRenderProps<WorkflowInputFormValues, `inputs.${string}`>,
  invalid: boolean
) {
  if (input.enum?.length) {
    const options = input.enum
    const empty = input.required ? "" : unset
    return (
      <Select
        value={field.value === undefined ? empty : JSON.stringify(field.value)}
        onValueChange={(value) =>
          field.onChange(options.find((option) => JSON.stringify(option) === value))
        }
      >
        <SelectTrigger
          ref={field.ref}
          id={id}
          className="w-full"
          aria-invalid={invalid}
          aria-required={input.required}
        >
          <SelectValue placeholder={input.required ? "Select a value" : "Optional"} />
        </SelectTrigger>
        <SelectContent>
          <SelectGroup>
            {input.required ? null : (
              <SelectItem value={unset}>
                <MinusCircle /> Unset
              </SelectItem>
            )}
            {options.map((option) => (
              <SelectItem key={JSON.stringify(option)} value={JSON.stringify(option)}>
                <ListFilter />
                {String(option)}
              </SelectItem>
            ))}
          </SelectGroup>
        </SelectContent>
      </Select>
    )
  }

  if (input.type === "boolean") {
    return (
      <InputGroup className="h-9">
        <div className="flex items-center gap-3 px-2.5">
          <Checkbox
            ref={field.ref}
            id={id}
            checked={field.value === true}
            onCheckedChange={(checked) => field.onChange(checked === true)}
            aria-invalid={invalid}
            aria-required={input.required}
          />
          <span className="text-sm text-muted-foreground">
            {input.required ? "Required" : "Optional"}
          </span>
        </div>
      </InputGroup>
    )
  }

  const numeric = input.type === "integer" || input.type === "number"
  return (
    <InputGroup>
      <InputGroupInput
        id={id}
        name={field.name}
        ref={field.ref}
        type={numeric ? "number" : ((input.format && formatInputTypes[input.format]) ?? "text")}
        step={numeric ? (input.type === "integer" ? 1 : "any") : undefined}
        min={input.minimum ?? input.exclusiveMinimum}
        max={input.maximum ?? input.exclusiveMaximum}
        value={field.value === undefined ? "" : String(field.value)}
        onBlur={field.onBlur}
        onChange={({ target: { value } }) => {
          if (!numeric) return field.onChange(value)
          field.onChange(value === "" ? undefined : Number(value))
        }}
        className="font-mono"
        aria-invalid={invalid}
        aria-required={input.required}
      />
    </InputGroup>
  )
}
