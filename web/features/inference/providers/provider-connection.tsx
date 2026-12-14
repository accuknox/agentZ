import { Button } from "@/components/ui/button"
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { Textarea } from "@/components/ui/textarea"
import {
  type InferenceProviderKind,
  type InferenceProviderWriteDiscriminatorWritable,
} from "@/lib/gateway/client"
import {
  Cable,
  Cloud,
  KeyRound,
  ShieldCheck,
  ShieldOff,
  Upload,
  type LucideIcon,
} from "lucide-react"
import * as React from "react"
import {
  Controller,
  useController,
  useFormContext,
  useFormState,
  useWatch,
  type Control,
  type FieldPath,
  type FieldPathByValue,
} from "react-hook-form"
import { ProviderAdvanced, TextField } from "./provider-advanced"
import { FormSection } from "./provider-form"

const baseURLFields: Partial<
  Record<InferenceProviderKind, FieldPath<InferenceProviderWriteDiscriminatorWritable>>
> = { OpenAI: "openai.base_url", Anthropic: "anthropic.base_url", Gemini: "gemini.base_url" }
const touched = { shouldDirty: true, shouldValidate: true }

function connectionFields(kind: InferenceProviderKind) {
  const override = baseURLFields[kind]
  const compatibleField =
    kind === "AnthropicCompatible" ? "anthropic_compatible" : "openai_compatible"
  const isCompatibleKind = kind === "OpenAICompatible" || kind === "AnthropicCompatible"
  return { override, compatibleField, isCompatibleKind } as const
}

export function ConnectionFields({
  kind,
  baseURLTemplate,
}: {
  kind: InferenceProviderKind
  baseURLTemplate?: string
}) {
  const form = useFormContext<InferenceProviderWriteDiscriminatorWritable>()
  const { getFieldState } = form
  const { override, compatibleField, isCompatibleKind } = connectionFields(kind)
  const azureResourceType = useWatch({ control: form.control, name: "azure.resource_type" })
  const formState = useFormState({ control: form.control })
  const resetCredentials = () => form.setValue("credentials", {}, touched)
  return (
    <FormSection icon={Cable} title="Connection">
      {kind === "VertexAI" && (
        <>
          <TextField name="vertex_ai.project" label="Project" required />
          <TextField name="vertex_ai.region" label="Region" required placeholder="us-central1" />
        </>
      )}
      {kind === "Bedrock" && (
        <>
          <TextField name="bedrock.region" label="Region" required placeholder="us-east-1" />
          <ChoiceField
            name="bedrock.auth_mode"
            label="Authentication"
            defaultValue="AccessKey"
            options={[
              ["AccessKey", KeyRound, "AWS access keys"],
              ["BearerToken", KeyRound, "Bedrock API key"],
            ]}
            onChange={resetCredentials}
          />
        </>
      )}
      {kind === "Azure" && (
        <>
          <ChoiceField
            name="azure.resource_type"
            label="Resource type"
            defaultValue="OpenAI"
            options={[
              ["OpenAI", Cloud, "Azure OpenAI"],
              ["Foundry", Cloud, "Azure AI Foundry"],
            ]}
            onChange={(value) => {
              if (value === "OpenAI") {
                form.setValue("azure.project", undefined, touched)
              }
            }}
          />
          <TextField name="azure.resource_name" label="Resource name" required />
          {azureResourceType === "Foundry" && (
            <TextField name="azure.project" label="Foundry project" required />
          )}
          <TextField
            name="azure.api_version"
            label="API version"
            required
            placeholder="2025-04-01-preview"
          />
          <ChoiceField
            name="azure.auth_mode"
            label="Authentication"
            defaultValue="APIKey"
            options={[
              ["APIKey", KeyRound, "API key"],
              ["ServicePrincipal", ShieldCheck, "Service principal"],
            ]}
            onChange={resetCredentials}
          />
        </>
      )}
      {isCompatibleKind && (
        <>
          <Field>
            <FieldLabel htmlFor="provider-base-url" required>
              Base URL
            </FieldLabel>
            <Input
              id="provider-base-url"
              type="url"
              placeholder={baseURLTemplate ?? "https://api.example.com"}
              autoComplete="off"
              spellCheck={false}
              aria-invalid={getFieldState(`${compatibleField}.base_url`, formState).invalid}
              {...form.register(`${compatibleField}.base_url`)}
              aria-required="true"
            />
            <FieldError errors={[getFieldState(`${compatibleField}.base_url`, formState).error]} />
            {baseURLTemplate ? (
              <FieldDescription>Replace the placeholders in {baseURLTemplate}.</FieldDescription>
            ) : null}
          </Field>
          <ChoiceField
            name={`${compatibleField}.auth_mode`}
            label="Authentication"
            defaultValue="APIKey"
            options={[
              ["APIKey", KeyRound, "API key"],
              ["None", ShieldOff, "No authentication"],
            ]}
            onChange={(value) => {
              resetCredentials()
              form.setValue(
                `${compatibleField}.auth_header`,
                value === "APIKey" ? "authorization" : undefined,
                touched
              )
              form.setValue(`${compatibleField}.auth_prefix`, undefined, touched)
            }}
          />
        </>
      )}
      {(override || isCompatibleKind) && (
        <ProviderAdvanced
          key={kind}
          compatibleField={isCompatibleKind ? compatibleField : undefined}
          override={override}
        />
      )}
    </FormSection>
  )
}

