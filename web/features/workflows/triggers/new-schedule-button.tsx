"use client"

import * as React from "react"
import { Plus } from "lucide-react"
import type { WorkflowSummary } from "@/lib/gateway/client"
import { Button } from "@/components/ui/button"
import { DisabledReason } from "@/components/ui/tooltip"
import type { createWorkflowScheduleFormAction } from "@/features/workflows/triggers/actions"
import type { ScopedAction } from "./schedule-sheet"
import dynamic from "next/dynamic"
import { ScheduleSheetSkeleton } from "./schedule-sheet-skeleton"
const ScheduleSheet = dynamic(() => import("./schedule-sheet").then((m) => m.ScheduleSheet))

export function NewScheduleButton({
  agentName,
  workflows,
  createWorkflowScheduleAction,
  workspaceId,
}: {
  agentName: string
  workflows: WorkflowSummary[]
  createWorkflowScheduleAction: ScopedAction<typeof createWorkflowScheduleFormAction>
  workspaceId: string
}) {
  const [open, setOpen] = React.useState(false)
  const disabled = workflows.length === 0
  const button = (
    <Button onClick={() => setOpen(true)} disabled={disabled}>
      <Plus data-icon="inline-start" />
      New schedule
    </Button>
  )

  return (
    <>
      {disabled ? (
        <DisabledReason reason="Create a workflow for this agent before adding a schedule.">
          {button}
        </DisabledReason>
      ) : (
        button
      )}
      {open && (
        <React.Suspense fallback={<ScheduleSheetSkeleton onOpenChange={setOpen} />}>
          <ScheduleSheet
            agentName={agentName}
            workflows={workflows}
            saveWorkflowScheduleAction={createWorkflowScheduleAction}
            workspaceId={workspaceId}
            open={open}
            onOpenChangeAction={setOpen}
          />
        </React.Suspense>
      )}
    </>
  )
}
