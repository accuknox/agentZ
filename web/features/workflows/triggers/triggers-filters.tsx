"use client"

import { CalendarSync, Webhook } from "lucide-react"
import { useTransition, type ReactNode } from "react"
import { useRouter } from "@bprogress/next/app"
import { Skeleton } from "@/components/ui/skeleton"
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"

const toolbar =
  "flex flex-col gap-2 border-y px-4 py-2 sm:flex-row sm:items-center sm:justify-between md:px-6"
const typeField = "h-8 w-full min-w-0 rounded-md sm:w-52"

export function TriggersFilters({
  actions,
  selectedType,
}: {
  actions?: ReactNode
  selectedType: string
}) {
  const router = useRouter()
  const [pending, startTransition] = useTransition()

  function selectType(type: string) {
    const { pathname, search } = window.location
    const params = new URLSearchParams(search)
    params.set("type", type)
    params.delete("page_token")
    params.delete("token_stack")
    startTransition(() => router.push(`${pathname}?${params}`))
  }

  return (
    <div className={toolbar}>
      <Select value={selectedType} onValueChange={selectType} disabled={pending}>
        <SelectTrigger aria-label="Type" className={typeField}>
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          <SelectGroup>
            <SelectItem value="schedule">
              <CalendarSync />
              Schedule
            </SelectItem>
            <SelectItem value="webhook">
              <Webhook />
              Webhook
            </SelectItem>
          </SelectGroup>
        </SelectContent>
      </Select>
      {actions}
    </div>
  )
}

export function TriggersFiltersSkeleton() {
  return (
    <div aria-hidden className={toolbar}>
      <Skeleton className={typeField} />
      <Skeleton className="h-8 w-full rounded-lg sm:w-32" />
    </div>
  )
}
