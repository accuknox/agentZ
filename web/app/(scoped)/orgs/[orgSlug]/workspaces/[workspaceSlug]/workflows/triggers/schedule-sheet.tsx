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
  SheetContent,
  SheetDescription,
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
  WorkflowInputContractResult,
} from "@/data/types"
import {
  type WorkflowInputContract,
  type WorkflowInputFormValues,
  workflowInputDefaultValues,
  workflowScheduleFormSchema,
  type WorkflowScheduleFormValues,
  workflowScheduleInputsSchema,
} from "@/data/workflow-schedule.schema"

const historyLimitDefault = 3
const timeoutSecondsDefault = 3600
const timeZones = dayjs.tz.names()
const scheduleServerFieldSchema = workflowScheduleFormSchema.keyof()
const scheduleResolver = zodResolver(workflowScheduleFormSchema)

const createDefaults: WorkflowScheduleFormValues = {
  name: "",
  workflow_name: "",
  schedule: "",
  time_zone: "UTC",
  timeout_seconds: timeoutSecondsDefault,
  successful_runs_history_limit: historyLimitDefault,
  failed_runs_history_limit: historyLimitDefault,
}

type ScheduleSheetActionState = CreateWorkflowScheduleFormState | UpdateWorkflowScheduleFormState

type ScheduleSheetAction = (
  agentName: string,
  state: ScheduleSheetActionState,
  formData: FormData
) => Promise<ScheduleSheetActionState>

type ScheduleSheetCreateProps = {
  agentName: string
  mode: "create"
  workflows: WorkflowSummary[]
  createWorkflowScheduleAction: ScheduleSheetAction
  getWorkflowInputContractAction: (
    agentName: string,
    workflowName: string
  ) => Promise<WorkflowInputContractResult>
  open: boolean
  onOpenChangeAction: (open: boolean) => void
}

type ScheduleSheetUpdateProps = {
  agentName: string
  mode: "update"
  workflows: WorkflowSummary[]
  scheduleItem: WorkflowSchedule
  putWorkflowScheduleAction: ScheduleSheetAction
  getWorkflowInputContractAction: (
    agentName: string,
    workflowName: string
  ) => Promise<WorkflowInputContractResult>
  open: boolean
  onOpenChangeAction: (open: boolean) => void
}

type ScheduleSheetProps = ScheduleSheetCreateProps | ScheduleSheetUpdateProps

