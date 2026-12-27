"use client"

import * as React from "react"
import { zodResolver } from "@hookform/resolvers/zod"
import { CircleAlert, KeyRound } from "lucide-react"
import { useForm } from "react-hook-form"
import { toast } from "sonner"
import { LoadingButton } from "@/components/interior/loading-button"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Field, FieldError, FieldLabel } from "@/components/ui/field"
import {
  Sheet,
  SheetBody,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/sheet"
import { Textarea } from "@/components/ui/textarea"
import { useSealedSubmission } from "@/features/credentials/use-sealed-submission"
import type { Error as GatewayError, SecretListItem } from "@/lib/gateway/client"
import { replaceSecretFormInputSchema } from "@/lib/validation/secrets"
import type { SecretSealing } from "./sealing"

/** Replaces the value of a secret. The current value stays in use until the cluster switches. */
export function ReplaceSecretSheet({
  agentName,
  item,
  onClose,
  sealing,
}: {
  agentName: string
  item: SecretListItem
  onClose: () => void
  sealing: SecretSealing
}) {
  const { credential } = item
  // The list updates item while this form is open, so this keeps the value it was opened for.
  const [replaces, setReplaces] = React.useState(credential?.id ?? "")
  const [error, setError] = React.useState<GatewayError>()
  const [pending, startTransition] = React.useTransition()
  const {
    formState: { errors },
    handleSubmit,
    register,
  } = useForm({
    defaultValues: { value: "" },
    resolver: zodResolver(replaceSecretFormInputSchema),
  })
  const save = useSealedSubmission({
    prepare: (id, settings: { key: string; expected_revision: string }) =>
      sealing.prepareAction(agentName, id, { purpose: "replace", ...settings }),
    submit: (id, envelope) => sealing.submitAction(agentName, id, envelope),
  })

  const submit = (expected_revision: string) =>
    handleSubmit(({ value }) => {
      setError(undefined)
      startTransition(async () => {
        const result = await save({
          credential: { value },
          expected: {
            configuration: { agent: agentName, hosts: item.hosts, key: item.key },
            installationId: sealing.installationId,
            kind: "agent_secret",
            purpose: "replace",
            workspaceId: sealing.workspaceId,
          },
          settings: { key: item.key, expected_revision },
        })
        if (result.error) {
          setError(result.error)
          return
        }
        toast.success("Encrypted value saved")
        onClose()
      })
    })
  const newer = credential?.state === "active" && credential.id !== replaces ? credential : null

  return (
    <Sheet open onOpenChange={(open) => open || onClose()}>
      <SheetContent size="half">
        <SheetHeader>
          <SheetTitle>Replace {item.key}</SheetTitle>
          <SheetDescription>
            Your browser encrypts the new value for {sealing.clusterName}. The current value stays
            in use until the cluster switches, even if it is disconnected now.
          </SheetDescription>
        </SheetHeader>
        <form
          className="flex min-h-0 flex-1 flex-col"
          noValidate
          onSubmit={(event) => void submit(replaces)(event)}
        >
          <SheetBody className="flex flex-col gap-4">
            <Field data-invalid={Boolean(errors.value)}>
              <FieldLabel htmlFor="replace-secret-value" required>
                New value
              </FieldLabel>
              <Textarea
                aria-describedby="replace-secret-value-error"
                aria-invalid={Boolean(errors.value)}
                aria-required="true"
                autoComplete="off"
                className="min-h-32 resize-y font-mono"
                id="replace-secret-value"
                placeholder="Enter secret value…"
                {...register("value")}
              />
              {errors.value ? (
                <FieldError errors={[errors.value]} id="replace-secret-value-error" />
              ) : null}
            </Field>
            {error ? (
              <Alert variant="destructive">
                <CircleAlert aria-hidden="true" />
                <AlertDescription>
                  <p>{error.message}</p>
                  {error.code === "credential_changed" && newer ? (
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      disabled={pending}
                      onClick={() => {
                        setReplaces(newer.id)
                        void submit(newer.id)()
                      }}
                    >
                      Replace the newer value
                    </Button>
                  ) : null}
                </AlertDescription>
              </Alert>
            ) : null}
          </SheetBody>
          <SheetFooter>
            <LoadingButton pending={pending} pendingLabel="Encrypting…" type="submit">
              <KeyRound data-icon="inline-start" />
              Replace value
            </LoadingButton>
          </SheetFooter>
        </form>
      </SheetContent>
    </Sheet>
  )
}
