"use client"

import dynamic from "next/dynamic"
import { HoldToConfirm } from "@/components/interior/hold-to-confirm"
import { Suspense, useId, useLayoutEffect, useRef, useState } from "react"
import { queryOptions, useQuery, useQueryClient } from "@tanstack/react-query"
import {
  AgentStatusGlyph,
  WakeButton,
  useAgentReadinessState,
  useWakeAgent,
} from "@/components/agent-readiness"
import { Layers, Scale, CalendarClock, CircleAlert, Plus, RefreshCw, Trash2 } from "lucide-react"
import {
  deleteWorkflowEvaluation,
  type EvaluationModel,
  type Workflow,
  type WorkflowEvaluationState,
  type WorkflowEvaluationSummary,
} from "@/lib/gateway/client"
import {
  listAgentModelCatalogOptions,
  listWorkflowEvaluationsOptions,
  getWorkflowEvaluationOptions,
  getWorkflowEvaluationQueryKey,
} from "@/lib/gateway/client/@tanstack/react-query.gen"
import { createAgentOpencodeClient } from "@/lib/opencode/client"
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
  DialogDescription,
  DialogFooter,
} from "@/components/ui/dialog"
import { FeatureButton } from "@/components/cluster-features"
import { Button } from "@/components/ui/button"
import { Status, statuses } from "@/components/status"
import { Field, FieldLabel, FieldDescription, FieldGroup } from "@/components/ui/field"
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
  SheetHeader,
  SheetTitle,
  SheetDescription,
  SheetFooter,
} from "@/components/ui/sheet"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Skeleton } from "@/components/ui/skeleton"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { dayjs } from "@/lib/format"
import { AdministrationState } from "@/components/administration"
import { InputsSkeleton, TimeoutSkeleton } from "../form-skeleton"
import { Results, ResultsSkeleton } from "./results"

const EvaluationForm = dynamic(() => import("./evaluation-form").then((m) => m.EvaluationForm))

const unfinished: WorkflowEvaluationState[] = ["queued", "running"]

function EvaluationFormSkeleton({ retrying = false }: { retrying?: boolean }) {
  return (
    <div
      role="status"
      aria-label="Loading models"
      className="flex min-h-0 flex-1 flex-col motion-reduce:**:data-[slot=skeleton]:animate-none"
    >
      <SheetBody aria-hidden>
        <FieldGroup>
          {retrying ? null : (
            <Field>
              <FieldLabel required>Models</FieldLabel>
              <Skeleton className="h-8 w-full rounded-lg" />
            </Field>
          )}
          <Field>
            <FieldLabel required>
              <Scale className="size-4 text-muted-foreground" />
              Judge
            </FieldLabel>
            <Skeleton className="h-8 w-full rounded-lg" />
            <FieldDescription>Use your strongest model.</FieldDescription>
          </Field>
          {retrying ? null : (
            <>
              <Field>
                <div className="flex items-center justify-between gap-2">
                  <FieldLabel required>
                    <Layers className="size-4 text-muted-foreground" />
                    Parallel runs
                  </FieldLabel>
                  <Skeleton className="h-4 w-3" />
                </div>
                <div className="flex h-9 items-center pb-2">
                  <Skeleton className="h-2.5 w-full" />
                </div>
              </Field>
              <TimeoutSkeleton />
              <InputsSkeleton />
            </>
          )}
          <Field>
            <FieldLabel>Additional judge instructions</FieldLabel>
            <Skeleton className="h-[114px] w-full rounded-lg md:h-[98px]" />
          </Field>
        </FieldGroup>
      </SheetBody>
      <SheetFooter aria-hidden>
        <Skeleton className="h-4 w-64 max-w-full" />
        <Skeleton className="h-8 w-full rounded-lg" />
      </SheetFooter>
    </div>
  )
}