export function ScheduleSheet(props: ScheduleSheetProps) {
  const { orgSlug, workspaceSlug } = useParams<{ orgSlug: string; workspaceSlug: string }>()
  const { agentName, getWorkflowInputContractAction, mode, onOpenChangeAction, open, workflows } =
    props
  const scheduleItem = mode === "update" ? props.scheduleItem : null
  const [workflowInputContract, setWorkflowInputContract] = React.useState<WorkflowInputContract>({
    inputs: {},
  })
  const [schemaError, setSchemaError] = React.useState<string>()
  const [schemaPending, startSchemaTransition] = React.useTransition()
  const [timeZoneOpen, setTimeZoneOpen] = React.useState(false)
  const schemaRequestRef = React.useRef(0)
  const initialValues = React.useMemo<WorkflowScheduleFormValues>(() => {
    if (scheduleItem) {
      return scheduleValuesFromItem(scheduleItem)
    }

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
  const inputsForm = useWorkflowInputsForm(workflowInputContract)
  const {
    clearErrors,
    setError,
    formState: { errors },
  } = form
  const [state, action, isPending] = React.useActionState<ScheduleSheetActionState, FormData>(
    async (state, formData) => {
      const result =
        mode === "create"
          ? await props.createWorkflowScheduleAction(agentName, state, formData)
          : await props.putWorkflowScheduleAction(agentName, state, formData)
      if (result.success) {
        toast.success(mode === "create" ? "Schedule created" : "Schedule updated")
        onOpenChangeAction(false)
      }
      return result
    },
    {}
  )
  const loadWorkflowInputContract = React.useCallback(
    async (workflowName: string, currentInputs: WorkflowInputFormValues) => {
      const requestId = schemaRequestRef.current + 1
      schemaRequestRef.current = requestId

      if (!workflowName) {
        setWorkflowInputContract({ inputs: {} })
        setSchemaError(undefined)
        inputsForm.reset({ inputs: {}, arbitrary_json: "" })
        return
      }

      const result = await getWorkflowInputContractAction(agentName, workflowName)
      if (schemaRequestRef.current !== requestId) {
        return
      }

      if (!result.ok) {
        setWorkflowInputContract({ inputs: {} })
        setSchemaError(result.error.message)
        inputsForm.reset({ inputs: {}, arbitrary_json: "" })
        return
      }

      const contract = {
        inputs: result.inputs,
        arbitrary_json: result.arbitrary_json,
      }
      setWorkflowInputContract(contract)
      setSchemaError(undefined)
      inputsForm.reset(
        mode === "create"
          ? workflowInputFormDefaults(contract)
          : {
              inputs: contract.arbitrary_json
                ? {}
                : mergeWorkflowInputValues(contract.inputs, currentInputs.inputs),
              arbitrary_json: contract.arbitrary_json ? currentInputs.arbitrary_json : "",
            }
      )
    },
    [agentName, getWorkflowInputContractAction, inputsForm, mode]
  )

  React.useEffect(() => {
    if (!open) {
      return
    }

    startSchemaTransition(() => {
      void loadWorkflowInputContract(
        initialValues.workflow_name,
        scheduleItem
          ? scheduleInputValuesFromItem(scheduleItem)
          : { inputs: {}, arbitrary_json: "" }
      )
    })
  }, [initialValues, loadWorkflowInputContract, open, scheduleItem])

  React.useEffect(() => {
    if (!state.error) return
    clearErrors("root")
    const generalErrors: string[] = []
    for (const err of setWorkflowInputErrors(
      inputsForm.setError,
      workflowInputContract,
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
  }, [clearErrors, inputsForm.setError, setError, state.error, workflowInputContract])

  const workflowName = useWatch({ control: form.control, name: "workflow_name" })
  const generalErrorMessage = schemaError ?? errors.root?.message

  async function submitAction(formData: FormData) {
    const [scheduleValid, inputsValid] = await Promise.all([form.trigger(), inputsForm.trigger()])
    if (!scheduleValid || !inputsValid) {
      return
    }

    const values = inputsForm.getValues()
    formData.set("time_zone", form.getValues("time_zone"))
    if (scheduleItem) formData.set("suspend", String(scheduleItem.suspend))
    if (workflowInputContract.arbitrary_json) {
      formData.set("arbitrary_json", values.arbitrary_json)
    } else {
      for (const [name, value] of Object.entries(values.inputs)) {
        if (value === undefined || value === "") {
          continue
        }
        formData.set(`input:${name}`, JSON.stringify(value))
      }
    }

    React.startTransition(() => {
      action(formData)
    })
  }

  function onSheetOpenChange(nextOpen: boolean) {
    if (!nextOpen) {
      schemaRequestRef.current += 1
      setSchemaError(undefined)
      setTimeZoneOpen(false)
      setWorkflowInputContract({ inputs: {} })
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

    startSchemaTransition(() => {
      void loadWorkflowInputContract(nextWorkflowName, inputsForm.getValues())
    })
  }

  const isUpdate = mode === "update"
  const title = isUpdate ? "Edit schedule" : "New schedule"
  const description = scheduleItem
    ? `Update the "${scheduleItem.name}" schedule. The schedule name cannot be changed.`
    : "Create a workflow schedule for this agent."
  const submitLabel = isUpdate ? "Save changes" : "Create schedule"
  const pendingLabel = isUpdate ? "Saving..." : "Creating..."

  return (
    <Sheet open={open} onOpenChange={onSheetOpenChange}>
      <SheetContent size="half" className="h-full overflow-y-auto">
        <SheetHeader>
          <SheetTitle>{title}</SheetTitle>
          <SheetDescription>{description}</SheetDescription>
        </SheetHeader>
        <form action={submitAction} className="flex flex-1 flex-col gap-4 px-4 pb-4" noValidate>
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
                  <FieldDescription>Use lowercase letters, numbers, and hyphens.</FieldDescription>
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
                      if (!nextOpen) {
                        field.onBlur()
                      }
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
                    <PopoverContent align="start" className="w-(--radix-popover-trigger-width) p-0">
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
            <Controller
              name="successful_runs_history_limit"
              control={form.control}
              render={({ field, fieldState }) => (
                <Field data-invalid={fieldState.invalid}>
                  <div className="flex items-center justify-between gap-2">
                    <FieldLabel
                      id="successful-runs-history-label"
                      htmlFor="successful-runs-history-limit"
                      required
                    >
                      Successful run history limit
                    </FieldLabel>
                    <output
                      htmlFor="successful-runs-history-limit"
                      className="text-sm text-muted-foreground tabular-nums"
                    >
                      {field.value}
                    </output>
                  </div>
                  <SliderDetents
                    id="successful-runs-history-limit"
                    aria-labelledby="successful-runs-history-label"
                    aria-describedby="successful-runs-history-description"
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
                  <FieldDescription id="successful-runs-history-description">
                    Keep this many successful runs.
                  </FieldDescription>
                  {fieldState.invalid ? <FieldError errors={[fieldState.error]} /> : null}
                </Field>
              )}
            />
            <Controller
              name="failed_runs_history_limit"
              control={form.control}
              render={({ field, fieldState }) => (
                <Field data-invalid={fieldState.invalid}>
                  <div className="flex items-center justify-between gap-2">
                    <FieldLabel
                      id="failed-runs-history-label"
                      htmlFor="failed-runs-history-limit"
                      required
                    >
                      Failed run history limit
                    </FieldLabel>
                    <output
                      htmlFor="failed-runs-history-limit"
                      className="text-sm text-muted-foreground tabular-nums"
                    >
                      {field.value}
                    </output>
                  </div>
                  <SliderDetents
                    id="failed-runs-history-limit"
                    aria-labelledby="failed-runs-history-label"
                    aria-describedby="failed-runs-history-description"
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
                  <FieldDescription id="failed-runs-history-description">
                    Keep this many failed runs.
                  </FieldDescription>
                  {fieldState.invalid ? <FieldError errors={[fieldState.error]} /> : null}
                </Field>
              )}
            />
            {workflowName ? (
              <WorkflowInputsFields
                control={inputsForm.control}
                contract={workflowInputContract}
                pending={schemaPending}
              />
            ) : null}
          </FieldGroup>
          {generalErrorMessage ? (
            <Alert className="shrink-0" variant="destructive">
              <CircleAlert aria-hidden="true" />
              <AlertDescription className="whitespace-pre-line">
                {generalErrorMessage}
              </AlertDescription>
            </Alert>
          ) : null}
          <div className="shrink-0">
            <LoadingButton
              pending={isPending}
              type="submit"
              disabled={isPending || schemaPending}
              className="w-full"
            >
              <CalendarCheck data-icon="inline-start" />
              {isPending ? pendingLabel : submitLabel}
            </LoadingButton>
          </div>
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
  const nextInputs: WorkflowInputFormValues["inputs"] = {}

  for (const name of Object.keys(inputSchema)) {
    nextInputs[name] = currentInputs[name] ?? defaults[name]
  }

  return nextInputs
}
