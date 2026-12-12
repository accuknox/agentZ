"use client"

import { LoadingButton } from "@/components/interior/loading-button"
import { PasswordStrength } from "@/components/interior/password-strength"

import Link from "next/link"
import * as React from "react"
import { zodResolver } from "@hookform/resolvers/zod"
import { Controller, useForm } from "react-hook-form"
import { UserPlus, CircleAlert } from "lucide-react"
import { z } from "zod"
import type { AuthError, SocialProvider } from "@/lib/auth-messages"
import { authErrorMessages } from "@/lib/auth-messages"
import { authClient } from "@/lib/auth-client"
import { signInURL } from "@/lib/sign-in-redirect"
import { passwordSchema } from "@/lib/password-policy"
import {
  Field,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
  FieldSeparator,
} from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { SocialAuthButtons } from "./social-auth-buttons"
import { Alert, AlertDescription } from "@/components/ui/alert"

const signUpSchema = z
  .object({
    email: z.email("Enter a valid email address."),
    name: z.string().trim().min(1, "Enter your name."),
    password: passwordSchema,
    confirmPassword: z.string().min(1, "Confirm your password."),
  })
  .refine((value) => value.password === value.confirmPassword, {
    message: "Passwords do not match.",
    path: ["confirmPassword"],
  })

type SignUpValues = z.infer<typeof signUpSchema>

type SignUpFormProps = {
  actions: Record<SocialProvider, (formData: FormData) => Promise<void>>
  providers: SocialProvider[]
  returnTo?: string
  oauthQuery?: string
  routeError?: AuthError
  routeProvider?: SocialProvider
}

