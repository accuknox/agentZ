"use client"

import { LoadingButton } from "@/components/interior/loading-button"
import { PasswordStrength } from "@/components/interior/password-strength"

import * as React from "react"
import { toast } from "sonner"
import { zodResolver } from "@hookform/resolvers/zod"
import { Controller, useForm } from "react-hook-form"
import { KeyRound, CircleAlert } from "lucide-react"
import { z } from "zod"
import { authClient } from "@/lib/auth-client"
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { passwordSchema } from "@/lib/password-policy"
import { Alert, AlertDescription } from "@/components/ui/alert"

const changePasswordSchema = z
  .object({
    confirmPassword: z
      .string({ error: "Confirm your new password." })
      .min(1, "Confirm your new password."),
    currentPassword: z
      .string({ error: "Enter your current password." })
      .min(1, "Enter your current password."),
    newPassword: passwordSchema,
  })
  .refine((value) => value.newPassword === value.confirmPassword, {
    message: "Passwords do not match.",
    path: ["confirmPassword"],
  })

type ChangePasswordValues = z.infer<typeof changePasswordSchema>

const currentPasswordError = "Current password is incorrect."
const genericChangePasswordError = "Password could not be changed. Try again."

export function PasswordSettings() {
  const [, startTransition] = React.useTransition()
  const [pendingAction, setPendingAction] = React.useState(false)
  const { clearErrors, control, formState, handleSubmit, reset, setError } =
    useForm<ChangePasswordValues>({
      resolver: zodResolver(changePasswordSchema),
      defaultValues: {
        confirmPassword: "",
        currentPassword: "",
        newPassword: "",
      },
      mode: "onSubmit",
      reValidateMode: "onBlur",
    })

  function submit(values: ChangePasswordValues) {
    setPendingAction(true)
    clearErrors("root")
    startTransition(async () => {
      const result = await authClient.changePassword({
        currentPassword: values.currentPassword,
        newPassword: values.newPassword,
      })

      if (result.error) {
        if (result.error.status === 400 || result.error.status === 401) {
          setPendingAction(false)
          setError("currentPassword", {
            type: "server",
            message: currentPasswordError,
          })
          return
        }

        setError("root.server", {
          type: "server",
          message: result.error.message ?? genericChangePasswordError,
        })
        setPendingAction(false)
        return
      }

      setPendingAction(false)
      toast.success("Password updated")
      reset()
    })
  }

  const rootError = formState.errors.root?.server?.message

  return (
    <section className="flex flex-col gap-4 px-4 md:px-6">
      <h2 className="text-lg font-semibold tracking-normal">Password</h2>
      <div className="w-full max-w-2xl">
        <form
          className="flex flex-col gap-5"
          method="post"
          onSubmit={handleSubmit(submit)}
          noValidate
        >
          <FieldGroup>
            <Controller
              name="currentPassword"
              control={control}
              render={({ field, fieldState }) => (
                <Field data-invalid={fieldState.invalid}>
                  <FieldLabel htmlFor="account-current-password" required>
                    Current password
                  </FieldLabel>
                  <Input
                    {...field}
                    id="account-current-password"
                    type="password"
                    autoComplete="current-password"
                    suppressHydrationWarning
                    aria-invalid={fieldState.invalid}
                    disabled={pendingAction}
                    onBlur={() => {
                      if (fieldState.error?.type === "server") {
                        clearErrors("currentPassword")
                      }
                      field.onBlur()
                    }}
                    aria-describedby="account-current-password-error"
                    aria-required="true"
                  />
                  <FieldError errors={[fieldState.error]} id="account-current-password-error" />
                </Field>
              )}
            />
            <Controller
              name="newPassword"
              control={control}
              render={({ field, fieldState }) => (
                <Field data-invalid={fieldState.invalid}>
                  <FieldLabel htmlFor="account-new-password" required>
                    New password
                  </FieldLabel>
                  <Input
                    {...field}
                    id="account-new-password"
                    type="password"
                    autoComplete="new-password"
                    suppressHydrationWarning
                    aria-invalid={fieldState.invalid}
                    disabled={pendingAction}
                    aria-describedby="account-new-password-policy"
                    aria-required="true"
                  />
                  {fieldState.error ? (
                    <FieldError id="account-new-password-policy">
                      {fieldState.error.message}
                    </FieldError>
                  ) : (
                    <FieldDescription id="account-new-password-policy">
                      <PasswordStrength value={field.value} />
                    </FieldDescription>
                  )}
                </Field>
              )}
            />
            <Controller
              name="confirmPassword"
              control={control}
              render={({ field, fieldState }) => (
                <Field data-invalid={fieldState.invalid}>
                  <FieldLabel htmlFor="account-confirm-password" required>
                    Confirm new password
                  </FieldLabel>
                  <Input
                    {...field}
                    id="account-confirm-password"
                    type="password"
                    autoComplete="new-password"
                    suppressHydrationWarning
                    aria-invalid={fieldState.invalid}
                    disabled={pendingAction}
                    aria-describedby="account-confirm-password-error"
                    aria-required="true"
                  />
                  <FieldError errors={[fieldState.error]} id="account-confirm-password-error" />
                </Field>
              )}
            />
          </FieldGroup>
          {rootError ? (
            <Alert variant="destructive">
              <CircleAlert aria-hidden="true" />
              <AlertDescription>{rootError}</AlertDescription>
            </Alert>
          ) : null}
          <div>
            <LoadingButton pending={pendingAction} type="submit">
              <KeyRound data-icon="inline-start" />
              Update password
            </LoadingButton>
          </div>
        </form>
      </div>
    </section>
  )
}
