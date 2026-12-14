"use client"

import * as React from "react"
import { CircleAlert, Play } from "lucide-react"
import { useRouter } from "@bprogress/next/app"
import { zodResolver } from "@hookform/resolvers/zod"
import { useForm } from "react-hook-form"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { LoadingButton } from "@/components/interior/loading-button"
import { SheetBody, SheetFooter } from "@/components/ui/sheet"
import {
  setWorkflowInputErrors,
  useWorkflowInputsForm,
  WorkflowInputsFields,
} from "./workflow-inputs-form"
import { TimeoutField } from "./timeout-field"
import type { FieldError as GatewayFieldError } from "@/lib/gateway/client"
import type { TriggerWorkflowRunActionState } from "@/features/workflows/runs/actions"
import {
  type WorkflowInputContract,
  workflowInputValues,
  workflowScheduleFormSchema,
} from "@/lib/validation/workflow-schedule"

const runResolver = zodResolver(workflowScheduleFormSchema.pick({ timeout_seconds: true }))

export function RunNowForm({
  contract,
  onStarted,
  startWorkflowRunAction,
}: {
  contract: WorkflowInputContract
  onStarted: () => void
  startWorkflowRunAction: (
    state: TriggerWorkflowRunActionState,
    formData: FormData
  ) => Promise<TriggerWorkflowRunActionState>
}) {
  const router = useRouter()
  // Each opened form gets one key, so a retry after a lost response finds the
  // run it started instead of starting another.
  const [idempotencyKey] = React.useState(() => crypto.randomUUID())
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
        onStarted()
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

  async function submit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const formData = new FormData(event.currentTarget)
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
              Object.entries(workflowInputValues(values.inputs)).filter(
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
    <form onSubmit={submit} className="flex min-h-0 flex-1 flex-col" noValidate>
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
        <LoadingButton pending={pending} pendingLabel="Starting…" type="submit">
          <Play data-icon="inline-start" />
          Start run
        </LoadingButton>
      </SheetFooter>
    </form>
  )
}
