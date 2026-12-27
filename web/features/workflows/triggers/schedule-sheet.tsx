"use client"

import { queryOptions, useQuery } from "@tanstack/react-query"
import { getWorkflow, type WorkflowSchedule } from "@/lib/gateway/client"
import { browserCall } from "@/lib/gateway/call"

import { LoadingButton } from "@/components/interior/loading-button"
import * as React from "react"
import Link from "next/link"
import { useParams } from "next/navigation"
import { toast } from "sonner"
import { zodResolver } from "@hookform/resolvers/zod"
import { Controller, useForm } from "react-hook-form"
import { CalendarCheck, ChevronsUpDown, CircleAlert } from "lucide-react"

import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import {
  Command,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
} from "@/components/ui/command"
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import {
  Sheet,
  SheetBody,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/sheet"
import { SliderDetents } from "@/components/interior/slider-detents"
import { TimeoutField } from "@/features/workflows/timeout-field"
import {
  jsonText,
  setWorkflowInputErrors,
  useWorkflowInputsForm,
  workflowInputFormDefaults,
  WorkflowInputsFields,
} from "@/features/workflows/workflow-inputs-form"
import { describeCron, describeTiming } from "@/lib/cron"
import { guessTimeZone, timeZoneNames } from "@/lib/format"
import type { FormState, WorkflowActionScope } from "@/data/types"
import type {
  createWorkflowScheduleFormAction,
  updateWorkflowScheduleFormAction,
} from "@/features/workflows/triggers/actions"
import {
  type CreateWorkflowScheduleFormValues,
  oneOffScheduleFormSchema,
  type WorkflowInputContract,
  workflowInputKey,
  workflowScheduleFormSchema,
  type WorkflowScheduleFormValues,
  workflowScheduleInputsSchema,
} from "@/lib/validation/workflow-schedule"

const timeZones = timeZoneNames()
const scheduleServerFieldSchema = workflowScheduleFormSchema.keyof()
const scheduleResolver = zodResolver(workflowScheduleFormSchema)
const oneOffResolver = zodResolver(oneOffScheduleFormSchema)

const historyLimits = [
  {
    name: "successful_runs_history_limit",
    label: "Successful run history limit",
    description: "Keep this many successful runs.",
  },
  {
    name: "failed_runs_history_limit",
    label: "Failed run history limit",
    description: "Keep this many failed runs.",
  },
] as const

const noInputs: WorkflowInputContract = { inputs: {} }

// Only a save with one of these outcomes may resolve to its first attempt.
const unconfirmedSaves = new Set([
  "network_error",
  "cluster_unavailable",
  "configuration_unavailable",
])

/** A server action with its workspace scope already bound. */
export type ScopedAction<Action> = Action extends (
  scope: WorkflowActionScope,
  ...args: infer Args
) => infer Result
  ? (...args: Args) => Result
  : never

/** Creates a schedule, or edits scheduleItem when it is set. */
export function ScheduleSheet({
  agentName,
  workspaceId,
  onOpenChangeAction,
  saveWorkflowScheduleAction,
  scheduleItem,
  workflowName,
}: {
  agentName: string
  workspaceId: string
  onOpenChangeAction: (open: boolean) => void
  saveWorkflowScheduleAction: ScopedAction<
    typeof createWorkflowScheduleFormAction | typeof updateWorkflowScheduleFormAction
  >
  scheduleItem?: WorkflowSchedule
  workflowName: string
}) {
  const { orgSlug, workspaceSlug } = useParams<{ orgSlug: string; workspaceSlug: string }>()
  const isUpdate = scheduleItem !== undefined
  const [timeZoneOpen, setTimeZoneOpen] = React.useState(false)
  // The table refreshes behind the sheet. Save against what was opened.
  const [revision] = React.useState(scheduleItem?.revision)
  const attempt = React.useRef<{ draft: string; id: string } | null>(null)
  const initialValues = React.useMemo<WorkflowScheduleFormValues>(
    () => ({
      name: scheduleItem?.name ?? "",
      workflow_name: workflowName,
      schedule: scheduleItem?.schedule ?? "",
      time_zone: scheduleItem ? (scheduleItem.time_zone ?? "UTC") : guessTimeZone(),
      timeout_seconds: scheduleItem?.timeout_seconds ?? 3600,
      successful_runs_history_limit: scheduleItem?.successful_runs_history_limit ?? 3,
      failed_runs_history_limit: scheduleItem?.failed_runs_history_limit ?? 3,
    }),
    [scheduleItem, workflowName]
  )
  const oneOff = scheduleItem?.run_at !== undefined
  const form = useForm<WorkflowScheduleFormValues>({
    resolver: oneOff ? oneOffResolver : scheduleResolver,
    values: initialValues,
  })
  const {
    data: contract,
    error: contractError,
    isPending: schemaPending,
  } = useQuery(
    queryOptions({
      queryKey: ["workflow-input-contract", workspaceId, agentName, workflowName],
      gcTime: 0,
      retry: false,
      refetchOnWindowFocus: false,
      refetchOnReconnect: false,
      queryFn: async ({ signal }) => {
        const { data, error } = await getWorkflow({
          ...browserCall(workspaceId, signal),
          path: { agentName, workflowName },
        })
        if (error) throw new Error(error.message)
        return { inputs: data.inputs ?? {}, arbitrary_json: data.arbitrary_json }
      },
    })
  )
  const inputsForm = useWorkflowInputsForm(contract ?? noInputs)
  const { errors } = form.formState
  const [, action, isPending] = React.useActionState<FormState, CreateWorkflowScheduleFormValues>(
    async (_, values) => {
      // Retrying an unchanged draft resolves the first attempt.
      const draft = JSON.stringify(values)
      if (attempt.current?.draft !== draft) attempt.current = { draft, id: crypto.randomUUID() }
      let result: FormState
      try {
        result = await saveWorkflowScheduleAction(
          agentName,
          { ...values, run_at: scheduleItem?.run_at },
          attempt.current.id,
          revision
        )
      } catch {
        result = {
          error: {
            code: "network_error",
            message: "Save unconfirmed. Try again to check whether it was saved.",
          },
        }
      }
      if (result.error && !unconfirmedSaves.has(result.error.code)) attempt.current = null
      if (result.success) {
        toast.success(isUpdate ? "Schedule updated" : "Schedule created")
        onOpenChangeAction(false)
      }
      if (!result.error) return result
      form.clearErrors("root")
      const generalErrors: string[] = []
      for (const err of setWorkflowInputErrors(
        inputsForm.setError,
        contract ?? noInputs,
        result.error.errors ?? []
      )) {
        const scheduleField = scheduleServerFieldSchema.safeParse(err.field)
        if (scheduleField.success) {
          form.setError(scheduleField.data, { type: "server", message: err.message })
          continue
        }
        generalErrors.push(`${err.field}: ${err.message}`)
      }
      if (!result.error.errors?.length || generalErrors.length) {
        form.setError("root", {
          type: "server",
          message: [result.error.message, ...generalErrors].join("\n"),
        })
      }
      return result
    },
    {}
  )
  const { reset: resetInputs } = inputsForm
  React.useEffect(() => {
    if (!contract) return
    const values = workflowInputFormDefaults(contract)
    if (scheduleItem && contract.arbitrary_json) {
      values.arbitrary_json = jsonText(scheduleItem.inputs)
    } else if (scheduleItem) {
      const current = workflowScheduleInputsSchema.catch({}).parse(scheduleItem.inputs)
      for (const [name, value] of Object.entries(current)) {
        if (value !== undefined && Object.hasOwn(contract.inputs, name)) {
          values.inputs[workflowInputKey(name)] = value
        }
      }
    }
    resetInputs(values)
  }, [contract, scheduleItem, resetInputs])

  const generalErrorMessage =
    contractError?.message ?? errors.workflow_name?.message ?? errors.root?.message

  async function submitAction(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (!contract) return
    const [scheduleValid, inputsValid] = await Promise.all([form.trigger(), inputsForm.trigger()])
    if (scheduleValid && inputsValid)
      React.startTransition(() => action({ ...form.getValues(), ...inputsForm.getValues() }))
  }

  const title = isUpdate ? "Edit schedule" : "New schedule"
  const description = scheduleItem
    ? `Update the "${scheduleItem.name}" schedule. The schedule name cannot be changed.`
    : `Choose when to run ${workflowName}.`

  return (
    <Sheet open onOpenChange={onOpenChangeAction}>
      <SheetContent size="half">
        <SheetHeader>
          <SheetTitle>{title}</SheetTitle>
          <SheetDescription>{description}</SheetDescription>
        </SheetHeader>
        <form onSubmit={submitAction} className="flex min-h-0 flex-1 flex-col" noValidate>
          <SheetBody className="flex flex-col gap-4">
            <FieldGroup>
              {scheduleItem?.delivery ? (
                <Field>
                  <FieldLabel>Reports to</FieldLabel>
                  <Link
                    className="text-sm text-primary underline underline-offset-4"
                    href={`/orgs/${orgSlug}/workspaces/${workspaceSlug}/agents/${agentName}/sessions/${scheduleItem.delivery.session_id}`}
                  >
                    This chat
                  </Link>
                </Field>
              ) : null}
              <Controller
                name="name"
                control={form.control}
                render={({ field, fieldState }) => (
                  <Field data-invalid={fieldState.invalid}>
                    <FieldLabel htmlFor="schedule-name" required>
                      Name
                    </FieldLabel>
                    <Input
                      id="schedule-name"
                      ref={field.ref}
                      value={field.value}
                      onBlur={field.onBlur}
                      onChange={field.onChange}
                      placeholder="nightly-triage"
                      aria-invalid={fieldState.invalid}
                      aria-required="true"
                      disabled={isUpdate}
                      readOnly={isUpdate}
                      aria-describedby="schedule-name-error"
                    />

                    <FieldDescription>
                      Use lowercase letters, numbers, and hyphens.
                    </FieldDescription>
                    {fieldState.invalid ? (
                      <FieldError errors={[fieldState.error]} id="schedule-name-error" />
                    ) : null}
                  </Field>
                )}
              />
              <Controller
                name="schedule"
                control={form.control}
                render={({ field, fieldState }) => (
                  <Field data-invalid={fieldState.invalid}>
                    <FieldLabel htmlFor="schedule-cron" required>
                      Schedule
                    </FieldLabel>
                    <Input
                      id="schedule-cron"
                      name={field.name}
                      ref={field.ref}
                      value={field.value}
                      onBlur={field.onBlur}
                      onChange={field.onChange}
                      placeholder="0 3 * * 1"
                      className="font-mono"
                      aria-invalid={fieldState.invalid}
                      aria-required="true"
                      aria-describedby="schedule-cron-error"
                    />
                    <FieldDescription>
                      {describeCron(field.value) ??
                        (oneOff && !field.value
                          ? `${describeTiming(scheduleItem)}. Enter a cron expression to make it recurring.`
                          : "Enter a 5-field cron expression.")}
                    </FieldDescription>
                    {fieldState.invalid ? (
                      <FieldError errors={[fieldState.error]} id="schedule-cron-error" />
                    ) : null}
                  </Field>
                )}
              />
              <Controller
                name="time_zone"
                control={form.control}
                render={({ field, fieldState }) => (
                  <Field data-invalid={fieldState.invalid}>
                    <FieldLabel htmlFor="schedule-time-zone" required>
                      Time zone
                    </FieldLabel>
                    <Popover
                      open={timeZoneOpen}
                      onOpenChange={(nextOpen) => {
                        setTimeZoneOpen(nextOpen)
                        if (!nextOpen) field.onBlur()
                      }}
                    >
                      <PopoverTrigger asChild>
                        <Button
                          id="schedule-time-zone"
                          ref={field.ref}
                          type="button"
                          variant="outline"
                          role="combobox"
                          aria-expanded={timeZoneOpen}
                          aria-invalid={fieldState.invalid}
                          aria-required="true"
                          disabled={isPending || schemaPending}
                          className="w-full justify-between font-normal"
                        >
                          <span className="truncate">{field.value}</span>
                          <ChevronsUpDown className="size-4 shrink-0 text-muted-foreground" />
                        </Button>
                      </PopoverTrigger>
                      <PopoverContent
                        align="start"
                        className="w-(--radix-popover-trigger-width) p-0"
                      >
                        <Command>
                          <CommandInput placeholder="Search time zones…" />
                          <CommandList>
                            <CommandEmpty>No time zone found.</CommandEmpty>
                            <CommandGroup>
                              {timeZones.map((timeZone) => (
                                <CommandItem
                                  key={timeZone}
                                  value={timeZone}
                                  data-checked={field.value === timeZone}
                                  onSelect={() => {
                                    field.onChange(timeZone)
                                    form.clearErrors("time_zone")
                                    setTimeZoneOpen(false)
                                  }}
                                >
                                  {timeZone}
                                </CommandItem>
                              ))}
                            </CommandGroup>
                          </CommandList>
                        </Command>
                      </PopoverContent>
                    </Popover>
                    {fieldState.invalid ? <FieldError errors={[fieldState.error]} /> : null}
                  </Field>
                )}
              />
              <TimeoutField
                id="schedule-timeout"
                {...form.register("timeout_seconds", { valueAsNumber: true })}
                errors={[errors.timeout_seconds]}
              />
              {historyLimits.map(({ name, label, description }) => (
                <Controller
                  key={name}
                  name={name}
                  control={form.control}
                  render={({ field, fieldState }) => (
                    <Field data-invalid={fieldState.invalid}>
                      <div className="flex items-center justify-between gap-2">
                        <FieldLabel id={`${name}-label`} htmlFor={name} required>
                          {label}
                        </FieldLabel>
                        <output
                          htmlFor={name}
                          className="text-sm text-muted-foreground tabular-nums"
                        >
                          {field.value}
                        </output>
                      </div>
                      <SliderDetents
                        id={name}
                        aria-labelledby={`${name}-label`}
                        aria-describedby={`${name}-description`}
                        detents={[1, 2, 3, 4, 5, 6, 7, 8, 9, 10]}
                        min={1}
                        max={10}
                        step={1}
                        name={field.name}
                        ref={field.ref}
                        value={field.value}
                        onValueChange={field.onChange}
                        onBlur={field.onBlur}
                        aria-invalid={fieldState.invalid}
                        aria-required="true"
                      />
                      <FieldDescription id={`${name}-description`}>{description}</FieldDescription>
                      {fieldState.invalid ? <FieldError errors={[fieldState.error]} /> : null}
                    </Field>
                  )}
                />
              ))}
              {contractError ? null : (
                <WorkflowInputsFields control={inputsForm.control} contract={contract} />
              )}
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
            <LoadingButton
              pending={isPending}
              pendingLabel={isUpdate ? "Saving…" : "Creating…"}
              type="submit"
              disabled={contract === undefined}
            >
              <CalendarCheck data-icon="inline-start" />
              {isUpdate ? "Save changes" : "Create schedule"}
            </LoadingButton>
          </SheetFooter>
        </form>
      </SheetContent>
    </Sheet>
  )
}
