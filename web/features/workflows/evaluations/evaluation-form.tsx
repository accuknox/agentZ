import { LoadingButton } from "@/components/interior/loading-button"
import { useMemo, useRef, useState } from "react"
import { Scale, CircleAlert, Play, Layers } from "lucide-react"
import {
  createWorkflowEvaluation,
  updateWorkflowEvaluation,
  type EvaluationModel,
  type JsonValue,
  type Workflow,
  type WorkflowEvaluation,
  type FieldError as APIFieldError,
} from "@/lib/gateway/client"
import {
  runTimeoutSchema,
  workflowInputValues,
  workflowScheduleArbitraryJSONSchema,
} from "@/lib/validation/workflow-schedule"
import {
  setWorkflowInputErrors,
  useWorkflowInputsForm,
  WorkflowInputsFields,
} from "@/features/workflows/workflow-inputs-form"
import { Field, FieldLabel, FieldError, FieldDescription, FieldGroup } from "@/components/ui/field"
import { TimeoutField } from "@/features/workflows/timeout-field"
import { SliderDetents } from "@/components/interior/slider-detents"
import { Textarea } from "@/components/ui/textarea"
import { MultiSelectDropdown } from "@/components/ui/multi-select-dropdown"
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectLabel,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { SheetBody, SheetFooter } from "@/components/ui/sheet"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { ProviderIcons } from "@/features/inference/providers/provider-shared"

const formFields = ["models", "judge", "concurrency", "timeout_seconds"]