export function EvaluationsSkeleton() {
  return (
    <>
      <div
        aria-hidden
        className="flex flex-wrap items-center gap-2 px-4 pt-4 pb-1 motion-reduce:**:data-[slot=skeleton]:animate-none sm:px-6"
      >
        <Skeleton className="h-11 w-full min-w-0 sm:h-8 sm:w-[28rem]" />
        <Skeleton className="h-4 w-20" />
        <div className="ml-auto flex items-center gap-2">
          <Skeleton className="h-7 w-18.5" />
          <Skeleton className="h-7 w-28" />
          <Skeleton className="h-7 w-32" />
        </div>
      </div>
      <ResultsSkeleton />
    </>
  )
}

export function Evaluations({
  workflow,
  workspaceId,
}: {
  workflow: Workflow
  workspaceId: string
}) {
  const queryClient = useQueryClient()
  const pickerLabelId = useId()
  const [selected, setSelected] = useState<string>()
  const [pickerOpen, setPickerOpen] = useState(false)
  const [hint, setHint] = useState<string>()
  const [sheet, setSheet] = useState<"create" | "judge">()
  const [deleting, setDeleting] = useState<string>()
  const [actionPending, setActionPending] = useState(false)
  const [actionError, setActionError] = useState<string>()
  const headers = { "X-AgentZ-Workspace-ID": workspaceId }
  const agentName = workflow.agent_name
  const sheetOpen = sheet !== undefined
  const retrying = sheet === "judge"
  // Its models come from the Agent, so opening the sheet wakes it.
  const readiness = useAgentReadinessState(agentName, workspaceId, { watch: sheetOpen })
  const { wake, pending: wakePending } = useWakeAgent(workspaceId, agentName)
  const openSheet = (mode: NonNullable<typeof sheet>) => {
    wake()
    setSheet(mode)
  }
  const branding = useQuery({
    ...listAgentModelCatalogOptions({ headers, path: { agentName } }),
    staleTime: 60_000,
  })
  const brandsByModel = new Map(
    branding.data?.map((item) => [
      JSON.stringify([item.provider_id, item.model_id]),
      item.providers,
    ])
  )
  const brands = (model: EvaluationModel) =>
    brandsByModel.get(JSON.stringify([model.provider_id, model.model_id])) ?? []
  const path = { agentName, workflowName: workflow.workflow_name }
  const historyOptions = listWorkflowEvaluationsOptions({ headers, path })
  const history = useQuery({
    ...historyOptions,
    refetchInterval: (query) =>
      query.state.data?.some((item) => unfinished.includes(item.state)) ? 5000 : false,
  })
  const selectedEvaluation = history.data?.find((item) => item.id === selected) ?? history.data?.[0]
  const id = selectedEvaluation?.id
  const detail = useQuery({
    ...getWorkflowEvaluationOptions({ headers, path: { ...path, evaluationId: id ?? "" } }),
    enabled: !!id,
    refetchInterval: (query) =>
      query.state.data && unfinished.includes(query.state.data.state) ? 2000 : false,
  })
  const evaluation = detail.data
  const catalog = useQuery(
    queryOptions({
      queryKey: ["evaluation-models", workspaceId, agentName],
      enabled: sheetOpen && readiness.kind === "idle",
      staleTime: 60_000,
      queryFn: async () => {
        const client = await createAgentOpencodeClient(agentName, workspaceId)
        const [models, providers] = await Promise.all([client.model.list(), client.provider.list()])
        const names = new Map(providers.data.map((provider) => [provider.id, provider.name]))
        return models.data
          .filter((model) => model.capabilities.tools)
          .flatMap((model) => {
            const base: EvaluationModel = {
              provider_id: model.providerID,
              model_id: model.id,
              label: model.name,
            }
            return [
              base,
              ...model.variants.map((variant) => ({
                ...base,
                variant: variant.id,
                label: `${model.name} · ${variant.id}`,
              })),
            ].map((item) => ({
              model: item,
              group: names.get(model.providerID) ?? model.providerID,
              key: JSON.stringify([item.provider_id, item.model_id, item.variant]),
            }))
          })
      },
    })
  )

  async function remove() {
    if (!deleting) return
    setActionPending(true)
    setActionError(undefined)
    try {
      const { error } = await deleteWorkflowEvaluation({
        headers,
        path: { ...path, evaluationId: deleting },
      })
      if (error) {
        setActionError(error.message)
        return
      }
      const queryKey = getWorkflowEvaluationQueryKey({
        headers,
        path: { ...path, evaluationId: deleting },
      })
      // Stop older responses from restoring the removed evaluation or evidence.
      await Promise.all([
        queryClient.cancelQueries({ queryKey: historyOptions.queryKey }),
        queryClient.cancelQueries({ queryKey }),
      ])
      queryClient.setQueryData(historyOptions.queryKey, (items) =>
        items?.filter((item) => item.id !== deleting)
      )
      queryClient.removeQueries({ queryKey })
      setSelected(undefined)
      setDeleting(undefined)
      void queryClient.invalidateQueries({ queryKey: historyOptions.queryKey })
    } catch {
      setActionError("Could not delete the evaluation. Try again.")
    } finally {
      setActionPending(false)
    }
  }

  let picker = <span className="text-sm font-medium">Evaluations</span>
  if (history.isPending) {
    picker = <Skeleton className="h-11 w-full min-w-0 sm:h-8 sm:w-[28rem]" />
  } else if (history.data?.length) {
    picker = (
      <Select
        value={id}
        onValueChange={setSelected}
        open={pickerOpen}
        onOpenChange={(open) => {
          setPickerOpen(open)
          setHint(undefined)
        }}
      >
        <SelectTrigger
          aria-labelledby={pickerLabelId}
          className="w-full min-w-0 rounded-md data-[size=default]:h-11 *:data-[slot=select-value]:min-w-0 *:data-[slot=select-value]:flex-1 sm:w-[28rem] sm:data-[size=default]:h-8"
        >
          <SelectValue id={pickerLabelId} placeholder="Evaluation">
            <span className="sr-only">Evaluation: </span>
            {selectedEvaluation ? <EvaluationLabel evaluation={selectedEvaluation} /> : null}
          </SelectValue>
        </SelectTrigger>
        <SelectContent
          position="popper"
          align="start"
          collisionPadding={16}
          className="w-[min(40rem,calc(100vw-2rem))] max-w-(--radix-select-content-available-width)"
        >
          <SelectGroup>
            {history.data.map((item) => {
              const label = `${dayjs(item.created_at).format("MMM D, h:mm A")} · ${
                item.executions.map(({ model }) => model.label || model.model_id).join(", ") ||
                "No models"
              }`
              return (
                <Tooltip
                  key={item.id}
                  delayDuration={500}
                  open={hint === item.id}
                  onOpenChange={(open) => setHint(open ? item.id : undefined)}
                >
                  <SelectItem
                    value={item.id}
                    textValue={label}
                    className="min-h-11 py-2 *:last:min-w-0 *:last:flex-1 sm:min-h-8 sm:py-1.5"
                    onFocus={(event) => {
                      if (event.currentTarget.matches(":focus-visible")) setHint(item.id)
                    }}
                    onBlur={() => setHint(undefined)}
                  >
                    <TooltipTrigger asChild>
                      <span className="flex min-w-0 flex-1">
                        <EvaluationLabel evaluation={item} />
                      </span>
                    </TooltipTrigger>
                  </SelectItem>
                  <TooltipContent
                    className="max-w-[min(32rem,calc(100vw-2rem))] wrap-anywhere whitespace-normal"
                    onEscapeKeyDown={() => setPickerOpen(false)}
                  >
                    {label}
                  </TooltipContent>
                </Tooltip>
              )
            })}
          </SelectGroup>
        </SelectContent>
      </Select>
    )
  }
  let body = null
  if (history.isPending || (id && detail.isPending)) {
    body = <ResultsSkeleton rows={selectedEvaluation?.executions.length} />
  } else if (evaluation) {
    body = (
      <Results
        key={evaluation.id}
        evaluation={evaluation}
        workspaceId={workspaceId}
        brands={brands}
      />
    )
  } else if (!history.error && !detail.error) {
    body = (
      <AdministrationState
        kind="empty"
        title="No evaluations yet"
        description="Compare how models run this workflow with New evaluation."
      />
    )
  }
  let sheetBody
  if (catalog.isPending || readiness.kind !== "idle") {
    sheetBody = <EvaluationFormSkeleton retrying={retrying} />
  } else if (catalog.error) {
    sheetBody = (
      <Alert variant="destructive" className="mx-4 w-auto">
        <CircleAlert />
        <AlertDescription>Could not load models.</AlertDescription>
        <Button variant="outline" onClick={() => void catalog.refetch()}>
          Retry
        </Button>
      </Alert>
    )
  } else if (!catalog.data.length) {
    sheetBody = (
      <p className="p-4 text-sm text-muted-foreground">No models available for this agent.</p>
    )
  } else {
    sheetBody = (
      <EvaluationForm
        key={retrying ? `judge-${id}` : "new"}
        workflow={workflow}
        models={catalog.data}
        brands={brands}
        workspaceId={workspaceId}
        retry={retrying ? evaluation : undefined}
        onComplete={async (result) => {
          setSheet(undefined)
          setSelected(result.id)
          queryClient.setQueryData(
            getWorkflowEvaluationQueryKey({ headers, path: { ...path, evaluationId: result.id } }),
            result
          )
          await queryClient.invalidateQueries({ queryKey: historyOptions.queryKey })
        }}
      />
    )
  }
  // The listed summary holds the toolbar in place while the selected evaluation's details load.
  const shown = evaluation ?? selectedEvaluation

  return (
    <>
      <div className="flex flex-wrap items-center gap-2 px-4 pt-4 pb-1 sm:px-6">
        {picker}
        {history.isPending ? (
          <Skeleton className="h-4 w-20" />
        ) : shown ? (
          <Status {...statuses.evaluation[shown.state]} />
        ) : null}
        <div className="ml-auto flex items-center gap-2">
          {history.isPending ? (
            <Skeleton className="h-7 w-18.5" />
          ) : shown ? (
            <Button
              variant="destructive"
              size="sm"
              onClick={() => {
                setActionError(undefined)
                setDeleting(shown.id)
              }}
            >
              <Trash2 />
              Delete
            </Button>
          ) : null}
          {shown?.state === "completed" ? (
            <FeatureButton
              requires="Evaluations"
              size="sm"
              variant="outline"
              disabled={!evaluation}
              onClick={() => openSheet("judge")}
            >
              <RefreshCw />
              Judge again
            </FeatureButton>
          ) : null}
          <FeatureButton requires="Evaluations" size="sm" onClick={() => openSheet("create")}>
            <Plus />
            New evaluation
          </FeatureButton>
        </div>
      </div>
      {history.error || detail.error || (actionError && !deleting) ? (
        <Alert variant="destructive" className="m-4 w-auto">
          <CircleAlert />
          <AlertDescription>{actionError ?? "Could not load evaluations."}</AlertDescription>
          <Button
            variant="outline"
            size="sm"
            onClick={() => {
              void history.refetch()
              void detail.refetch()
              setActionError(undefined)
            }}
          >
            Retry
          </Button>
        </Alert>
      ) : null}
      {body}
      <Dialog
        open={!!deleting}
        onOpenChange={(open) => {
          if (!open && !actionPending) {
            setDeleting(undefined)
            setActionError(undefined)
          }
        }}
      >
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Delete evaluation?</DialogTitle>
            <DialogDescription>
              This permanently removes the results and workflow runs, and stops any unfinished work.
              This cannot be undone.
            </DialogDescription>
          </DialogHeader>
          {actionError ? (
            <Alert variant="destructive">
              <CircleAlert />
              <AlertDescription>{actionError}</AlertDescription>
            </Alert>
          ) : null}
          <DialogFooter>
            <Button
              variant="outline"
              disabled={actionPending}
              onClick={() => {
                setDeleting(undefined)
                setActionError(undefined)
              }}
            >
              Keep evaluation
            </Button>
            <HoldToConfirm
              pending={actionPending}
              pendingLabel="Deleting..."
              variant="destructive"
              onConfirm={remove}
            >
              <Trash2 />
              Hold to delete evaluation
            </HoldToConfirm>
          </DialogFooter>
        </DialogContent>
      </Dialog>
      <Sheet
        open={sheetOpen}
        onOpenChange={(open) => {
          if (!open) setSheet(undefined)
        }}
      >
        <SheetContent className="flex w-full flex-col sm:max-w-xl">
          <SheetHeader>
            <SheetTitle>{retrying ? "Judge again" : "New evaluation"}</SheetTitle>
            <SheetDescription>{workflow.title}</SheetDescription>
          </SheetHeader>
          {readiness.kind !== "idle" && readiness.kind !== "unknown" ? (
            <p role="status" className="flex items-center gap-2 px-4 text-sm text-muted-foreground">
              <span aria-hidden="true">
                <AgentStatusGlyph readiness={readiness} />
              </span>
              {readiness.kind === "failed" ? (
                <>
                  {agentName} couldn&apos;t wake up.
                  <WakeButton pending={wakePending} onClick={wake} />
                </>
              ) : (
                `Models load when ${agentName} is awake.`
              )}
            </p>
          ) : null}
          <Suspense fallback={<EvaluationFormSkeleton retrying={retrying} />}>{sheetBody}</Suspense>
        </SheetContent>
      </Sheet>
    </>
  )
}

