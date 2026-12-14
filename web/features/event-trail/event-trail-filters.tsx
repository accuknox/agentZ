"use client"

import * as React from "react"
import { useRouter } from "@bprogress/next/app"
import { ChevronDown, FunnelPlus, X } from "lucide-react"
import { usePathname, useSearchParams } from "next/navigation"
import { Button } from "@/components/ui/button"
import { ButtonGroup, ButtonGroupText } from "@/components/ui/button-group"
import { DateRangePicker } from "@/components/ui/calendar"
import { Avatar, AvatarFallback, AvatarImage } from "@/components/ui/avatar"
import {
  DropdownMenu,
  DropdownMenuCheckboxItem,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import type {
  EventTrailFilter,
  EventTrailFilterField,
  EventTrailFilters as EventTrailFilterOptions,
} from "@/lib/gateway/client"
import { useLocalTime } from "@/features/preferences/use-local-time"
import { dayjs } from "@/lib/format"
import { targetLabels } from "./event-trail-event"

type FilterField = { label: string } & (
  { kind: "date" } | { kind: "options"; options: { label: string; value: string }[] }
)

export function EventTrailFilters({
  actorImages = {},
  filters,
  options = { actors: [], categories: [], workspaces: [], target_types: [] },
  hideWorkspace,
}: {
  actorImages?: Record<string, string>
  filters: EventTrailFilter[]
  options?: EventTrailFilterOptions
  hideWorkspace?: boolean
}) {
  const localTime = useLocalTime()
  const router = useRouter()
  const pathname = usePathname()
  const searchParams = useSearchParams()
  const [pending, startTransition] = React.useTransition()
  const [current, setCurrent] = React.useOptimistic(filters)
  const [activeField, setActiveField] = React.useState<EventTrailFilterField>()
  const [editorOpen, setEditorOpen] = React.useState(false)

  const fieldByName = {
    actor_type: {
      kind: "options",
      label: "Actor type",
      options: [
        { label: "User", value: "user" },
        { label: "API key", value: "api_key" },
        { label: "System", value: "system" },
      ],
    },
    actor_id: {
      kind: "options",
      label: "Actor",
      options: options.actors.flatMap((actor) =>
        actor.id
          ? [
              {
                label: actor.name ?? actor.email ?? actor.id,
                value: actor.id,
              },
            ]
          : []
      ),
    },
    category: {
      kind: "options",
      label: "Category",
      options: options.categories.map((category) => ({
        label: category === "guardrail_connection" ? "Guardrail provider" : category,
        value: category,
      })),
    },
    workspace_id: {
      kind: "options",
      label: "Workspace",
      options: options.workspaces.map((workspace) => ({
        label: workspace.name ?? workspace.slug ?? workspace.id,
        value: workspace.id,
      })),
    },
    target_type: {
      kind: "options",
      label: "Resource type",
      options: options.target_types.map((type) => ({
        label: targetLabels[type] ?? type,
        value: type,
      })),
    },
    result: {
      kind: "options",
      label: "Result",
      options: [
        { label: "Succeeded", value: "succeeded" },
        { label: "Denied", value: "denied" },
        { label: "Failed", value: "failed" },
      ],
    },
    created_at: { kind: "date", label: "Created at" },
  } satisfies Record<EventTrailFilterField, FilterField>
  const fieldNames: EventTrailFilterField[] = [
    "actor_type",
    "actor_id",
    "category",
    "workspace_id",
    "target_type",
    "result",
    "created_at",
  ]

  function setFilter(field: EventTrailFilterField, values: string[]) {
    const next = current.slice()
    const index = next.findIndex((filter) => filter.field === field)
    if (!values.length && index !== -1) {
      next.splice(index, 1)
    } else if (index === -1) {
      next.push({ field, values })
    } else {
      next[index] = { field, values }
    }
    const params = new URLSearchParams(searchParams)
    params.delete("page_token")
    params.delete("token_stack")
    if (next.length) {
      params.set("filters", JSON.stringify(next))
    } else {
      params.delete("filters")
    }
    startTransition(() => {
      setCurrent(next)
      const query = params.toString()
      router.replace(query ? `${pathname}?${query}` : pathname)
    })
  }

  const visibleFilters =
    activeField && !current.some((filter) => filter.field === activeField)
      ? [...current, { field: activeField, values: [] }]
      : current
  const availableFields = fieldNames.filter(
    (field) =>
      (!hideWorkspace || field !== "workspace_id") &&
      !current.some((filter) => filter.field === field) &&
      (fieldByName[field].kind === "date" || fieldByName[field].options.length > 0)
  )

  return (
    <div
      aria-busy={pending}
      aria-label="Event trail filters"
      className="mt-4 flex min-h-12 flex-wrap items-center gap-1.5 border-b px-4 py-2 aria-busy:cursor-progress md:px-6"
    >
      {visibleFilters.map((filter) => {
        const field = fieldByName[filter.field]

        if (field.kind === "date") {
          const range = filter.values.length
            ? {
                from: dayjs(filter.values[0]).toDate(),
                to: dayjs(filter.values[1]).toDate(),
              }
            : undefined
          const label = range
            ? `${field.label}: ${localTime(range.from).format("MMM D, YYYY")} to ${localTime(range.to).format("MMM D, YYYY")}`
            : `${field.label}: Select range`

          return (
            <DateRangePicker
              className="max-w-72"
              key={filter.field}
              label={label}
              onOpenChange={(open) => {
                if (!open) setActiveField(undefined)
              }}
              onSelect={(nextRange) => {
                setFilter(filter.field, [
                  dayjs(nextRange.from).toISOString(),
                  dayjs(nextRange.to).toISOString(),
                ])
                setActiveField(undefined)
              }}
              range={range}
              size="sm"
            />
          )
        }

        if (filter.field === activeField) {
          return (
            <ButtonGroup key={filter.field}>
              <ButtonGroupText className="h-7 border-primary/20 bg-primary/5 text-xs text-primary">
                {field.label}
              </ButtonGroupText>
              <DropdownMenu
                open={editorOpen}
                onOpenChange={(open) => {
                  setEditorOpen(open)
                  if (!open) setActiveField(undefined)
                }}
              >
                <DropdownMenuTrigger asChild>
                  <Button
                    className="min-w-32 justify-between border-primary/20 bg-primary/5 font-normal hover:bg-primary/10"
                    size="sm"
                    variant="outline"
                  >
                    {filter.values.length ? `${filter.values.length} selected` : "Select values"}
                    <ChevronDown data-icon="inline-end" />
                  </Button>
                </DropdownMenuTrigger>
                <DropdownMenuContent className="min-w-56">
                  {field.options.map((option) => (
                    <DropdownMenuCheckboxItem
                      checked={filter.values.includes(option.value)}
                      key={option.value}
                      onCheckedChange={(checked) =>
                        setFilter(
                          filter.field,
                          checked
                            ? [...filter.values, option.value]
                            : filter.values.filter((value) => value !== option.value)
                        )
                      }
                    >
                      {filter.field === "actor_id" ? (
                        <Avatar size="sm">
                          <AvatarImage alt={option.label} src={actorImages[option.value]} />
                          <AvatarFallback>{option.label.slice(0, 1).toUpperCase()}</AvatarFallback>
                        </Avatar>
                      ) : null}
                      {option.label}
                    </DropdownMenuCheckboxItem>
                  ))}
                </DropdownMenuContent>
              </DropdownMenu>
            </ButtonGroup>
          )
        }

        const value =
          filter.values.length === 1
            ? (field.options.find((option) => option.value === filter.values[0])?.label ??
              filter.values[0])
            : `${filter.values.length} selected`

        return (
          <ButtonGroup key={filter.field}>
            <Button
              aria-label={`Edit ${field.label} filter`}
              className="max-w-72 border-primary/20 bg-primary/5 font-normal hover:bg-primary/10"
              onClick={() => {
                setActiveField(filter.field)
                setEditorOpen(true)
              }}
              size="sm"
              type="button"
              variant="outline"
            >
              <span className="text-primary">{field.label}:</span>
              <span className="truncate font-medium">{value}</span>
            </Button>
            <Button
              aria-label={`Remove ${field.label} filter`}
              className="border-primary/20 bg-primary/5 text-primary hover:bg-primary/10 hover:text-primary"
              onClick={() => setFilter(filter.field, [])}
              size="icon-sm"
              type="button"
              variant="outline"
            >
              <X />
            </Button>
          </ButtonGroup>
        )
      })}

      {!activeField && availableFields.length ? (
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button
              className="text-primary hover:bg-primary/10 hover:text-primary"
              size="sm"
              type="button"
              variant="ghost"
            >
              <FunnelPlus data-icon="inline-start" /> Add filter
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="start" className="min-w-44">
            {availableFields.map((field) => (
              <DropdownMenuItem
                key={field}
                onSelect={() => {
                  setActiveField(field)
                  setEditorOpen(false)
                }}
              >
                {fieldByName[field].label}
              </DropdownMenuItem>
            ))}
          </DropdownMenuContent>
        </DropdownMenu>
      ) : null}
    </div>
  )
}