export function EvaluationForm({
  workflow,
  models,
  workspaceId,
  brands,
  retry,
  onComplete,
}: {
  workflow: Workflow
  models: { model: EvaluationModel; key: string; group: string }[]
  workspaceId: string
  brands: (model: EvaluationModel) => string[]
  retry?: WorkflowEvaluation
  onComplete: (result: WorkflowEvaluation) => Promise<void>
}) {
  const contract = useMemo(
    () => ({ inputs: workflow.inputs ?? {}, arbitrary_json: workflow.arbitrary_json }),
    [workflow.inputs, workflow.arbitrary_json]
  )
  const inputsForm = useWorkflowInputsForm(contract)
  const [selection, setSelection] = useState<string[]>([])
  const [concurrency, setConcurrency] = useState(1)
  const timeout = useRef<HTMLInputElement>(null)
  const [judgeKey, setJudgeKey] = useState(() => {
    const judge = retry?.request.judge
    if (!judge) return ""
    const match = models.find(
      ({ model }) =>
        model.provider_id === judge.provider_id &&
        model.model_id === judge.model_id &&
        model.variant === judge.variant
    )
    return match?.key ?? ""
  })
  const [instructions, setInstructions] = useState(retry?.request.judge_instructions ?? "")
  const [errors, setErrors] = useState<APIFieldError[]>([])
  const [failure, setFailure] = useState<string>()
  const [pending, setPending] = useState(false)
  const request = useRef<{ id: string; body: string }>(undefined)
  const busy = useRef(false)
  const errorsFor = (field: string) => errors.filter((error) => error.field === field)
  const clearErrors = (field: string) =>
    setErrors((current) => current.filter((error) => error.field !== field))

  async function submit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (busy.current) return
    busy.current = true
    const form = event.currentTarget
    const focusInvalid = () =>
      requestAnimationFrame(() => form.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus())
    try {
      const judge = models.find((item) => item.key === judgeKey)?.model
      const chosen = models.filter((item) => selection.includes(item.key)).map((item) => item.model)
      const timeoutSeconds = runTimeoutSchema.safeParse(timeout.current?.valueAsNumber)
      const issues: APIFieldError[] = []
      if (!judge) issues.push({ field: "judge", message: "Select a judge" })
      if (!retry && (!chosen.length || chosen.length > 8))
        issues.push({ field: "models", message: "Select 1–8 models" })
      if (!retry && !timeoutSeconds.success)
        for (const { message } of timeoutSeconds.error.issues)
          issues.push({ field: "timeout_seconds", message })
      const inputsValid = retry ? true : await inputsForm.trigger()
      setErrors(issues)
      setFailure(undefined)
      if (!judge || issues.length || !inputsValid) {
        focusInvalid()
        return
      }
      setPending(true)
      const headers = { "X-AgentZ-Workspace-ID": workspaceId }
      const path = { agentName: workflow.agent_name, workflowName: workflow.workflow_name }
      if (retry) {
        const { data, error } = await updateWorkflowEvaluation({
          headers,
          path: { ...path, evaluationId: retry.id },
          body: { action: "judge", judge, judge_instructions: instructions },
        })
        if (error) {
          setFailure(error.message)
          return
        }
        await onComplete(data)
        return
      }
      if (!timeoutSeconds.success) return
      const values = inputsForm.getValues()
      const typed: Record<string, JsonValue> = {}
      for (const [name, value] of Object.entries(workflowInputValues(values.inputs))) {
        if (value !== undefined && value !== "") typed[name] = value
      }
      const body = {
        inputs: workflow.arbitrary_json
          ? (workflowScheduleArbitraryJSONSchema.decode(values.arbitrary_json) ?? null)
          : typed,
        models: chosen,
        judge,
        judge_instructions: instructions,
        timeout_seconds: timeoutSeconds.data,
        concurrency,
      }
      const identity = JSON.stringify(body)
      if (request.current?.body !== identity) {
        request.current = { id: crypto.randomUUID(), body: identity }
      }
      const { data, error } = await createWorkflowEvaluation({
        headers,
        path,
        body: { ...body, id: request.current.id },
      })
      if (error) {
        const rest = setWorkflowInputErrors(inputsForm.setError, contract, error.errors ?? [])
        setErrors(rest)
        const general = rest.filter((issue) => !formFields.includes(issue.field))
        if (!error.errors?.length || general.length) {
          setFailure(
            [error.message, ...general.map((issue) => `${issue.field}: ${issue.message}`)].join(
              "\n"
            )
          )
        }
        focusInvalid()
        return
      }
      await onComplete(data)
    } catch {
      setFailure("Could not start evaluation. Your settings are saved here. Try again.")
    } finally {
      busy.current = false
      setPending(false)
    }
  }

  return (
    <form onSubmit={submit} noValidate className="flex min-h-0 flex-1 flex-col">
      <SheetBody>
        <FieldGroup>
          {retry ? null : (
            <Field data-invalid={errorsFor("models").length > 0}>
              <FieldLabel htmlFor="evaluation-models" required>
                Models
              </FieldLabel>
              <MultiSelectDropdown
                id="evaluation-models"
                aria-required="true"
                options={models.map((item) => ({
                  value: item.key,
                  label: item.model.label,
                  group: item.group,
                  iconElement: (
                    <ProviderIcons className="size-4 shrink-0" providers={brands(item.model)} />
                  ),
                  disabled: selection.length >= 8 && !selection.includes(item.key),
                }))}
                value={selection}
                onValueChangeAction={(value) => {
                  setSelection(value)
                  clearErrors("models")
                }}
                invalid={errorsFor("models").length > 0}
                placeholder="Select models"
                aria-describedby="evaluation-models-error"
              />
              <FieldError errors={errorsFor("models")} id="evaluation-models-error" />
            </Field>
          )}
          <Field data-invalid={errorsFor("judge").length > 0}>
            <FieldLabel htmlFor="evaluation-judge" required>
              <Scale className="size-4 text-muted-foreground" />
              Judge
            </FieldLabel>
            <Select
              value={judgeKey}
              onValueChange={(value) => {
                setJudgeKey(value)
                clearErrors("judge")
              }}
            >
              <SelectTrigger
                id="evaluation-judge"
                aria-required="true"
                className="w-full"
                aria-invalid={errorsFor("judge").length > 0}
                aria-describedby="evaluation-judge-error"
              >
                <SelectValue placeholder="Select a judge" />
              </SelectTrigger>
              <SelectContent>
                {Array.from(
                  Map.groupBy(models, (item) => item.group),
                  ([group, items]) => (
                    <SelectGroup key={group}>
                      <SelectLabel>{group}</SelectLabel>
                      {items.map((item) => (
                        <SelectItem value={item.key} key={item.key}>
                          <ProviderIcons
                            className="size-4 shrink-0"
                            providers={brands(item.model)}
                          />
                          {item.model.label}
                        </SelectItem>
                      ))}
                    </SelectGroup>
                  )
                )}
              </SelectContent>
            </Select>
            <FieldDescription>Use your strongest model.</FieldDescription>
            <FieldError errors={errorsFor("judge")} id="evaluation-judge-error" />
          </Field>
          {retry ? null : (
            <>
              <Field data-invalid={errorsFor("concurrency").length > 0}>
                <div className="flex items-center justify-between gap-2">
                  <FieldLabel
                    id="evaluation-concurrency-label"
                    htmlFor="evaluation-concurrency"
                    required
                  >
                    <Layers className="size-4 text-muted-foreground" />
                    Parallel runs
                  </FieldLabel>
                  <output className="text-sm text-muted-foreground tabular-nums">
                    {concurrency}
                  </output>
                </div>
                <SliderDetents
                  id="evaluation-concurrency"
                  detents={[1, 2, 3, 4, 5]}
                  aria-labelledby="evaluation-concurrency-label"
                  min={1}
                  max={5}
                  step={1}
                  value={concurrency}
                  onValueChange={(value) => {
                    setConcurrency(value)
                    clearErrors("concurrency")
                  }}
                  aria-invalid={errorsFor("concurrency").length > 0}
                />
                <FieldError errors={errorsFor("concurrency")} />
                {concurrency > 1 ? (
                  <Alert variant="warning">
                    <CircleAlert />
                    <AlertDescription>
                      Parallel runs can modify the same files or services and affect judging.
                    </AlertDescription>
                  </Alert>
                ) : null}
              </Field>
              <TimeoutField
                ref={timeout}
                id="evaluation-timeout"
                defaultValue={900}
                onChange={() => clearErrors("timeout_seconds")}
                errors={errorsFor("timeout_seconds")}
              />
              <WorkflowInputsFields control={inputsForm.control} contract={contract} />
            </>
          )}
          <Field>
            <FieldLabel htmlFor="evaluation-judge-instructions">
              Additional judge instructions
            </FieldLabel>
            <Textarea
              id="evaluation-judge-instructions"
              value={instructions}
              onChange={(event) => setInstructions(event.target.value)}
              rows={4}
              placeholder="Add judging instructions or describe the expected output..."
            />
          </Field>
          {failure ? (
            <Alert variant="destructive">
              <CircleAlert />
              <AlertDescription className="whitespace-pre-line">{failure}</AlertDescription>
            </Alert>
          ) : null}
        </FieldGroup>
      </SheetBody>
      <SheetFooter>
        <p className="text-xs text-muted-foreground">
          {retry
            ? "Uses saved transcripts. Workflows will not run again."
            : "Runs can change shared files and services."}
        </p>
        <LoadingButton pending={pending} type="submit">
          <Play />
          {retry ? "Judge executions" : "Run evaluation"}
        </LoadingButton>
      </SheetFooter>
    </form>
  )
}