function EvaluationLabel({ evaluation }: { evaluation: WorkflowEvaluationSummary }) {
  const ref = useRef<HTMLSpanElement>(null)
  const [count, setCount] = useState(1)
  const date = dayjs(evaluation.created_at).format("MMM D, h:mm A")
  const names = evaluation.executions.map(({ model }) => model.label || model.model_id)

  useLayoutEffect(() => {
    const node = ref.current
    if (!node) return
    const candidates = Array.from(node.querySelectorAll<HTMLSpanElement>("[data-fit]"))
    const observer = new ResizeObserver(() => {
      const width = node.getBoundingClientRect().width
      const last = candidates.findLastIndex(
        (candidate) => candidate.getBoundingClientRect().width <= width
      )
      setCount(Math.max(1, last + 1))
    })
    // Observe the text too so fitting stays correct after fonts load.
    observer.observe(node)
    candidates.forEach((candidate) => observer.observe(candidate))
    return () => observer.disconnect()
  }, [evaluation.executions])

  const remaining = Math.max(0, names.length - count)
  return (
    <span className="flex w-full min-w-0 items-center gap-1.5 whitespace-nowrap">
      <span className="sr-only">
        {date} · {names.join(", ") || "No models"}
      </span>
      <CalendarClock aria-hidden className="shrink-0 text-muted-foreground" />
      <span aria-hidden className="shrink-0 text-muted-foreground">
        {date}
      </span>
      <span aria-hidden className="shrink-0 text-muted-foreground">
        ·
      </span>
      <span ref={ref} aria-hidden className="relative flex min-w-0 flex-1 overflow-hidden">
        <span className="truncate">{names.slice(0, count).join(", ") || "No models"}</span>
        {remaining > 0 ? (
          <span className="shrink-0 text-muted-foreground">, ... +{remaining}</span>
        ) : null}
        <span className="pointer-events-none invisible absolute top-0 left-0 flex flex-col items-start">
          {names.map((_, index) => (
            <span key={index} data-fit className="w-max">
              {names.slice(0, index + 1).join(", ")}
              {index < names.length - 1 ? `, ... +${names.length - index - 1}` : ""}
            </span>
          ))}
        </span>
      </span>
    </span>
  )
}
