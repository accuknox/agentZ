"use client"

import { useTransition } from "react"
import { usePathname } from "next/navigation"
import { useRouter } from "@bprogress/next/app"
import type { LucideIcon } from "lucide-react"
import { Status, statuses } from "@/components/status"
import { Skeleton } from "@/components/ui/skeleton"
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectLabel,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import type { WorkflowRunStatus } from "@/lib/gateway/client"
import { triggerIcons, type RunFilters } from "./runs-table"

const runStatuses = Object.keys(statuses.run) as WorkflowRunStatus[]
const all = "all"
const toolbar = "flex flex-wrap items-center gap-2 border-y px-4 py-2 md:px-6"
const statusField = "h-8 w-40 rounded-md"
const triggerField = "h-8 w-56 rounded-md"

const triggerValue = (filters: RunFilters) =>
  JSON.stringify([filters.trigger_type, filters.schedule_name ?? filters.webhook_api_key_id])

export function RunsFilters({
  filters,
  schedules,
  webhookKeys,
}: {
  filters: RunFilters
  schedules: string[]
  webhookKeys: Record<string, string>
}) {
  const pathname = usePathname()
  const router = useRouter()
  const [pending, startTransition] = useTransition()

  function apply(next: RunFilters) {
    const search = new URLSearchParams()
    for (const [key, value] of Object.entries(next)) if (value) search.set(key, value)
    startTransition(() => router.push(search.size ? `${pathname}?${search}` : pathname))
  }

  const groups: {
    label: string
    icon: LucideIcon
    options: { label: string; filters: RunFilters }[]
  }[] = [
    {
      label: "Schedules",
      icon: triggerIcons.Schedule,
      options: [
        { label: "Any schedule", filters: { trigger_type: "Schedule" } },
        ...[
          ...new Set(filters.schedule_name ? [...schedules, filters.schedule_name] : schedules),
        ].map((name) => ({
          label: name,
          filters: { trigger_type: "Schedule" as const, schedule_name: name },
        })),
      ],
    },
    {
      label: "Webhooks",
      icon: triggerIcons.Webhook,
      options: [
        { label: "Any webhook", filters: { trigger_type: "Webhook" } },
        ...Object.entries({
          ...(filters.webhook_api_key_id && { [filters.webhook_api_key_id]: "Webhook key" }),
          ...webhookKeys,
        }).map(([id, label]) => ({
          label,
          filters: { trigger_type: "Webhook" as const, webhook_api_key_id: id },
        })),
      ],
    },
    {
      label: "Evaluations",
      icon: triggerIcons.Evaluation,
      options: [{ label: "Any evaluation", filters: { trigger_type: "Evaluation" } }],
    },
    {
      label: "Manual",
      icon: triggerIcons.Manual,
      options: [{ label: "Started manually", filters: { trigger_type: "Manual" } }],
    },
  ]
  const options = groups.flatMap((group) => group.options)

  return (
    <div className={toolbar} aria-busy={pending}>
      <Select
        value={filters.status ?? all}
        onValueChange={(value) =>
          apply({ ...filters, status: runStatuses.find((status) => status === value) })
        }
        disabled={pending}
      >
        <SelectTrigger aria-label="Status" className={statusField}>
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          <SelectItem value={all}>All statuses</SelectItem>
          {runStatuses.map((status) => (
            <SelectItem key={status} value={status}>
              <Status {...statuses.run[status]} />
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
      <Select
        value={filters.trigger_type ? triggerValue(filters) : all}
        onValueChange={(value) =>
          apply({
            status: filters.status,
            ...options.find((option) => triggerValue(option.filters) === value)?.filters,
          })
        }
        disabled={pending}
      >
        <SelectTrigger aria-label="Trigger" className={triggerField}>
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          <SelectItem value={all}>All triggers</SelectItem>
          {groups.map(({ label, icon: Icon, options }) => (
            <SelectGroup key={label}>
              <SelectLabel>{label}</SelectLabel>
              {options.map((option) => (
                <SelectItem key={triggerValue(option.filters)} value={triggerValue(option.filters)}>
                  <Icon />
                  {option.label}
                </SelectItem>
              ))}
            </SelectGroup>
          ))}
        </SelectContent>
      </Select>
    </div>
  )
}

export function RunsFiltersSkeleton() {
  return (
    <div aria-hidden className={toolbar}>
      <Skeleton className={statusField} />
      <Skeleton className={triggerField} />
    </div>
  )
}
