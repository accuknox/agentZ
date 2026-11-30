"use client"

import { useTransition } from "react"
import { toast } from "sonner"
import { useRouter } from "@bprogress/next/app"
import { setWorkflowLockAction } from "@/data/workflow.actions"
import { Button } from "@/components/ui/button"
import { cn } from "@/lib/utils"
import { Avatar, AvatarFallback, AvatarImage } from "@/components/ui/avatar"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import type { WorkflowLock as Lock } from "@/lib/gateway/client"

export function WorkflowLock({
  agentName,
  workflowName,
  lock,
  workspaceId,
  disabled,
}: {
  agentName: string
  workflowName: string
  lock: Lock
  workspaceId: string
  disabled: boolean
}) {
  const [pending, startTransition] = useTransition()
  const router = useRouter()
  const state = lock.locked ? "Locked" : "Unlocked"
  const actor = lock.actor
  const actorName = actor?.name ?? actor?.email ?? actor?.id
  const action = lock.locked ? "Unlock" : "Lock"

  return (
    <div className="flex shrink-0 items-center gap-2" aria-busy={pending}>
      {actor ? (
        <Tooltip>
          <TooltipTrigger asChild>
            <button
              type="button"
              className="rounded-full outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-2"
              aria-label={`${state} by ${actorName}`}
            >
              <Avatar size="sm" aria-hidden="true">
                <AvatarImage src={actor.image ?? undefined} alt="" />
                <AvatarFallback>
                  {actorName
                    ?.split(/\s+/)
                    .slice(0, 2)
                    .map((part) => part[0]?.toUpperCase())
                    .join("")}
                </AvatarFallback>
              </Avatar>
            </button>
          </TooltipTrigger>
          <TooltipContent className="flex flex-col gap-0.5">
            <span>
              {state} by {actorName}
            </span>
            {actor.email ? <span className="opacity-75">{actor.email}</span> : null}
          </TooltipContent>
        </Tooltip>
      ) : null}
      <Tooltip>
        <TooltipTrigger asChild>
          <Button
            variant="ghost"
            size="icon"
            className="rounded-md text-muted-foreground aria-pressed:bg-primary/10 aria-pressed:text-primary"
            aria-pressed={lock.locked}
            disabled={disabled || pending}
            aria-label={`${action} workflow ${workflowName}`}
            onClick={() => {
              startTransition(async () => {
                try {
                  const result = await setWorkflowLockAction(
                    workspaceId,
                    { agentName, workflowName },
                    { locked: !lock.locked, expected_version: lock.version }
                  )
                  if (!result.error) return
                  toast.error(result.error.message)
                  router.refresh()
                } catch {
                  toast.error("Could not change workflow lock. Refresh and try again.")
                }
              })
            }}
          >
            <svg
              aria-hidden="true"
              viewBox="0 0 24 24"
              fill="none"
              stroke="currentColor"
              strokeWidth="1.8"
              strokeLinecap="round"
              strokeLinejoin="round"
              className="size-4.5"
            >
              <path
                d="M8 10V6a4 4 0 0 1 8 0v4"
                className={cn(
                  "origin-[16px_10px] transition-transform duration-200 ease-out motion-reduce:transition-none",
                  !lock.locked && "rotate-25"
                )}
              />
              <rect x="5" y="10" width="14" height="11" rx="3" />
              <path d="M12 14v3" />
            </svg>
          </Button>
        </TooltipTrigger>
        <TooltipContent>{pending ? "Saving workflow lock…" : `${action} workflow`}</TooltipContent>
      </Tooltip>
      <span className="sr-only" aria-live="polite">
        {state}
      </span>
    </div>
  )
}