export function SignUpForm({
  actions,
  providers,
  returnTo,
  oauthQuery,
  routeError,
  routeProvider,
}: SignUpFormProps) {
  const [, startTransition] = React.useTransition()
  const [pendingAction, setPendingAction] = React.useState<"password" | SocialProvider>()
  const [passwordActionError, setPasswordActionError] = React.useState<string>()
  const [routeErrorVisible, setRouteErrorVisible] = React.useState(true)
  const { clearErrors, control, handleSubmit, setError } = useForm<SignUpValues>({
    resolver: zodResolver(signUpSchema),
    defaultValues: {
      confirmPassword: "",
      email: "",
      name: "",
      password: "",
    },
    mode: "onSubmit",
    reValidateMode: "onBlur",
  })

  function submit(values: SignUpValues): void {
    setPendingAction("password")
    setPasswordActionError(undefined)
    setRouteErrorVisible(false)
    startTransition(async () => {
      const result = await authClient.signUp.email({
        callbackURL: returnTo ?? "/",
        email: values.email,
        name: values.name,
        password: values.password,
      })

      if (result.error) {
        setPendingAction(undefined)
        if (result.error.code === "USER_ALREADY_EXISTS_USE_ANOTHER_EMAIL") {
          setError("email", {
            type: "server",
            message: authErrorMessages.user_exists,
          })
          return
        }

        if (result.error.code === "EMAIL_PASSWORD_AUTH_NOT_ALLOWED") {
          setError("email", {
            type: "server",
            message: authErrorMessages.email_password_auth_not_allowed,
          })
          return
        }

        if (result.error.code === "EMAIL_PASSWORD_SIGN_UP_DISABLED") {
          setPasswordActionError("Email/password sign-up is not available.")
          return
        }

        setPasswordActionError(result.error.message ?? "Sign-up could not be completed. Try again.")
        return
      }

      // The OAuth client follows the provider's redirect after creating the session.
      if (!oauthQuery) window.location.replace(returnTo ?? "/")
    })
  }

  const pendingProvider = pendingAction === "password" ? undefined : pendingAction
  const locked = pendingAction !== undefined
  const providerErrors =
    routeErrorVisible && routeError && routeProvider && providers.includes(routeProvider)
      ? { [routeProvider]: authErrorMessages[routeError] }
      : undefined
  const pageError =
    routeErrorVisible && routeError && !providerErrors ? authErrorMessages[routeError] : undefined

  return (
    <div className="flex flex-col gap-7">
      <div className="flex flex-col gap-2">
        <h1 className="text-3xl font-semibold tracking-tight">Create your account</h1>
        <p className="text-sm text-pretty text-muted-foreground">
          A workspace for you and your agents.
        </p>
      </div>
      {pageError ? (
        <Alert variant="destructive">
          <CircleAlert aria-hidden="true" />
          <AlertDescription>{pageError}</AlertDescription>
        </Alert>
      ) : null}
      <form
        className="flex flex-col gap-5"
        method="post"
        onSubmit={handleSubmit(submit)}
        noValidate
      >
        <FieldGroup>
          <Controller
            name="name"
            control={control}
            render={({ field, fieldState }) => (
              <Field data-invalid={fieldState.invalid}>
                <FieldLabel htmlFor="signup-name" required>
                  Name
                </FieldLabel>
                <Input
                  {...field}
                  id="signup-name"
                  autoComplete="name"
                  aria-invalid={fieldState.invalid}
                  disabled={locked}
                  aria-describedby="signup-name-error"
                  aria-required="true"
                />
                <FieldError errors={[fieldState.error]} id="signup-name-error" />
              </Field>
            )}
          />
          <Controller
            name="email"
            control={control}
            render={({ field, fieldState }) => (
              <Field data-invalid={fieldState.invalid}>
                <FieldLabel htmlFor="signup-email" required>
                  Email
                </FieldLabel>
                <Input
                  {...field}
                  id="signup-email"
                  type="email"
                  autoComplete="email"
                  suppressHydrationWarning
                  aria-invalid={fieldState.invalid}
                  disabled={locked}
                  onBlur={() => {
                    if (fieldState.error?.type === "server") {
                      clearErrors("email")
                    }
                    field.onBlur()
                  }}
                  aria-describedby="signup-email-error"
                  aria-required="true"
                />
                <FieldError errors={[fieldState.error]} id="signup-email-error" />
              </Field>
            )}
          />
          <Controller
            name="password"
            control={control}
            render={({ field, fieldState }) => (
              <Field data-invalid={fieldState.invalid}>
                <FieldLabel htmlFor="signup-password" required>
                  Password
                </FieldLabel>
                <Input
                  {...field}
                  id="signup-password"
                  type="password"
                  autoComplete="new-password"
                  suppressHydrationWarning
                  aria-invalid={fieldState.invalid}
                  disabled={locked}
                  aria-describedby="signup-password-policy"
                  aria-required="true"
                />
                {fieldState.error ? (
                  <FieldError id="signup-password-policy">{fieldState.error.message}</FieldError>
                ) : (
                  <FieldDescription id="signup-password-policy">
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
                <FieldLabel htmlFor="signup-confirm-password" required>
                  Confirm password
                </FieldLabel>
                <Input
                  {...field}
                  id="signup-confirm-password"
                  type="password"
                  autoComplete="new-password"
                  suppressHydrationWarning
                  aria-invalid={fieldState.invalid}
                  disabled={locked}
                  aria-describedby="signup-confirm-password-error"
                  aria-required="true"
                />
                <FieldError errors={[fieldState.error]} id="signup-confirm-password-error" />
              </Field>
            )}
          />
        </FieldGroup>
        <div className="flex flex-col gap-3">
          <LoadingButton
            pending={pendingAction === "password"}
            type="submit"
            size="lg"
            aria-invalid={passwordActionError ? "true" : undefined}
            disabled={locked}
          >
            <UserPlus data-icon="inline-start" />
            Sign up
          </LoadingButton>
          {passwordActionError ? (
            <Alert variant="destructive">
              <CircleAlert aria-hidden="true" />
              <AlertDescription>{passwordActionError}</AlertDescription>
            </Alert>
          ) : null}
        </div>
      </form>
      {providers.length > 0 ? (
        <div className="flex flex-col gap-5">
          <FieldSeparator>or continue with</FieldSeparator>
          <SocialAuthButtons
            actions={actions}
            authPath="/signup"
            disabled={locked}
            errors={providerErrors}
            providers={providers}
            returnTo={returnTo}
            hiddenFields={{ oauth_query: oauthQuery }}
            submitLabel="Sign up"
            pendingProvider={pendingProvider}
            onPendingChangeAction={(provider) => {
              setPendingAction(provider)
              setPasswordActionError(undefined)
              setRouteErrorVisible(false)
            }}
          />
        </div>
      ) : null}
      <p className="text-center text-sm text-muted-foreground">
        Already have an account?{" "}
        <Link
          className="text-foreground underline underline-offset-4"
          href={signInURL({ returnTo, oauthQuery })}
        >
          Sign in
        </Link>
      </p>
    </div>
  )
}
