"use client"

import { LoadingButton } from "@/components/interior/loading-button"
import Link from "next/link"
import * as React from "react"
import { zodResolver } from "@hookform/resolvers/zod"
import { Controller, useForm } from "react-hook-form"
import { LogIn, CircleAlert } from "lucide-react"
import { z } from "zod"
import type { AuthError, SocialProvider } from "@/lib/auth-messages"
import { authErrorMessages } from "@/lib/auth-messages"
import { authClient } from "@/lib/auth-client"
import { Field, FieldError, FieldGroup, FieldLabel, FieldSeparator } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { SocialAuthButtons } from "./social-auth-buttons"
import { Alert, AlertDescription } from "@/components/ui/alert"

const signInSchema = z.object({
  email: z.email("Enter a valid email address."),
  password: z.string().min(1, "Enter your password."),
})

type SignInValues = z.infer<typeof signInSchema>

type SignInFormProps = {
  actions: Record<SocialProvider, (formData: FormData) => Promise<void>>
  providers: SocialProvider[]
  returnTo?: string
  oauthQuery?: string
  routeError?: AuthError
  routeProvider?: SocialProvider
  showPasswordAuth: boolean
}

const invalidCredentialsMessage = authErrorMessages.invalid_email_or_password

export function SignInForm({
  actions,
  providers,
  returnTo,
  oauthQuery,
  routeError,
  routeProvider,
  showPasswordAuth,
}: SignInFormProps) {
  const [, startTransition] = React.useTransition()
  const [pendingAction, setPendingAction] = React.useState<"password" | SocialProvider>()
  const [passwordActionError, setPasswordActionError] = React.useState<string>()
  const [routeErrorVisible, setRouteErrorVisible] = React.useState(true)
  const { control, clearErrors, handleSubmit, setError } = useForm<SignInValues>({
    resolver: zodResolver(signInSchema),
    defaultValues: {
      email: "",
      password: "",
    },
    mode: "onSubmit",
    reValidateMode: "onBlur",
  })

  function submit(values: SignInValues): void {
    setPendingAction("password")
    setPasswordActionError(undefined)
    setRouteErrorVisible(false)
    startTransition(async () => {
      const result = await authClient.signIn.email({
        callbackURL: returnTo ?? "/",
        email: values.email,
        password: values.password,
      })

      if (result.error) {
        setPendingAction(undefined)
        if (result.error.status === 401) {
          setError("email", {
            type: "server",
            message: invalidCredentialsMessage,
          })
          setError("password", {
            type: "server",
            message: invalidCredentialsMessage,
          })
          return
        }

        if (result.error.code === "EMAIL_NOT_VERIFIED") {
          setPasswordActionError("Your email is not verified.")
          return
        }

        if (result.error.code === "EMAIL_PASSWORD_DISABLED") {
          setPasswordActionError("Email/password sign-in is not available.")
          return
        }

        setPasswordActionError(result.error.message ?? "Sign-in could not be completed. Try again.")
        return
      }
    })
  }

  const pendingProvider = pendingAction === "password" ? undefined : pendingAction
  const locked = pendingAction !== undefined
  const routeCredentialErrorVisible =
    routeErrorVisible && showPasswordAuth && routeError === "invalid_email_or_password"
  const providerErrors =
    routeErrorVisible && routeError && routeProvider && providers.includes(routeProvider)
      ? { [routeProvider]: authErrorMessages[routeError] }
      : undefined
  const pageError =
    routeErrorVisible && routeError && !routeCredentialErrorVisible && !providerErrors
      ? authErrorMessages[routeError]
      : undefined
  const signUpSearch = new URLSearchParams(oauthQuery)
  if (returnTo) signUpSearch.set("returnTo", returnTo)

  return (
    <div className="flex flex-col gap-7">
      <div className="flex flex-col gap-2">
        <h1 className="text-3xl font-semibold tracking-tight">Welcome</h1>
        <p className="text-sm text-pretty text-muted-foreground">Sign in to your workspace.</p>
      </div>
      {pageError ? (
        <Alert variant="destructive">
          <CircleAlert aria-hidden="true" />
          <AlertDescription>{pageError}</AlertDescription>
        </Alert>
      ) : null}
      {showPasswordAuth ? (
        <form
          className="flex flex-col gap-5"
          method="post"
          onSubmit={handleSubmit(submit)}
          noValidate
        >
          <FieldGroup>
            <Controller
              name="email"
              control={control}
              render={({ field, fieldState }) => (
                <Field data-invalid={fieldState.invalid || routeCredentialErrorVisible}>
                  <FieldLabel htmlFor="signin-email" required>
                    Email
                  </FieldLabel>
                  <Input
                    {...field}
                    id="signin-email"
                    type="email"
                    autoComplete="email"
                    suppressHydrationWarning
                    aria-invalid={fieldState.invalid || routeCredentialErrorVisible}
                    disabled={locked}
                    onBlur={() => {
                      if (fieldState.error?.type === "server" || routeCredentialErrorVisible) {
                        clearErrors(["email", "password"])
                        setRouteErrorVisible(false)
                      }
                      field.onBlur()
                    }}
                    aria-describedby="signin-email-error"
                    aria-required="true"
                  />
                  <FieldError errors={[fieldState.error]} id="signin-email-error">
                    {fieldState.error?.message ??
                      (routeCredentialErrorVisible ? invalidCredentialsMessage : undefined)}
                  </FieldError>
                </Field>
              )}
            />
            <Controller
              name="password"
              control={control}
              render={({ field, fieldState }) => (
                <Field data-invalid={fieldState.invalid || routeCredentialErrorVisible}>
                  <FieldLabel htmlFor="signin-password" required>
                    Password
                  </FieldLabel>
                  <Input
                    {...field}
                    id="signin-password"
                    type="password"
                    autoComplete="current-password"
                    suppressHydrationWarning
                    aria-invalid={fieldState.invalid || routeCredentialErrorVisible}
                    disabled={locked}
                    onBlur={() => {
                      if (fieldState.error?.type === "server" || routeCredentialErrorVisible) {
                        clearErrors(["email", "password"])
                        setRouteErrorVisible(false)
                      }
                      field.onBlur()
                    }}
                    aria-describedby="signin-password-error"
                    aria-required="true"
                  />
                  <FieldError errors={[fieldState.error]} id="signin-password-error">
                    {fieldState.error?.message ??
                      (routeCredentialErrorVisible ? invalidCredentialsMessage : undefined)}
                  </FieldError>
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
              <LogIn data-icon="inline-start" />
              Sign in
            </LoadingButton>
            {passwordActionError ? (
              <Alert variant="destructive">
                <CircleAlert aria-hidden="true" />
                <AlertDescription>{passwordActionError}</AlertDescription>
              </Alert>
            ) : null}
          </div>
        </form>
      ) : null}
      {providers.length > 0 ? (
        <div className="flex flex-col gap-5">
          {showPasswordAuth ? <FieldSeparator>or continue with</FieldSeparator> : null}
          <SocialAuthButtons
            actions={actions}
            authPath="/signin"
            disabled={locked}
            errors={providerErrors}
            providers={providers}
            returnTo={returnTo}
            hiddenFields={{ oauth_query: oauthQuery }}
            submitLabel="Sign in"
            pendingProvider={pendingProvider}
            onPendingChangeAction={(provider) => {
              setPendingAction(provider)
              setPasswordActionError(undefined)
              setRouteErrorVisible(false)
            }}
          />
        </div>
      ) : null}
      {showPasswordAuth ? (
        <p className="text-center text-sm text-muted-foreground">
          Don&apos;t have an account?{" "}
          <Link
            className="text-foreground underline underline-offset-4"
            href={signUpSearch.size ? `/signup?${signUpSearch}` : "/signup"}
          >
            Sign up
          </Link>
        </p>
      ) : null}
    </div>
  )
}
