"use client"

import { LoadingButton } from "@/components/interior/loading-button"
import * as React from "react"
import Link from "next/link"
import { useParams } from "next/navigation"
import { toast } from "sonner"
import { zodResolver } from "@hookform/resolvers/zod"
import { Controller, useForm, useWatch } from "react-hook-form"
import { CalendarCheck, ChevronsUpDown, CircleAlert, Workflow } from "lucide-react"
import type { WorkflowSchedule, WorkflowSummary } from "@/lib/gateway/client"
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
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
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
import {
  jsonText,
  setWorkflowInputErrors,
  useWorkflowInputsForm,
  workflowInputFormDefaults,
  WorkflowInputsFields,
} from "@/components/blocks/workflow/workflow-inputs-form"
import { describeCron } from "@/lib/cron"
import { dayjs } from "@/lib/format"
import type {
  CreateWorkflowScheduleFormState,
  UpdateWorkflowScheduleFormState,
  WorkflowActionScope,
} from "@/data/types"
import type {
  createWorkflowScheduleFormAction,
  getWorkflowInputContractAction as getWorkflowInputContractServerAction,
  updateWorkflowScheduleFormAction,
} from "@/data/workflow-schedule.actions"
import {
  type WorkflowInputContract,
  type WorkflowInputFormValues,
  workflowInputDefaultValues,
  workflowScheduleFormSchema,
  type WorkflowScheduleFormValues,
  workflowScheduleInputsSchema,
} from "@/data/workflow-schedule.schema"

const timeZones = dayjs.tz.names()
const scheduleServerFieldSchema = workflowScheduleFormSchema.keyof()
const scheduleResolver = zodResolver(workflowScheduleFormSchema)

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

const createDefaults: WorkflowScheduleFormValues = {
  name: "",
  workflow_name: "",
  schedule: "",
  time_zone: "UTC",
  timeout_seconds: 3600,
  successful_runs_history_limit: 3,
  failed_runs_history_limit: 3,
}

/** A server action with its workspace scope already bound. */
export type ScopedAction<Action> = Action extends (
  scope: WorkflowActionScope,
  ...args: infer Args
) => infer Result
  ? (...args: Args) => Result
  : never

type ScheduleSheetState = CreateWorkflowScheduleFormState | UpdateWorkflowScheduleFormState

type LoadedContract = { workflowName: string } & (
  { ok: true; contract: WorkflowInputContract } | { ok: false; error: string }
)

