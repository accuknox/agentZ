"use client"

import * as React from "react"
import { CircleAlert, Play } from "lucide-react"
import { useRouter } from "@bprogress/next/app"
import { zodResolver } from "@hookform/resolvers/zod"
import { Controller, useForm } from "react-hook-form"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { LoadingButton } from "@/components/interior/loading-button"
import {
  Sheet,
  SheetBody,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/sheet"
import {
  setWorkflowInputErrors,
  useWorkflowInputsForm,
  workflowInputFormDefaults,
  WorkflowInputsFields,
} from "@/components/blocks/workflow/workflow-inputs-form"
import type { FieldError as GatewayFieldError } from "@/lib/gateway/client"
import type { TriggerWorkflowRunActionState } from "@/data/workflow-run.actions"
import {
  type WorkflowInputContract,
  workflowScheduleFormSchema,
} from "@/data/workflow-schedule.schema"

const runResolver = zodResolver(workflowScheduleFormSchema.pick({ timeout_seconds: true }))

export function RunNow({
  title,
  contract,
  disabled,
  startWorkflowRunAction,
}: {
  title: string
  contract: WorkflowInputContract
  disabled: boolean
  startWorkflowRunAction: (
    state: TriggerWorkflowRunActionState,
    formData: FormData
  ) => Promise<TriggerWorkflowRunActionState>
}) {
  const router = useRouter()
  const [open, setOpen] = React.useState(false)
  // Each opened form gets one key, so a retry after a lost response finds the
  // run it started instead of starting another.
  const [idempotencyKey, setIdempotencyKey] = React.useState("")
  const form = useWorkflowInputsForm(contract)
  const runForm = useForm({
    resolver: runResolver,
    mode: "onBlur",
    defaultValues: { timeout_seconds: 3600 },
  })
  const [state, action, pending] = React.useActionState<TriggerWorkflowRunActionState, FormData>(
    async (previous, formData) => {
      const result = await startWorkflowRunAction(previous, formData).catch(
        (): TriggerWorkflowRunActionState => ({
          success: false,
          error: {
            code: "UNREACHABLE",
            message:
              "The response was lost and the run may have started. Start it again to open it.",
          },
        })
      )
      if (result.href) {
        setOpen(false)
        router.push(result.href)
      }
      return result
    },
    { success: false }
  )
  const { setError } = form
  const { setError: setRunError } = runForm

  React.useEffect(() => {
    if (!state.error) return
    const rest: GatewayFieldError[] = []
    for (const err of setWorkflowInputErrors(setError, contract, state.error.errors ?? [])) {
      if (err.field === "timeout_seconds") {
        setRunError("timeout_seconds", { type: "server", message: err.message })
      } else {
        rest.push(err)
      }
    }
    if (!state.error.errors?.length || rest.length) {
      setError("root", {
        type: "server",
        message: [state.error.message, ...rest.map((err) => `${err.field}: ${err.message}`)].join(
          "\n"
        ),
      })
    }
  }, [contract, setError, setRunError, state.error])

  async function submit(formData: FormData) {
    form.clearErrors("root")
    const valid = await Promise.all([form.trigger(), runForm.trigger()])
    if (valid.includes(false)) return
    const values = form.getValues()
    formData.set(
      "inputs",
      contract.arbitrary_json
        ? values.arbitrary_json
        : JSON.stringify(
            Object.fromEntries(
              Object.entries(values.inputs).filter(
                ([, value]) => value !== undefined && value !== ""
              )
            )
          )
    )
    formData.set("idempotency_key", idempotencyKey)
    React.startTransition(() => action(formData))
  }

  const rootError = form.formState.errors.root?.message

  return (
    <>
      <Button
        size="sm"
        disabled={disabled}
        onClick={() => {
          form.reset(workflowInputFormDefaults(contract))
          runForm.reset()
          setIdempotencyKey(crypto.randomUUID())
          setOpen(true)
        }}
      >
        <Play data-icon="inline-start" />
        Run now
      </Button>
      <Sheet open={open} onOpenChange={setOpen}>
        <SheetContent size="half">
          <SheetHeader>
            <SheetTitle>Run {title}</SheetTitle>
            <SheetDescription>Start a run now with these settings.</SheetDescription>
          </SheetHeader>
          <form action={submit} className="flex min-h-0 flex-1 flex-col" noValidate>
            <SheetBody className="flex flex-col gap-4">
              <WorkflowInputsFields control={form.control} contract={contract} />
              <Controller
                name="timeout_seconds"
                control={runForm.control}
                render={({ field, fieldState }) => (
                  <Field data-invalid={fieldState.invalid}>
                    <FieldLabel htmlFor="run-timeout" required>
                      Timeout seconds
                    </FieldLabel>
                    <Input
                      id="run-timeout"
                      name={field.name}
                      ref={field.ref}
                      type="number"
                      min={1}
                      max={604800}
                      value={field.value}
                      onBlur={field.onBlur}
                      onChange={(event) => {
                        const nextValue = Number(event.target.value)
                        field.onChange(Number.isNaN(nextValue) ? event.target.value : nextValue)
                      }}
                      aria-invalid={fieldState.invalid}
                      aria-required="true"
                      aria-describedby="run-timeout-error"
                    />
                    <FieldDescription>Stop this run after this many seconds.</FieldDescription>
                    {fieldState.invalid ? (
                      <FieldError errors={[fieldState.error]} id="run-timeout-error" />
                    ) : null}
                  </Field>
                )}
              />
              {rootError ? (
                <Alert variant="destructive">
                  <CircleAlert aria-hidden="true" />
                  <AlertDescription className="whitespace-pre-line">{rootError}</AlertDescription>
                </Alert>
              ) : null}
            </SheetBody>
            <SheetFooter>
              <LoadingButton pending={pending} pendingLabel="Starting..." type="submit">
                <Play data-icon="inline-start" />
                Start run
              </LoadingButton>
            </SheetFooter>
          </form>
        </SheetContent>
      </Sheet>
    </>
  )
}
