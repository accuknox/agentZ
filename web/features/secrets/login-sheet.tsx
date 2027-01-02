"use client"

import * as React from "react"
import { zodResolver } from "@hookform/resolvers/zod"
import { CircleAlert, KeyRound } from "lucide-react"
import { useForm } from "react-hook-form"
import { toast } from "sonner"
import type * as z from "zod"
import { LoadingButton } from "@/components/interior/loading-button"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Field, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import {
  Sheet,
  SheetBody,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/sheet"
import type { PutSecretFormState } from "@/data/types"
import { useSealedSubmission } from "@/features/credentials/use-sealed-submission"
import type { SecretListItem } from "@/lib/gateway/client"
import {
  customerLoginFormInputSchema,
  loginFormInputSchema,
  replaceLoginFormInputSchema,
} from "@/lib/validation/secrets"
import type { PrepareSecretInput, SaveLoginInput } from "./actions"
import { secretActions, type SecretSealing } from "./sealing"

type LoginFormInput = z.input<typeof loginFormInputSchema>
type LoginFormValues = z.output<typeof loginFormInputSchema>

const websiteFields = [
  { name: "key", label: "Name", placeholder: "GITHUB_LOGIN" },
  { name: "website", label: "Website", placeholder: "accounts.example.com" },
] as const

const loginFields = [
  { name: "username", label: "Username", placeholder: "you@example.com" },
  { name: "password", label: "Password", placeholder: "Password", type: "password" },
] as const

/** Creates a website login, or replaces the username and password of item. */
export function LoginSheet({
  agentName,
  item,
  onClose,
  saveAction,
  sealing,
}: {
  agentName: string
  item?: SecretListItem
  onClose: () => void
  saveAction: (input: SaveLoginInput) => Promise<PutSecretFormState>
  /** Set for an agent on the organization's own cluster. */
  sealing?: SecretSealing
}) {
  // The list updates item while this form is open, so this keeps the login it was opened for.
  const [replaces] = React.useState(item?.credential?.id ?? "")
  const [error, setError] = React.useState<string>()
  const [pending, startTransition] = React.useTransition()
  const saveSealed = useSealedSubmission<PrepareSecretInput>()
  const createSchema = sealing ? customerLoginFormInputSchema : loginFormInputSchema
  const {
    formState: { errors },
    handleSubmit,
    register,
  } = useForm<LoginFormInput, undefined, LoginFormValues>({
    defaultValues: { key: item?.key ?? "", website: "", username: "", password: "" },
    resolver: zodResolver(item ? replaceLoginFormInputSchema : createSchema),
  })

  async function save({
    key,
    website,
    username,
    password,
  }: LoginFormValues): Promise<PutSecretFormState> {
    const hosts = item?.hosts ?? [website]
    if (!sealing)
      return saveAction({ key, hosts, login: { username, password, replace: Boolean(item) } })
    const result = await saveSealed(secretActions(sealing, agentName), {
      credential: { username, password },
      expected: {
        configuration: { agent: agentName, hosts, key, login: true },
        installationId: sealing.installationId,
        kind: "agent_secret",
        purpose: item ? "replace" : "create",
        workspaceId: sealing.workspaceId,
      },
      settings: item
        ? { purpose: "replace", key, expected_revision: replaces }
        : { purpose: "create", hosts, key, login: true },
    })
    return result.error ? { error: result.error } : { success: true, warning: result.warning }
  }

  const submit = handleSubmit((values) => {
    setError(undefined)
    startTransition(async () => {
      const result = await save(values)
      if (result.error) {
        const details = result.error.errors?.map(({ message }) => message) ?? []
        setError([result.error.message, ...details].join("\n"))
        return
      }
      if (result.warning) toast.warning(result.warning.message)
      else toast.success("Login saved")
      onClose()
    })
  })

  return (
    <Sheet open onOpenChange={(open) => open || onClose()}>
      <SheetContent size="half" {...(item ? {} : { "aria-describedby": undefined })}>
        <SheetHeader>
          <SheetTitle>{item ? `Replace ${item.key}` : "New website login"}</SheetTitle>
          {item ? (
            <SheetDescription>
              Used at the next sign-in to {item.hosts.join(", ")}. Current sessions stay signed in.
            </SheetDescription>
          ) : null}
        </SheetHeader>
        <form
          className="flex min-h-0 flex-1 flex-col"
          noValidate
          onSubmit={(event) => void submit(event)}
        >
          <SheetBody className="flex flex-col gap-4">
            <FieldGroup>
              {[...(item ? [] : websiteFields), ...loginFields].map(({ name, label, ...input }) => (
                <Field key={name} data-invalid={Boolean(errors[name])}>
                  <FieldLabel htmlFor={`login-${name}`} required>
                    {label}
                  </FieldLabel>
                  <Input
                    aria-describedby={`login-${name}-error`}
                    aria-invalid={Boolean(errors[name])}
                    aria-required="true"
                    autoCapitalize="none"
                    autoComplete={name === "password" ? "new-password" : "off"}
                    id={`login-${name}`}
                    spellCheck={false}
                    {...input}
                    {...register(name)}
                  />
                  {errors[name] ? (
                    <FieldError errors={[errors[name]]} id={`login-${name}-error`} />
                  ) : null}
                </Field>
              ))}
            </FieldGroup>
            {error ? (
              <Alert variant="destructive">
                <CircleAlert aria-hidden="true" />
                <AlertDescription className="whitespace-pre-line">{error}</AlertDescription>
              </Alert>
            ) : null}
          </SheetBody>
          <SheetFooter>
            <LoadingButton
              pending={pending}
              pendingLabel={sealing ? "Encrypting..." : "Saving..."}
              type="submit"
            >
              <KeyRound data-icon="inline-start" />
              {item ? "Replace login" : "Save login"}
            </LoadingButton>
          </SheetFooter>
        </form>
      </SheetContent>
    </Sheet>
  )
}
