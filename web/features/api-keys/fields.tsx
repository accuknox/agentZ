"use client"

import { Controller, type Control, useWatch } from "react-hook-form"
import { CircleAlert, Clock3, KeyRound, type LucideIcon } from "lucide-react"
import { CopyButton } from "@/components/interior/copy-button"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Field, FieldLabel, FieldDescription, FieldError } from "@/components/ui/field"
import {
  MultiSelectDropdown,
  type MultiSelectDropdownOption,
} from "@/components/ui/multi-select-dropdown"
import { Input } from "@/components/ui/input"
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { parseTarget, targetKey, type CreateAPIKeyFormValues } from "@/lib/validation/api-key"
import { apiKeyKinds } from "./api-key-table"

type Expiry = CreateAPIKeyFormValues["expiresInDays"]

const apiKeyExpiryOptions = [
  { label: "No expiry", value: "none" },
  { label: "7 days", value: "7" },
  { label: "30 days", value: "30" },
  { label: "90 days", value: "90" },
  { label: "365 days", value: "365" },
] satisfies Array<{ label: string; value: Expiry }>

export function ExpiryField({
  value,
  onChange,
}: {
  value: Expiry
  onChange: (value: Expiry) => void
}) {
  return (
    <Field>
      <FieldLabel htmlFor="api-key-expiry">Expiry</FieldLabel>
      <Select value={value} onValueChange={onChange}>
        <SelectTrigger id="api-key-expiry" className="w-full">
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          <SelectGroup>
            {apiKeyExpiryOptions.map((option) => (
              <SelectItem key={option.value} value={option.value}>
                <Clock3 />
                {option.label}
              </SelectItem>
            ))}
          </SelectGroup>
        </SelectContent>
      </Select>
    </Field>
  )
}

export function CopyField({
  id,
  label,
  value,
  icon: Icon,
}: {
  id: string
  label: string
  value: string
  icon?: LucideIcon
}) {
  return (
    <Field>
      <FieldLabel htmlFor={id}>
        {Icon ? <Icon aria-hidden className="size-4 text-muted-foreground" /> : null}
        {label}
      </FieldLabel>
      <div className="flex items-center gap-2">
        <Input id={id} readOnly value={value} className="font-mono text-xs" />
        <CopyButton content={value} label={`Copy ${label.toLowerCase()}`} />
      </div>
    </Field>
  )
}

export function NewSecret({ secret }: { secret: string }) {
  return (
    <>
      <Alert variant="warning">
        <CircleAlert aria-hidden />
        <AlertTitle>Shown once</AlertTitle>
        <AlertDescription>
          You can revoke this key later, but you can&apos;t see it again.
        </AlertDescription>
      </Alert>
      <CopyField id="api-key-secret" label="API key" value={secret} icon={KeyRound} />
    </>
  )
}

export function CreateKeyFields({
  control,
  placeholder,
  description,
  options,
}: {
  control: Control<CreateAPIKeyFormValues>
  placeholder: string
  description?: string
  options?: MultiSelectDropdownOption[]
}) {
  const [type, agentNames, workflows] = useWatch({
    control,
    name: ["type", "agentNames", "workflows"],
  })
  const webhook = type === "webhook"
  const { target, targets } = apiKeyKinds[webhook ? "webhook" : "opencode"]
  return (
    <>
      <Controller
        name="name"
        control={control}
        render={({ field, fieldState }) => (
          <Field data-invalid={fieldState.invalid}>
            <FieldLabel htmlFor="api-key-name" required>
              Name
            </FieldLabel>
            <Input
              id="api-key-name"
              {...field}
              aria-invalid={fieldState.invalid}
              autoComplete="off"
              maxLength={32}
              placeholder={placeholder}
            />
            {description ? <FieldDescription>{description}</FieldDescription> : null}
            <FieldError errors={[fieldState.error]} />
          </Field>
        )}
      />
      {options ? (
        <Controller
          name={webhook ? "workflows" : "agentNames"}
          control={control}
          render={({ field, fieldState }) => (
            <Field data-invalid={fieldState.invalid}>
              <FieldLabel htmlFor="api-key-targets" required>
                {targets}
              </FieldLabel>
              <MultiSelectDropdown
                id="api-key-targets"
                invalid={fieldState.invalid}
                onBlurAction={field.onBlur}
                onValueChangeAction={(values) =>
                  field.onChange(webhook ? values.map(parseTarget) : values)
                }
                options={options}
                placeholder={`Select ${target}s`}
                searchPlaceholder={`Search ${target}s…`}
                value={webhook ? workflows.map(targetKey) : agentNames}
              />
              <FieldError errors={[fieldState.error]} />
            </Field>
          )}
        />
      ) : null}
      <Controller
        name="expiresInDays"
        control={control}
        render={({ field }) => <ExpiryField value={field.value} onChange={field.onChange} />}
      />
    </>
  )
}
