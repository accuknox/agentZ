"use client"

import * as React from "react"
import { CircleAlert, Play } from "lucide-react"
import { useRouter } from "@bprogress/next/app"
import { zodResolver } from "@hookform/resolvers/zod"
import { useForm } from "react-hook-form"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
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
import { TimeoutField } from "@/components/blocks/workflow/timeout-field"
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
      if (err.field !== "timeout_seconds") {
        rest.push(err)
        continue
      }
      setRunError("timeout_seconds", { type: "server", message: err.message })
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
              <TimeoutField
                id="run-timeout"
                {...runForm.register("timeout_seconds", { valueAsNumber: true })}
                errors={[runForm.formState.errors.timeout_seconds]}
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
