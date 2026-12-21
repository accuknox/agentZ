"use client"

import { Skeleton } from "@/components/ui/skeleton"
import { SidebarMenuSub } from "@/components/ui/sidebar"
import { cn } from "@/lib/utils"
import { type ChatSessionGroupBy } from "@/lib/gateway/client"

export function NavSessionsSkeleton({
  groupBy,
  coding,
}: {
  groupBy: ChatSessionGroupBy
  coding: boolean
}) {
  return (
    <div className="flex min-h-48 flex-1 flex-col" data-tour="loading-chats">
      <div
        aria-hidden="true"
        className="flex shrink-0 items-center gap-1 border-t border-sidebar-border px-(--sidebar-content-inset) pt-2 pb-1"
      >
        <div className="flex h-8 min-w-0 flex-1 items-center gap-2 px-2">
          <Skeleton className="size-4 shrink-0 rounded-sm bg-sidebar-border" />
          <Skeleton className="h-4 w-20 bg-sidebar-border" />
        </div>
        {coding && groupBy === "project" ? (
          <div className="grid size-7 shrink-0 place-items-center">
            <Skeleton className="size-4 rounded-sm bg-sidebar-border" />
          </div>
        ) : null}
        <div className="grid size-8 shrink-0 place-items-center">
          <Skeleton className="size-4 rounded-sm bg-sidebar-border" />
        </div>
        <div className="grid size-8 shrink-0 place-items-center">
          <Skeleton className="size-4 rounded-sm bg-sidebar-border" />
        </div>
      </div>
      <div className="flex min-h-0 flex-1 flex-col overflow-y-auto overscroll-contain">
        <div className="shrink-0 px-(--sidebar-content-inset) pb-2">
          <SessionListSkeleton groupBy={groupBy} coding={coding} />
        </div>
      </div>
    </div>
  )
}

export function SessionListSkeleton({
  groupBy,
  searching = false,
  coding,
}: {
  groupBy: ChatSessionGroupBy
  searching?: boolean
  coding: boolean
}) {
  if (groupBy === "none") {
    return (
      <div role="status">
        <span className="sr-only">{searching ? "Searching chats" : "Loading chats"}</span>
        <ul aria-hidden="true" className="relative flex min-w-0 flex-col gap-0.5">
          {Array.from({ length: 2 }, (_, index) => (
            <SessionCardSkeleton key={`session-${index}`} showAgent coding={coding} />
          ))}
        </ul>
      </div>
    )
  }

  return (
    <div role="status">
      <span className="sr-only">{searching ? "Searching chats" : "Loading chat groups"}</span>
      <div aria-hidden="true">
        {Array.from({ length: searching ? 2 : 3 }, (_, groupIndex) => (
          <div key={`group-${groupIndex}`}>
            <div className="flex h-8 items-center rounded-md">
              <div className="flex h-full min-w-0 flex-1 items-center gap-2 px-(--sidebar-row-content-inset)">
                <Skeleton className="size-4 shrink-0 rounded-sm bg-sidebar-border" />
                <div className="min-w-0 flex-1">
                  <Skeleton className="h-4 w-24 bg-sidebar-border" />
                </div>
                <Skeleton className="size-4 shrink-0 rounded-sm bg-sidebar-border" />
              </div>
              {groupBy === "project" ? (
                <div className="grid size-7 shrink-0 place-items-center">
                  <Skeleton className="size-3.5 rounded-sm bg-sidebar-border" />
                </div>
              ) : null}
              {groupBy === "agent" ? (
                <div className="mr-1 grid size-7 shrink-0 place-items-center">
                  <Skeleton className="size-4 rounded-sm bg-sidebar-border" />
                </div>
              ) : null}
            </div>
            {searching ? (
              <SidebarMenuSub className="relative mx-1.5 translate-x-0 gap-0.5 px-1.5 py-0 [&>li]:relative [&>li]:before:absolute [&>li]:before:top-1/2 [&>li]:before:right-full [&>li]:before:w-1.5 [&>li]:before:border-t [&>li]:before:border-sidebar-border [&>li:last-child]:after:absolute [&>li:last-child]:after:top-1/2 [&>li:last-child]:after:right-[calc(100%+0.375rem)] [&>li:last-child]:after:bottom-0 [&>li:last-child]:after:w-px [&>li:last-child]:after:bg-sidebar">
                <SessionCardSkeleton showAgent={groupBy !== "agent"} coding={coding} />
              </SidebarMenuSub>
            ) : null}
          </div>
        ))}
      </div>
    </div>
  )
}

export function SessionCardSkeleton({
  showAgent,
  coding,
  compact = false,
}: {
  showAgent: boolean
  coding: boolean
  compact?: boolean
}) {
  if (compact)
    return (
      <li
        aria-hidden
        className="flex h-10 min-w-0 list-none items-center gap-2 px-(--sidebar-row-content-inset)"
      >
        <Skeleton className="size-5 shrink-0 rounded-sm bg-sidebar-border" />
        <div className="flex h-5 min-w-0 flex-1 items-center">
          <Skeleton className="h-3 w-4/5 bg-sidebar-border" />
        </div>
        <Skeleton className="h-3 w-5 shrink-0 bg-sidebar-border" />
      </li>
    )
  return (
    <li aria-hidden="true" className="list-none rounded-lg py-0.5">
      <div
        className={cn(
          "px-(--sidebar-row-content-inset) py-(--sidebar-content-inset)",
          coding ? "h-20" : "h-16"
        )}
      >
        <div className="flex h-5 min-w-0 items-center gap-1.5">
          {showAgent ? <Skeleton className="size-5 shrink-0 rounded-sm bg-sidebar-border" /> : null}
          <div className="min-w-0 flex-1">
            {showAgent ? <Skeleton className="h-3 w-16 bg-sidebar-border" /> : null}
          </div>
          <span className="flex min-w-18 shrink-0 justify-end">
            <Skeleton className="h-3 w-5 bg-sidebar-border" />
          </span>
        </div>
        <div className={cn("mt-1 flex min-w-0 items-center gap-2", coding ? "h-5" : "h-6")}>
          <Skeleton className="h-3.5 w-4/5 bg-sidebar-border" />
        </div>
        {coding ? (
          <div className="flex h-5 min-w-0 items-center gap-2 text-xs">
            <div className="min-w-0 flex-1">
              <Skeleton className="h-3 w-2/3 bg-sidebar-border motion-reduce:animate-none" />
            </div>
            <Skeleton className="h-3 w-[7ch] shrink-0 bg-sidebar-border motion-reduce:animate-none" />
          </div>
        ) : null}
      </div>
    </li>
  )
}