/** Creates a schedule, or edits scheduleItem when it is set. */
export function ScheduleSheet({
  agentName,
  getWorkflowInputContractAction,
  onOpenChangeAction,
  open,
  saveWorkflowScheduleAction,
  scheduleItem,
  workflows,
}: {
  agentName: string
  getWorkflowInputContractAction: ScopedAction<typeof getWorkflowInputContractServerAction>
  onOpenChangeAction: (open: boolean) => void
  open: boolean
  saveWorkflowScheduleAction: ScopedAction<
    typeof createWorkflowScheduleFormAction | typeof updateWorkflowScheduleFormAction
  >
  scheduleItem?: WorkflowSchedule
  workflows: WorkflowSummary[]
}) {
  const { orgSlug, workspaceSlug } = useParams<{ orgSlug: string; workspaceSlug: string }>()
  const isUpdate = scheduleItem !== undefined
  const [loaded, setLoaded] = React.useState<LoadedContract>()
  const [timeZoneOpen, setTimeZoneOpen] = React.useState(false)
  const schemaRequestRef = React.useRef(0)
  const initialValues = React.useMemo<WorkflowScheduleFormValues>(() => {
    if (scheduleItem) return scheduleValuesFromItem(scheduleItem)
    return {
      ...createDefaults,
      workflow_name: workflows[0]?.workflow_name ?? "",
      time_zone: dayjs.tz.guess(),
    }
  }, [scheduleItem, workflows])
  const form = useForm<WorkflowScheduleFormValues>({
    resolver: scheduleResolver,
    mode: "onBlur",
    defaultValues: createDefaults,
    values: initialValues,
  })
  const workflowName = useWatch({ control: form.control, name: "workflow_name" })
  // Only the selected workflow's contract counts. Until it arrives, the form cannot submit.
  const current = loaded?.workflowName === workflowName ? loaded : undefined
  let contract = workflowName ? undefined : noInputs
  if (current?.ok) contract = current.contract
  const schemaError = current?.ok === false ? current.error : undefined
  const inputsForm = useWorkflowInputsForm(contract ?? noInputs)
  const {
    clearErrors,
    setError,
    formState: { errors },
  } = form
  const [state, action, isPending] = React.useActionState<ScheduleSheetState, FormData>(
    async (state, formData) => {
      const result = await saveWorkflowScheduleAction(agentName, state, formData)
      if (result.success) {
        toast.success(isUpdate ? "Schedule updated" : "Schedule created")
        onSheetOpenChange(false)
      }
      return result
    },
    {}
  )
  const loadWorkflowInputContract = React.useCallback(
    (workflowName: string, currentInputs: WorkflowInputFormValues) => {
      const requestId = schemaRequestRef.current + 1
      schemaRequestRef.current = requestId
      if (!workflowName) {
        inputsForm.reset({ inputs: {}, arbitrary_json: "" })
        return
      }

      void getWorkflowInputContractAction(agentName, workflowName)
        .catch(() => undefined)
        .then((result) => {
          if (schemaRequestRef.current !== requestId) return
          if (!result?.ok) {
            setLoaded({
              workflowName,
              ok: false,
              error: result?.error.message ?? "Could not load the workflow inputs. Try again.",
            })
            inputsForm.reset({ inputs: {}, arbitrary_json: "" })
            return
          }

          const contract = { inputs: result.inputs, arbitrary_json: result.arbitrary_json }
          setLoaded({ workflowName, ok: true, contract })
          inputsForm.reset(
            isUpdate
              ? {
                  inputs: contract.arbitrary_json
                    ? {}
                    : mergeWorkflowInputValues(contract.inputs, currentInputs.inputs),
                  arbitrary_json: contract.arbitrary_json ? currentInputs.arbitrary_json : "",
                }
              : workflowInputFormDefaults(contract)
          )
        })
    },
    [agentName, getWorkflowInputContractAction, inputsForm, isUpdate]
  )

  React.useEffect(() => {
    if (!open) return
    loadWorkflowInputContract(
      initialValues.workflow_name,
      scheduleItem ? scheduleInputValuesFromItem(scheduleItem) : { inputs: {}, arbitrary_json: "" }
    )
  }, [initialValues, loadWorkflowInputContract, open, scheduleItem])

  React.useEffect(() => {
    if (!state.error) return
    clearErrors("root")
    const generalErrors: string[] = []
    for (const err of setWorkflowInputErrors(
      inputsForm.setError,
      contract ?? noInputs,
      state.error.errors ?? []
    )) {
      const scheduleField = scheduleServerFieldSchema.safeParse(err.field)
      if (scheduleField.success) {
        setError(scheduleField.data, { type: "server", message: err.message })
        continue
      }
      generalErrors.push(`${err.field}: ${err.message}`)
    }
    if (!state.error.errors?.length || generalErrors.length) {
      setError("root", {
        type: "server",
        message: [state.error.message, ...generalErrors].join("\n"),
      })
    }
  }, [clearErrors, contract, inputsForm.setError, setError, state.error])

  const generalErrorMessage = schemaError ?? errors.root?.message
  const schemaPending = contract === undefined && !schemaError

  async function submitAction(formData: FormData) {
    const [scheduleValid, inputsValid] = await Promise.all([form.trigger(), inputsForm.trigger()])
    if (!scheduleValid || !inputsValid) return

    const values = inputsForm.getValues()
    formData.set("time_zone", form.getValues("time_zone"))
    if (scheduleItem) formData.set("suspend", String(scheduleItem.suspend))
    if (contract?.arbitrary_json) {
      formData.set("arbitrary_json", values.arbitrary_json)
    } else {
      for (const [name, value] of Object.entries(values.inputs)) {
        if (value === undefined || value === "") continue
        formData.set(`input:${name}`, JSON.stringify(value))
      }
    }

    React.startTransition(() => action(formData))
  }

  function onSheetOpenChange(nextOpen: boolean) {
    if (!nextOpen) {
      schemaRequestRef.current += 1
      setTimeZoneOpen(false)
      setLoaded(undefined)
      form.reset(initialValues)
    }
    onOpenChangeAction(nextOpen)
  }

  function onWorkflowChange(nextWorkflowName: string) {
    form.clearErrors("workflow_name")
    form.setValue("workflow_name", nextWorkflowName, {
      shouldDirty: true,
      shouldTouch: true,
      shouldValidate: true,
    })

    loadWorkflowInputContract(nextWorkflowName, inputsForm.getValues())
  }

  const title = isUpdate ? "Edit schedule" : "New schedule"
  const description = scheduleItem
    ? `Update the "${scheduleItem.name}" schedule. The schedule name cannot be changed.`
    : "Create a workflow schedule for this agent."

  return (
    <Sheet open={open} onOpenChange={onSheetOpenChange}>
      <SheetContent size="half">
        <SheetHeader>
          <SheetTitle>{title}</SheetTitle>
          <SheetDescription>{description}</SheetDescription>
        </SheetHeader>
        <form action={submitAction} className="flex min-h-0 flex-1 flex-col" noValidate>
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
                    <input type="hidden" name={field.name} value={field.value} ref={field.ref} />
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
                name="workflow_name"
                control={form.control}
                render={({ field, fieldState }) => (
                  <Field data-invalid={fieldState.invalid}>
                    <FieldLabel htmlFor="schedule-workflow" required>
                      Workflow name
                    </FieldLabel>
                    <input type="hidden" name={field.name} value={field.value} ref={field.ref} />
                    <Select
                      value={field.value}
                      onValueChange={onWorkflowChange}
                      disabled={isPending || schemaPending || workflows.length === 0}
                    >
                      <SelectTrigger
                        id="schedule-workflow"
                        className="w-full"
                        aria-invalid={fieldState.invalid}
                        aria-required="true"
                        aria-describedby="schedule-workflow-error"
                      >
                        <SelectValue placeholder="Select a workflow" />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectGroup>
                          {workflows.map((workflow) => (
                            <SelectItem key={workflow.workflow_name} value={workflow.workflow_name}>
                              <Workflow />
                              {workflow.workflow_name}
                            </SelectItem>
                          ))}
                        </SelectGroup>
                      </SelectContent>
                    </Select>
                    <FieldDescription>
                      Choose the saved Workflow this schedule will run.
                    </FieldDescription>
                    {fieldState.invalid ? (
                      <FieldError errors={[fieldState.error]} id="schedule-workflow-error" />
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
                      {describeCron(field.value) ?? "Enter a 5-field cron expression."}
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
                          <CommandInput placeholder="Search time zones..." />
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
              <Controller
                name="timeout_seconds"
                control={form.control}
                render={({ field, fieldState }) => (
                  <Field data-invalid={fieldState.invalid}>
                    <FieldLabel htmlFor="schedule-timeout" required>
                      Timeout seconds
                    </FieldLabel>
                    <Input
                      id="schedule-timeout"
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
                      aria-describedby="schedule-timeout-error"
                    />
                    <FieldDescription>
                      Stop a scheduled Workflow run after this many seconds.
                    </FieldDescription>
                    {fieldState.invalid ? (
                      <FieldError errors={[fieldState.error]} id="schedule-timeout-error" />
                    ) : null}
                  </Field>
                )}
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
              {workflowName && !schemaError ? (
                <WorkflowInputsFields control={inputsForm.control} contract={contract} />
              ) : null}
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
              pendingLabel={isUpdate ? "Saving..." : "Creating..."}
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

function scheduleValuesFromItem(item: WorkflowSchedule): WorkflowScheduleFormValues {
  return {
    name: item.name,
    workflow_name: item.workflow_name,
    schedule: item.schedule,
    time_zone: item.time_zone ?? "UTC",
    timeout_seconds: item.timeout_seconds,
    successful_runs_history_limit: item.successful_runs_history_limit,
    failed_runs_history_limit: item.failed_runs_history_limit,
  }
}

function scheduleInputValuesFromItem(item: WorkflowSchedule): WorkflowInputFormValues {
  return {
    inputs: workflowScheduleInputsSchema.catch({}).parse(item.inputs),
    arbitrary_json: jsonText(item.inputs),
  }
}

function mergeWorkflowInputValues(
  inputSchema: WorkflowInputContract["inputs"],
  currentInputs: WorkflowInputFormValues["inputs"]
) {
  const defaults = workflowInputDefaultValues(inputSchema)
  return Object.fromEntries(
    Object.keys(inputSchema).map((name) => [name, currentInputs[name] ?? defaults[name]])
  )
}