export function ProviderCredentials({
  kind,
  editing,
}: {
  kind: InferenceProviderKind
  editing: boolean
}) {
  const form = useFormContext<InferenceProviderWriteDiscriminatorWritable>()
  const { override, compatibleField, isCompatibleKind } = connectionFields(kind)
  const azureAuthMode = useWatch({ control: form.control, name: "azure.auth_mode" })
  const customAuthMode = useWatch({
    control: form.control,
    name: `${compatibleField}.auth_mode`,
  })
  const bedrockAuthMode = useWatch({ control: form.control, name: "bedrock.auth_mode" })

  return (
    <FormSection
      icon={KeyRound}
      title="Credentials"
      description={editing ? "Leave blank to keep the current credentials." : undefined}
    >
      {(override ||
        (isCompatibleKind && customAuthMode === "APIKey") ||
        (kind === "Azure" && azureAuthMode === "APIKey")) && (
        <TextField name="credentials.api_key" label="API key" required={!editing} secret />
      )}
      {kind === "VertexAI" && (
        <ServiceAccountJsonField control={form.control} required={!editing} />
      )}
      {kind === "Bedrock" && bedrockAuthMode === "AccessKey" && (
        <CredentialFields
          names={["access_key", "secret_key", "session_token"]}
          required={!editing}
        />
      )}
      {kind === "Bedrock" && bedrockAuthMode === "BearerToken" && (
        <CredentialFields names={["bearer_token"]} required={!editing} />
      )}
      {kind === "Azure" && azureAuthMode === "ServicePrincipal" && (
        <CredentialFields names={["client_id", "tenant_id", "client_secret"]} required={!editing} />
      )}
      {isCompatibleKind && customAuthMode === "None" && (
        <p className="text-sm text-muted-foreground">No credentials required.</p>
      )}
    </FormSection>
  )
}

/**
 * ServiceAccountJsonField isolates the controlled JSON input's value and error
 * subscriptions while also supporting file import.
 */
function ServiceAccountJsonField({
  control,
  required,
}: {
  control: Control<InferenceProviderWriteDiscriminatorWritable>
  required: boolean
}) {
  const fileRef = React.useRef<HTMLInputElement>(null)
  const { field, fieldState } = useController({
    control,
    name: "credentials.service_account_json",
  })

  return (
    <Field data-invalid={fieldState.invalid}>
      <FieldLabel htmlFor="provider-service-account-json" required={required}>
        Service account JSON
      </FieldLabel>
      <div className="space-y-2">
        <Textarea
          id="provider-service-account-json"
          {...field}
          value={field.value ?? ""}
          className="min-h-36 font-mono text-xs"
          spellCheck={false}
          aria-invalid={fieldState.invalid}
          aria-required={required}
        />
        <input
          ref={fileRef}
          type="file"
          accept="application/json,.json"
          className="sr-only"
          aria-label="Import service account JSON"
          onChange={(event) => {
            const file = event.target.files?.[0]
            if (!file) {
              return
            }
            void file.text().then(field.onChange)
          }}
        />
        <Button type="button" variant="outline" size="sm" onClick={() => fileRef.current?.click()}>
          <Upload />
          Import JSON file
        </Button>
      </div>
      <FieldError errors={[fieldState.error]} />
    </Field>
  )
}

function ChoiceField({
  name,
  label,
  defaultValue,
  options,
  onChange,
}: {
  name: FieldPathByValue<InferenceProviderWriteDiscriminatorWritable, string>
  label: string
  defaultValue: string
  options: [value: string, icon: LucideIcon, label: string][]
  onChange?: (value: string) => void
}) {
  const form = useFormContext<InferenceProviderWriteDiscriminatorWritable>()
  const formState = useFormState({ control: form.control, name })
  const id = React.useId()
  return (
    <Field>
      <FieldLabel htmlFor={id} required>
        {label}
      </FieldLabel>
      <Controller
        control={form.control}
        name={name}
        defaultValue={defaultValue}
        render={({ field, fieldState }) => (
          <Select
            value={field.value}
            onValueChange={(value) => {
              field.onChange(value)
              onChange?.(value)
            }}
          >
            <SelectTrigger
              id={id}
              className="w-full"
              aria-invalid={fieldState.invalid}
              aria-required="true"
            >
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {options.map(([value, Icon, label]) => (
                <SelectItem key={value} value={value}>
                  <Icon /> {label}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        )}
      />
      <FieldError errors={[form.getFieldState(name, formState).error]} />
    </Field>
  )
}

const credentialLabels = {
  access_key: "Access key",
  secret_key: "Secret key",
  session_token: "Session token",
  bearer_token: "Bedrock API key",
  client_id: "Client ID",
  tenant_id: "Tenant ID",
  client_secret: "Client secret",
}
function CredentialFields({
  names,
  required,
}: {
  names: (keyof typeof credentialLabels)[]
  required: boolean
}) {
  return names.map((name) => (
    <TextField
      key={name}
      name={`credentials.${name}`}
      label={credentialLabels[name]}
      required={required && name !== "session_token"}
      secret={name !== "client_id" && name !== "tenant_id"}
    />
  ))
}
