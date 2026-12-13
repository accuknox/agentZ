"use client"

import { useSearchParams } from "next/navigation"
import { queryOptions, useQuery } from "@tanstack/react-query"
import { createColumnHelper, useTable } from "@tanstack/react-table"
import {
  BrickWallShield,
  MessagesSquare,
  MessageSquareText,
  Regex,
  ScrollText,
  Wrench,
} from "lucide-react"
import type {
  GuardrailEvent,
  GuardrailEventSources,
  ListGuardrailEventsResponse,
} from "@/lib/gateway/client"
import { getGuardrailEvent } from "@/lib/gateway/client"
import { getGuardrailEventOptions } from "@/lib/gateway/client/@tanstack/react-query.gen"
import { getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import {
  AdminDataGrid,
  adminTableFeatures,
  type AdminTableFeatures,
} from "@/components/admin-data-grid"
import { LensSourceIcon } from "@/components/lens-source-options"
import { AgentIcon } from "@/components/agent-readiness"
import { AdministrationState } from "@/components/administration"
import { TokenTablePagination } from "@/components/table-pagination"
import { Badge } from "@/components/ui/badge"
import { Sheet, SheetContent, SheetHeader, SheetTitle } from "@/components/ui/sheet"
import { useLocalTime } from "@/features/preferences/use-local-time"

import dynamic from "next/dynamic"
import { Skeleton } from "@/components/ui/skeleton"
import { Separator } from "@/components/ui/separator"
import { contentScopes, detectorProviders, detectors, verdicts } from "./event-shared"
import { GuardrailProviderIcon } from "./provider-shared"

function GuardrailEventSkeleton() {
  return (
    <div
      role="status"
      aria-label="Loading evaluation"
      className="flex min-h-0 flex-1 flex-col overflow-y-auto"
    >
      <section className="flex flex-col gap-5 px-5 py-6 sm:px-7 sm:py-7">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <Skeleton className="h-5 w-20 rounded-full" />
          <Skeleton className="h-4 w-32" />
        </div>
        <div className="flex flex-col gap-2">
          <Skeleton className="h-[1.875rem] w-64 max-w-full" />
          <Skeleton className="h-5 w-44" />
        </div>
        <Skeleton className="h-5 w-72 max-w-full" />
      </section>
      <Separator />
      <section className="grid gap-6 px-5 py-5 sm:grid-cols-2 sm:px-7 lg:grid-cols-4">
        {[0, 1, 2, 3].map((index) => (
          <div key={index} className="flex min-w-0 flex-col gap-2">
            <Skeleton className="h-4 w-16" />
            <div className="flex h-5 items-center gap-2">
              <Skeleton className="size-4" />
              <Skeleton className="h-4 w-24" />
            </div>
            {index === 0 ? <Skeleton className="h-4 w-28" /> : null}
          </div>
        ))}
      </section>
      <Separator />
      <section className="flex flex-col gap-5 px-5 py-6 sm:px-7">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <Skeleton className="h-5 w-28" />
          <Skeleton className="h-5 w-24" />
        </div>
        <div className="flex flex-col gap-3">
          <Skeleton className="h-[calc(6lh+2rem)] max-h-64 text-xs leading-relaxed" />
          <Skeleton className="h-4 w-32" />
        </div>
        <Skeleton className="h-4 w-44" />
      </section>
    </div>
  )
}

const GuardrailEventDetail = dynamic(
  () => import("./guardrail-event-detail").then((m) => m.GuardrailEventDetail),
  { loading: GuardrailEventSkeleton }
)
const column = createColumnHelper<AdminTableFeatures, GuardrailEvent>()

type GuardrailEventsProps = {
  basePath: `/orgs/${string}/guardrails`
  page?: { apps: GuardrailEventSources["apps"]; data: ListGuardrailEventsResponse }
  workspaceId?: string
}

/** Without a page, the grid holds its loading layout. */
export function GuardrailEvents({ basePath, page, workspaceId }: GuardrailEventsProps) {
  "use no memo"
  const localTime = useLocalTime()
  const events = page?.data.events ?? []
  const searchParams = useSearchParams()
  const eventId = searchParams.get("event") ?? ""
  const options = {
    path: { eventId },
    headers: workspaceId ? { "X-AgentZ-Workspace-ID": workspaceId } : undefined,
  }
  const detail = useQuery(
    queryOptions({
      ...getGuardrailEventOptions(options),
      enabled: page !== undefined && eventId !== "",
      placeholderData: events.find((event) => event.id === eventId),
      staleTime: Infinity,
      retry: false,
      queryFn: async ({ signal }) => {
        const result = await getGuardrailEvent({
          ...options,
          signal,
          baseUrl: await getGatewayBaseURL(),
          throwOnError: true,
        })
        return result.data
      },
    })
  )

  function selectEvent(id?: string) {
    const url = new URL(window.location.href)
    if (id) url.searchParams.set("event", id)
    else url.searchParams.delete("event")
    if (id) window.history.pushState(null, "", url)
    else window.history.replaceState(null, "", url)
  }

  const table = useTable({
    data: events,
    features: adminTableFeatures,
    columns: column.columns([
      column.accessor("occurred_at", {
        header: "Time",
        cell: ({ row, getValue }) => (
          <button
            className="text-left hover:underline"
            onClick={(event) => {
              event.stopPropagation()
              selectEvent(row.original.id)
            }}
          >
            {localTime(getValue()).format("lll")}
          </button>
        ),
      }),
      column.display({
        id: "outcome",
        header: "Outcome",
        cell: ({ row }) => {
          const verdict = verdicts[row.original.evaluation.action]
          const failed = row.original.evaluation.context?.reason === "checker_error"
          return (
            <Badge variant={failed ? "warning" : verdict.variant}>
              <verdict.icon data-icon="inline-start" />
              {failed && row.original.evaluation.action === "reject"
                ? "Fail closed"
                : verdict.label}
            </Badge>
          )
        },
      }),
      column.display({
        id: "check",
        header: "Check",
        cell: ({ row }) => {
          const { context, guard } = row.original.evaluation
          const provider = detectorProviders[guard]
          const Icon = guard === "regex" ? Regex : BrickWallShield
          return (
            <div className="flex min-w-0 items-center gap-2">
              {provider ? (
                <GuardrailProviderIcon provider={provider} />
              ) : (
                <Icon aria-hidden className="size-4 shrink-0 text-muted-foreground" />
              )}
              <div className="flex min-w-0 flex-col gap-0.5">
                <span className="truncate font-medium">
                  {context?.checkName || detectors[guard] || "Guardrail check"}
                </span>
                <span className="truncate text-xs text-muted-foreground">
                  {context?.policyName}
                </span>
              </div>
            </div>
          )
        },
      }),
      column.display({
        id: "content",
        header: "Content",
        cell: ({ row }) => {
          const { context, phase } = row.original.evaluation
          const scope =
            context?.matchedScope ?? (context?.scopes.length === 1 ? context.scopes[0] : undefined)
          let Icon = phase === "response" ? MessageSquareText : MessagesSquare
          let label = phase === "response" ? "Model response" : "Model request"
          if (scope) label = contentScopes[scope]
          if (scope === "instructions") Icon = ScrollText
          if (scope === "toolArguments" || scope === "toolResults") Icon = Wrench
          if (scope === "conversation")
            label = phase === "response" ? "Assistant response" : "Chat messages"
          return (
            <div className="flex min-w-0 items-center gap-2">
              <Icon aria-hidden className="size-4 shrink-0 text-muted-foreground" />
              <span className="truncate">{label}</span>
            </div>
          )
        },
      }),
      column.display({
        id: "subject",
        header: "Source",
        cell: ({ row }) => {
          const event = row.original
          const kind = event.agent_name
            ? "agent"
            : (page?.apps.find((app) => app.client_id === event.client_id)?.agent_kind ?? "app")
          return (
            <div className="flex min-w-0 items-center gap-2">
              {event.agent_name ? (
                <AgentIcon name={event.agent_name} workspaceId={event.workspace_id} />
              ) : (
                <LensSourceIcon kind={kind} />
              )}
              <span className="truncate">
                {event.agent_name || event.subject_name || event.client_id || "Unknown source"}
              </span>
            </div>
          )
        },
      }),
    ]),
  })

  return (
    <>
      <AdminDataGrid
        ariaLabel="Guardrail interventions"
        table={table}
        rows={events}
        loading={!page}
        emptyState={
          <AdministrationState
            kind="empty"
            title="No guardrail interventions in this range"
            description="Blocks, masks, audit findings, and guardrail failures appear here."
          />
        }
        layout={{
          occurred_at: { minWidth: 180 },
          outcome: { minWidth: 150 },
          check: { minWidth: 200, hiddenBelow: "@xl" },
          content: { minWidth: 160, hiddenBelow: "@4xl" },
          subject: { minWidth: 160, hiddenBelow: "@3xl" },
        }}
        onRowActivate={(event) => selectEvent(event.id)}
        rowAriaLabel={(event) =>
          `Inspect ${event.evaluation.context?.checkName || "guardrail evaluation"} from ${localTime(event.occurred_at).format("lll")}`
        }
        pagination={
          page ? (
            <TokenTablePagination
              nextPageToken={page.data.next_cursor ?? ""}
              pageTokenKey="cursor"
            />
          ) : undefined
        }
      />
      <Sheet
        open={eventId !== ""}
        onOpenChange={(open) => {
          if (!open) selectEvent()
        }}
      >
        <SheetContent
          size="full"
          aria-describedby={undefined}
          className="gap-0 overflow-hidden sm:w-[min(880px,90vw)]"
        >
          <SheetHeader>
            <SheetTitle>Guardrail evaluation</SheetTitle>
          </SheetHeader>
          {!page || detail.isPending ? <GuardrailEventSkeleton /> : null}
          {page && detail.error ? (
            <AdministrationState
              kind="failed"
              title="Event unavailable"
              description={detail.error.message}
            />
          ) : null}
          {page && detail.data ? (
            <GuardrailEventDetail
              key={detail.data.id}
              event={detail.data}
              basePath={basePath}
              workspaceId={workspaceId}
            />
          ) : null}
        </SheetContent>
      </Sheet>
    </>
  )
}
