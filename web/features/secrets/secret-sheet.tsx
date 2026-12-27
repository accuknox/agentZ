"use client"

import { LoadingButton } from "@/components/interior/loading-button"
import * as React from "react"
import { toast } from "sonner"
import { zodResolver } from "@hookform/resolvers/zod"
import { Controller, useForm } from "react-hook-form"
import { KeyRound, CircleAlert } from "lucide-react"
import type { PutSecretFormAction, PutSecretFormState } from "@/data/types"
import { useSealedSubmission } from "@/features/credentials/use-sealed-submission"
import { customerSecretFormInputSchema, secretFormInputSchema } from "@/lib/validation/secrets"
import type * as z from "zod"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Field, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Textarea } from "@/components/ui/textarea"
import {
  Sheet,
  SheetBody,
  SheetContent,
  SheetFooter,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/sheet"
import { SecretHostsField } from "./secret-hosts-field"
import type { SecretSealing } from "./sealing"

type SecretFormInput = z.input<typeof secretFormInputSchema>
type SecretFormValues = z.output<typeof secretFormInputSchema>

const defaultFormValues: SecretFormInput = {
  key: "",
  value: "",
  hosts: "",
}

function isFormField(field: string): field is keyof SecretFormInput {
  return field === "key" || field === "value" || field === "hosts"
}

export function SecretSheet({
  agentName,
  putSecretAction,
  sealing,
  open,
  onOpenChangeAction,
}: {
  agentName: string
  putSecretAction: PutSecretFormAction
  /** Set for an agent on the organization's own cluster. */
  sealing?: SecretSealing
  open: boolean
  onOpenChangeAction: (open: boolean) => void
}) {
  const {
    clearErrors,
    control,
    formState: { errors },
    handleSubmit,
    register,
    reset,
    setError,
  } = useForm<SecretFormInput, undefined, SecretFormValues>({
    resolver: zodResolver(sealing ? customerSecretFormInputSchema : secretFormInputSchema),
    mode: "onSubmit",
    reValidateMode: "onChange",
    defaultValues: defaultFormValues,
  })
  const saveSealed = useSealedSubmission({
    prepare: (id, settings: { key: string; hosts: string[] }) =>
      sealing
        ? sealing.prepareAction(agentName, id, { purpose: "create", ...settings })
        : Promise.reject(new Error("This agent does not use encrypted secrets")),
    submit: (id, envelope) =>
      sealing
        ? sealing.submitAction(agentName, id, envelope)
        : Promise.reject(new Error("This agent does not use encrypted secrets")),
  })

  async function save(
    state: PutSecretFormState,
    { key, hosts, value }: SecretFormValues
  ): Promise<PutSecretFormState> {
    if (sealing) {
      const result = await saveSealed({
        credential: { value },
        expected: {
          configuration: { agent: agentName, hosts, key },
          installationId: sealing.installationId,
          kind: "agent_secret",
          purpose: "create",
          workspaceId: sealing.workspaceId,
        },
        settings: { hosts, key },
      })
      return result.error ? { error: result.error } : { success: true, warning: result.warning }
    }
    const formData = new FormData()
    formData.set("key", key)
    formData.set("value", value)
    formData.set("hosts", hosts.join("\n"))
    return putSecretAction(agentName, state, formData)
  }

  const [state, action, isPending] = React.useActionState(
    async (state: PutSecretFormState, values: SecretFormValues) => {
      const result = await save(state, values)
      if (result.success) {
        if (result.warning) {
          toast.warning(result.warning.message)
        } else {
          toast.success(sealing ? "Encrypted secret saved" : "Secret created")
        }
        reset(defaultFormValues)
        onOpenChangeAction(false)
      }
      const messages = new Map<keyof SecretFormInput, string[]>()
      for (const error of result.error?.errors ?? []) {
        if (isFormField(error.field)) {
          messages.set(error.field, [...(messages.get(error.field) ?? []), error.message])
        }
      }
      for (const [field, fieldMessages] of messages) {
        setError(field, {
          type: "server",
          message: fieldMessages[0],
          types: { server: fieldMessages },
        })
      }
      return result
    },
    {}
  )

  function submitAction(values: SecretFormValues) {
    React.startTransition(() => {
      action(values)
    })
  }

  function onSubmit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    clearErrors()
    void handleSubmit(submitAction)()
  }

  const generalErrors = state.error?.errors?.filter((error) => !isFormField(error.field)) ?? []
  const onlyFieldErrors = Boolean(state.error?.errors?.length) && generalErrors.length === 0
  const generalErrorMessage =
    state.error && !onlyFieldErrors
      ? [
          state.error.message,
          ...generalErrors.map((error) => `${error.field}: ${error.message}`),
        ].join("\n")
      : undefined

  return (
    <Sheet
      open={open}
      onOpenChange={(nextOpen) => {
        if (!nextOpen) {
          reset(defaultFormValues)
          clearErrors()
        }
        onOpenChangeAction(nextOpen)
      }}
    >
      <SheetContent size="half">
        <SheetHeader>
          <SheetTitle>New secret</SheetTitle>
          <SheetDescription>
            {sealing
              ? `Create a static secret for ${sealing.clusterName}. Your browser encrypts the value, and only that cluster can read it.`
              : "Create a static secret. Its value becomes write-only after you save it."}
          </SheetDescription>
        </SheetHeader>
        <form onSubmit={onSubmit} className="flex min-h-0 flex-1 flex-col" noValidate>
          <SheetBody className="flex flex-col gap-4">
            <FieldGroup>
              <Field data-invalid={Boolean(errors.key)}>
                <FieldLabel htmlFor="secret-key" required>
                  Name
                </FieldLabel>
                <Input
                  id="secret-key"
                  placeholder="SECRET_NAME"
                  aria-invalid={Boolean(errors.key)}
                  aria-required="true"
                  {...register("key")}
                  aria-describedby="secret-key-error"
                />
                {errors.key ? <FieldError errors={[errors.key]} id="secret-key-error" /> : null}
              </Field>
              <Controller
                name="hosts"
                control={control}
                render={({ field, fieldState }) => (
                  <SecretHostsField
                    allowPrivate={Boolean(sealing)}
                    name={field.name}
                    value={field.value}
                    inputRef={field.ref}
                    onBlur={field.onBlur}
                    onChange={field.onChange}
                    invalid={fieldState.invalid}
                    error={fieldState.error}
                    inputID="secret-hosts"
                  />
                )}
              />
              <Field data-invalid={Boolean(errors.value)}>
                <FieldLabel htmlFor="secret-value" required>
                  Value
                </FieldLabel>
                <Textarea
                  id="secret-value"
                  placeholder="Enter secret value…"
                  className="min-h-32 resize-y font-mono"
                  aria-invalid={Boolean(errors.value)}
                  aria-required="true"
                  {...register("value")}
                  aria-describedby="secret-value-error"
                />
                {errors.value ? (
                  <FieldError errors={[errors.value]} id="secret-value-error" />
                ) : null}
              </Field>
            </FieldGroup>
            {generalErrorMessage ? (
              <Alert variant="destructive">
                <CircleAlert aria-hidden="true" />
                <AlertDescription className="whitespace-pre-line">
                  {generalErrorMessage}
                </AlertDescription>
              </Alert>
            ) : null}
          </SheetBody>
          <SheetFooter>
            <LoadingButton pending={isPending} pendingLabel="Creating…" type="submit">
              <KeyRound data-icon="inline-start" />
              Create secret
            </LoadingButton>
          </SheetFooter>
        </form>
      </SheetContent>
    </Sheet>
  )
}
