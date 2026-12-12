"use client"

import { LoadingButton } from "@/components/interior/loading-button"
import * as React from "react"
import { toast } from "sonner"
import { zodResolver } from "@hookform/resolvers/zod"
import { Controller, useForm } from "react-hook-form"
import { KeyRound, CircleAlert } from "lucide-react"
import type { PutSecretFormAction, PutSecretFormState } from "@/data/types"
import { secretFormInputSchema } from "@/lib/validation/secrets"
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

type SecretFormInput = z.input<typeof secretFormInputSchema>
type SecretFormValues = z.output<typeof secretFormInputSchema>

const defaultFormValues: SecretFormInput = {
  key: "",
  value: "",
  hosts: "",
}

export function SecretSheet({
  agentName,
  putSecretAction,
  open,
  onOpenChangeAction,
}: {
  agentName: string
  putSecretAction: PutSecretFormAction
  open: boolean
  onOpenChangeAction: (open: boolean) => void
}) {
  const [state, action, isPending] = React.useActionState(
    async (state: PutSecretFormState, formData: FormData) => {
      const result = await putSecretAction(agentName, state, formData)
      if (result.success) {
        if (result.warning) {
          toast.warning(result.warning.message)
        } else {
          toast.success("Secret created")
        }
        onOpenChangeAction(false)
      }
      return result
    },
    {}
  )
  const {
    clearErrors,
    control,
    formState: { errors },
    handleSubmit,
    register,
    reset,
    setError,
  } = useForm<SecretFormInput, undefined, SecretFormValues>({
    resolver: zodResolver(secretFormInputSchema),
    mode: "onSubmit",
    reValidateMode: "onChange",
    defaultValues: defaultFormValues,
  })

  React.useEffect(() => {
    const messages = new Map<keyof SecretFormInput, string[]>()
    for (const err of state.error?.errors ?? []) {
      if (err.field === "key" || err.field === "value" || err.field === "hosts") {
        messages.set(err.field, [...(messages.get(err.field) ?? []), err.message])
      }
    }
    for (const [field, errors] of messages) {
      setError(field, { type: "server", message: errors[0], types: { server: errors } })
    }
  }, [setError, state.error])

  function submitAction(values: SecretFormValues) {
    const formData = new FormData()
    formData.set("key", values.key)
    formData.set("value", values.value)
    formData.set("hosts", values.hosts.join("\n"))

    React.startTransition(() => {
      action(formData)
    })
  }

  function onSubmit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    clearErrors()
    void handleSubmit(submitAction)()
  }

  const generalErrorMessage = (() => {
    if (!state.error) {
      return undefined
    }

    const generalErrors =
      state.error.errors?.filter((error) => !["key", "value", "hosts"].includes(error.field)) ?? []
    if (state.error.errors?.length && !generalErrors.length) return undefined
    return [
      state.error.message,
      ...generalErrors.map((error) => `${error.field}: ${error.message}`),
    ].join("\n")
  })()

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
            Create a static secret. Its value becomes write-only after you save it.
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
                  placeholder="Enter secret value..."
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
            <LoadingButton pending={isPending} pendingLabel="Creating..." type="submit">
              <KeyRound data-icon="inline-start" />
              Create secret
            </LoadingButton>
          </SheetFooter>
        </form>
      </SheetContent>
    </Sheet>
  )
}
